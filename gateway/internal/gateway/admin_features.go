package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cipherTing/sael/gateway/internal/policy"
)

func parseOptionalExpectedUpdatedAt(raw string) (*time.Time, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, trimmed)
	if err != nil {
		parsed, err = time.Parse(time.RFC3339, trimmed)
	}
	if err != nil {
		return nil, errors.New("expected_updated_at 格式无效")
	}
	u := parsed.UTC()
	return &u, nil
}

func (s *Server) policyInput(r *http.Request) (PolicyUpdate, *time.Time, error) {
	var update PolicyUpdate
	if r.Method == http.MethodPut {
		var next policy.Policy
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		err := dec.Decode(&next)
		update.Replace = &next
		if err != nil {
			return update, nil, err
		}
		expected, parseErr := parseOptionalExpectedUpdatedAt(r.URL.Query().Get("expected_updated_at"))
		return update, expected, parseErr
	}
	var patch map[string]json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			return update, nil, err
		}
		return update, nil, errors.New("策略配置格式错误")
	}
	var expected *time.Time
	if rawExpected, ok := patch["expected_updated_at"]; ok {
		delete(patch, "expected_updated_at")
		trimmed := strings.TrimSpace(string(rawExpected))
		if trimmed != "" && trimmed != "null" {
			var expectedStr string
			if err := json.Unmarshal(rawExpected, &expectedStr); err != nil {
				return update, nil, errors.New("expected_updated_at 格式无效")
			}
			var err error
			expected, err = parseOptionalExpectedUpdatedAt(expectedStr)
			if err != nil {
				return update, nil, err
			}
		}
	}
	if len(patch) == 0 {
		return update, nil, errors.New("没有要保存的配置")
	}
	allowed := map[string]bool{"scenes": true, "enabled": true, "review_api_enabled": true, "trusted_key_idle_days": true, "preview_chars": true, "retention_days": true, "block_message": true}
	for k := range patch {
		if !allowed[k] {
			return update, nil, errors.New("不支持的策略配置字段")
		}
	}
	update.Fields = patch
	return update, expected, nil
}

func (s *Server) adminFeatures(w http.ResponseWriter, r *http.Request) bool {
	switch {
	case r.URL.Path == "/admin/trusted-keys/sampling-batch" && r.Method == http.MethodPost:
		var input struct {
			IDs        []string `json:"ids"`
			SampleRate *int     `json:"sample_rate"`
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&input); err != nil {
			writeDecodeError(w, r, err, "批量抽样率参数格式错误")
			return true
		}
		ids := dedupeNonEmptyStrings(input.IDs)
		if len(ids) == 0 || len(ids) > 500 {
			http.Error(w, "请提供 1–500 个凭证 ID", http.StatusBadRequest)
			return true
		}
		if input.SampleRate == nil || *input.SampleRate < 0 || *input.SampleRate > 100 {
			http.Error(w, "抽样率必须是 0 到 100 的整数", http.StatusBadRequest)
			return true
		}
		rate := *input.SampleRate
		var updated int
		if batchStore, ok := s.Store.(TrustedKeyBatchStore); ok {
			n, err := batchStore.SetKeySampleRateBatch(r.Context(), ids, rate)
			if err != nil {
				http.Error(w, "批量更新凭证抽样率失败", http.StatusServiceUnavailable)
				return true
			}
			updated = n
		} else if singleStore, ok := s.Store.(KeySamplingAdmin); ok {
			for _, id := range ids {
				err := singleStore.SetKeySampleRate(r.Context(), id, rate)
				if errors.Is(err, ErrNotFound) {
					continue
				}
				if err != nil {
					http.Error(w, "批量更新凭证抽样率失败", http.StatusServiceUnavailable)
					return true
				}
				updated++
			}
		} else {
			http.Error(w, "凭证抽样率管理暂不可用", http.StatusServiceUnavailable)
			return true
		}
		s.recordAdminAudit(r, "trusted_key.sampling_batch", "trusted_key", "", fmt.Sprintf("批量更新 %d 个凭证抽样率为 %d%%", updated, rate), nil, map[string]any{"requested": len(ids), "updated": updated, "sample_rate": rate})
		writeJSON(w, map[string]int{"updated": updated})
		return true

	case strings.HasPrefix(r.URL.Path, "/admin/trusted-keys/") && r.Method == http.MethodDelete:
		id := strings.TrimPrefix(r.URL.Path, "/admin/trusted-keys/")
		if id == "" || strings.Contains(id, "/") {
			http.NotFound(w, r)
			return true
		}
		if s.Security == nil {
			http.Error(w, "可信凭证管理暂不可用", http.StatusServiceUnavailable)
			return true
		}
		if err := s.Security.ForgetKey(r.Context(), id); errors.Is(err, ErrNotFound) {
			http.NotFound(w, r)
			return true
		} else if err != nil {
			http.Error(w, "移除可信凭证失败", http.StatusServiceUnavailable)
			return true
		}
		if deleter, ok := s.Store.(KeySampleRateDeleter); ok {
			_ = deleter.DeleteKeySampleRate(r.Context(), id)
		}
		s.recordAdminAudit(r, "trusted_key.revoke", "trusted_key", id, fmt.Sprintf("移除可信凭证 %s", shortSessionRef(id)), nil, map[string]any{"deleted": true, "id": id})
		writeJSON(w, map[string]any{"deleted": true, "id": id})
		return true

	case strings.HasPrefix(r.URL.Path, "/admin/trusted-keys/") && r.Method == http.MethodPatch:
		manager, ok := s.Store.(CredentialNoteAdmin)
		if !ok {
			http.Error(w, "可信凭证备注暂不可用", http.StatusServiceUnavailable)
			return true
		}
		id := strings.TrimPrefix(r.URL.Path, "/admin/trusted-keys/")
		if id == "" || strings.Contains(id, "/") {
			http.NotFound(w, r)
			return true
		}
		var input struct {
			Note *string `json:"note"`
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		decErr := dec.Decode(&input)
		var extraErr error
		if decErr == nil {
			extraErr = dec.Decode(new(any))
		}
		if decErr != nil {
			writeDecodeError(w, r, decErr, "备注须为最多 240 字的单行文本")
			return true
		}
		if !errors.Is(extraErr, io.EOF) {
			if extraErr != nil {
				writeDecodeError(w, r, extraErr, "备注须为最多 240 字的单行文本")
			} else {
				http.Error(w, "备注须为最多 240 字的单行文本", http.StatusBadRequest)
			}
			return true
		}
		if input.Note == nil || strings.ContainsAny(*input.Note, "\r\n\u0085\u2028\u2029") {
			http.Error(w, "备注须为最多 240 字的单行文本", http.StatusBadRequest)
			return true
		}
		note := strings.TrimSpace(strings.ReplaceAll(*input.Note, "\x00", " "))
		if utf8.RuneCountInString(note) > 240 {
			http.Error(w, "备注须为最多 240 字的单行文本", http.StatusBadRequest)
			return true
		}
		if err := manager.SetCredentialNote(r.Context(), id, note); errors.Is(err, ErrNotFound) {
			http.NotFound(w, r)
			return true
		} else if err != nil {
			http.Error(w, "可信凭证备注保存失败", http.StatusServiceUnavailable)
			return true
		}
		s.recordAdminAudit(r, "trusted_key.note", "trusted_key", id, fmt.Sprintf("更新凭证 %s 备注", shortSessionRef(id)), nil, map[string]string{"note": note})
		writeJSON(w, map[string]string{"note": note})
		return true

	case strings.HasPrefix(r.URL.Path, "/admin/key-sampling/") && r.Method == http.MethodPatch:
		manager, ok := s.Store.(KeySamplingAdmin)
		if !ok {
			http.Error(w, "凭证抽样率管理暂不可用", http.StatusServiceUnavailable)
			return true
		}
		id := strings.TrimPrefix(r.URL.Path, "/admin/key-sampling/")
		if id == "" || strings.Contains(id, "/") {
			http.NotFound(w, r)
			return true
		}
		var input struct {
			SampleRate *int `json:"sample_rate"`
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&input); err != nil {
			writeDecodeError(w, r, err, "抽样率必须是 0 到 100 的整数")
			return true
		}
		if input.SampleRate == nil || *input.SampleRate < 0 || *input.SampleRate > 100 {
			http.Error(w, "抽样率必须是 0 到 100 的整数", http.StatusBadRequest)
			return true
		}
		if err := manager.SetKeySampleRate(r.Context(), id, *input.SampleRate); errors.Is(err, ErrNotFound) {
			http.NotFound(w, r)
			return true
		} else if err != nil {
			http.Error(w, "凭证抽样率设置保存失败", http.StatusServiceUnavailable)
			return true
		}
		s.recordAdminAudit(r, "trusted_key.sampling", "trusted_key", id, fmt.Sprintf("设置凭证 %s 抽样率为 %d%%", shortSessionRef(id), *input.SampleRate), nil, map[string]int{"sample_rate": *input.SampleRate})
		writeJSON(w, map[string]int{"sample_rate": *input.SampleRate})
		return true

	case r.URL.Path == "/admin/trusted-keys" && r.Method == http.MethodGet:
		q := r.URL.Query()
		sampleFilter := strings.TrimSpace(q.Get("sample_filter"))
		switch sampleFilter {
		case "", "all", "exempt", "partial", "full":
		default:
			http.Error(w, "抽样筛选条件无效", http.StatusBadRequest)
			return true
		}
		sortBy := strings.TrimSpace(q.Get("sort"))
		switch sortBy {
		case "", "last_seen", "sample_rate":
		default:
			http.Error(w, "排序方式无效", http.StatusBadRequest)
			return true
		}
		p, err := s.Store.Policy(r.Context())
		if err != nil {
			http.Error(w, "配置暂不可用", http.StatusServiceUnavailable)
			return true
		}
		offset, _ := strconv.Atoi(q.Get("offset"))
		if offset < 0 {
			offset = 0
		}
		limit, _ := strconv.Atoi(q.Get("limit"))
		if limit < 1 || limit > 100 {
			limit = 50
		}
		filter := TrustedCredentialFilter{
			CredentialID: strings.TrimSpace(q.Get("credential_id")),
			KeyPrefix:    strings.TrimSpace(q.Get("key_prefix")),
			Note:         strings.TrimSpace(q.Get("note")),
			Offset:       offset,
			Limit:        limit,
		}
		if qs, ok := s.Store.(TrustedKeyQueryStore); ok {
			list, err := qs.TrustedCredentialsQuery(r.Context(), p.TrustedKeyIdle(), TrustedCredentialQuery{
				TrustedCredentialFilter: filter,
				SampleFilter:            sampleFilter,
				Sort:                    sortBy,
			})
			if err != nil {
				http.Error(w, "可信凭证列表读取失败", http.StatusServiceUnavailable)
				return true
			}
			if list.Items == nil {
				list.Items = []TrustedCredential{}
			}
			writeJSON(w, list)
			return true
		}
		lister, ok := s.Store.(CredentialLister)
		if !ok {
			http.Error(w, "可信凭证列表暂不可用", http.StatusServiceUnavailable)
			return true
		}
		list, err := lister.TrustedCredentials(r.Context(), p.TrustedKeyIdle(), filter)
		if err != nil {
			http.Error(w, "可信凭证列表读取失败", http.StatusServiceUnavailable)
			return true
		}
		list = applyTrustedKeyFallbackFilterSort(list, filter.CredentialID, sampleFilter, sortBy)
		writeJSON(w, list)
		return true

	case r.URL.Path == "/admin/risk-sources" && r.Method == http.MethodGet:
		filter, err := analyticsFilter(r.URL.Query())
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return true
		}
		reader, ok := s.Store.(RiskSourceReader)
		if !ok {
			http.Error(w, "风险来源统计暂不可用", http.StatusServiceUnavailable)
			return true
		}
		result, err := reader.RiskSources(r.Context(), filter)
		if err != nil {
			http.Error(w, "风险来源统计读取失败", http.StatusServiceUnavailable)
			return true
		}
		writeJSON(w, result)
		return true

	case r.URL.Path == "/admin/review-cache/purge" && r.Method == http.MethodPost:
		purger, ok := s.ReviewCache.(ReviewCachePurger)
		if !ok {
			http.Error(w, "审核缓存未配置或不支持清空", http.StatusServiceUnavailable)
			return true
		}
		purged, err := purger.PurgeReviewCache(r.Context())
		if err != nil {
			http.Error(w, "审核缓存清空失败", http.StatusServiceUnavailable)
			return true
		}
		s.recordAdminAudit(r, "review_cache.purge", "review_cache", "default", fmt.Sprintf("清空 %d 条审核缓存", purged), nil, map[string]int64{"purged": purged})
		writeJSON(w, map[string]int64{"purged": purged})
		return true

	case r.URL.Path == "/admin/review-cache" && (r.Method == http.MethodGet || r.Method == http.MethodPut):
		manager, ok := s.ReviewCache.(ReviewCacheAdmin)
		if !ok {
			http.Error(w, "审核缓存未配置", http.StatusServiceUnavailable)
			return true
		}
		if r.Method == http.MethodPut {
			var cfg ReviewCacheConfig
			dec := json.NewDecoder(r.Body)
			dec.DisallowUnknownFields()
			if err := dec.Decode(&cfg); err != nil {
				writeDecodeError(w, r, err, "缓存配置格式错误")
				return true
			}
			if err := cfg.Validate(); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return true
			}
			before, _ := manager.Status(r.Context())
			if err := manager.Configure(r.Context(), cfg); err != nil {
				http.Error(w, "审核缓存配置应用失败", http.StatusServiceUnavailable)
				return true
			}
			s.recordAdminAudit(r, "review_cache.config", "review_cache", "default", fmt.Sprintf("更新审核缓存配置（有效期 %d 天，容量 %s）", cfg.TTLDays, formatHumanBytes(cfg.MaxBytes)), before.ReviewCacheConfig, cfg)
		}
		status, err := manager.Status(r.Context())
		if err != nil {
			http.Error(w, "审核缓存状态读取失败", http.StatusServiceUnavailable)
			return true
		}
		writeJSON(w, status)
		return true
	}
	return false
}

func applyTrustedKeyFallbackFilterSort(list TrustedCredentials, credentialID, sampleFilter, sortBy string) TrustedCredentials {
	if list.Items == nil {
		list.Items = []TrustedCredential{}
	}
	credentialID = strings.TrimSpace(credentialID)
	if credentialID != "" {
		filtered := make([]TrustedCredential, 0, 1)
		for _, item := range list.Items {
			if item.ID == credentialID {
				filtered = append(filtered, item)
			}
		}
		list.Items = filtered
		list.Total = int64(len(filtered))
	}
	if sampleFilter != "" && sampleFilter != "all" {
		filtered := make([]TrustedCredential, 0, len(list.Items))
		for _, item := range list.Items {
			switch sampleFilter {
			case "exempt":
				if item.SampleRate == 0 {
					filtered = append(filtered, item)
				}
			case "partial":
				if item.SampleRate > 0 && item.SampleRate < 100 {
					filtered = append(filtered, item)
				}
			case "full":
				if item.SampleRate >= 100 {
					filtered = append(filtered, item)
				}
			}
		}
		list.Items = filtered
		list.Total = int64(len(filtered))
	}
	if sortBy == "sample_rate" {
		slices.SortStableFunc(list.Items, func(a, b TrustedCredential) int {
			if a.SampleRate != b.SampleRate {
				return a.SampleRate - b.SampleRate
			}
			if b.LastSeenAt.After(a.LastSeenAt) {
				return 1
			}
			if a.LastSeenAt.After(b.LastSeenAt) {
				return -1
			}
			return strings.Compare(a.ID, b.ID)
		})
	}
	return list
}

func formatHumanBytes(bytes int64) string {
	if bytes <= 0 {
		return "0 B"
	}
	units := [...]string{"B", "KB", "MB", "GB", "TB"}
	size := float64(bytes)
	idx := 0
	for size >= 1024 && idx < len(units)-1 {
		size /= 1024
		idx++
	}
	if idx == 0 {
		return fmt.Sprintf("%d B", bytes)
	}
	precision := 2
	if size >= 100 {
		precision = 1
	}
	formatted := strings.TrimRight(strings.TrimRight(strconv.FormatFloat(size, 'f', precision, 64), "0"), ".")
	return formatted + " " + units[idx]
}
