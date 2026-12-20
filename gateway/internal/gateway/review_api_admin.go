package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"
)

func reviewAPIKeyPayload(key ReviewAPIKey, disabledOverride *bool) map[string]any {
	key.Secret = ""
	if disabledOverride != nil {
		key.Disabled = *disabledOverride
	}
	raw, _ := json.Marshal(key)
	out := make(map[string]any)
	_ = json.Unmarshal(raw, &out)
	return out
}

func (s *Server) adminReviewAPI(w http.ResponseWriter, r *http.Request) bool {
	if !strings.HasPrefix(r.URL.Path, "/admin/review-api/") {
		return false
	}
	store, ok := s.Store.(ReviewAPIStore)
	if !ok {
		writeReviewAPIError(w, 503, "store_unavailable", "审核 API 暂不可用")
		return true
	}
	switch {
	case r.URL.Path == "/admin/review-api/keys" && r.Method == http.MethodGet:
		keys, err := store.ListReviewAPIKeys(r.Context())
		if err != nil {
			writeReviewAPIError(w, 503, "keys_unavailable", "密钥列表读取失败")
			break
		}
		for i := range keys {
			keys[i].Secret = ""
		}
		writeJSON(w, keys)
	case r.URL.Path == "/admin/review-api/keys" && r.Method == http.MethodPost:
		var input struct {
			Name string `json:"name"`
			Note string `json:"note"`
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&input); err != nil {
			var large *http.MaxBytesError
			if errors.As(err, &large) {
				writeReviewAPIError(w, 413, "request_too_large", "请求体超过限制")
				break
			}
			writeReviewAPIError(w, 400, "invalid_key", "名称须为 1–80 字，备注最多 240 字")
			break
		}
		if strings.TrimSpace(input.Name) == "" || utf8.RuneCountInString(input.Name) > 80 || utf8.RuneCountInString(input.Note) > 240 {
			writeReviewAPIError(w, 400, "invalid_key", "名称须为 1–80 字，备注最多 240 字")
			break
		}
		key, err := store.CreateReviewAPIKey(r.Context(), strings.TrimSpace(input.Name), strings.TrimSpace(input.Note))
		if err != nil {
			writeReviewAPIError(w, 503, "key_creation_failed", "密钥创建失败")
			break
		}
		sanitized := key
		sanitized.Secret = ""
		s.recordAdminAudit(r, "review_api_key.create", "review_api_key", key.ID, fmt.Sprintf("创建审核 API 密钥 %s", key.Name), nil, sanitized)
		writeJSON(w, key)
	case strings.HasPrefix(r.URL.Path, "/admin/review-api/keys/") && r.Method == http.MethodPatch:
		id := strings.TrimPrefix(r.URL.Path, "/admin/review-api/keys/")
		if id == "" || strings.Contains(id, "/") {
			writeReviewAPIError(w, 404, "not_found", "接口不存在")
			break
		}
		var input struct {
			Name     *string `json:"name"`
			Note     *string `json:"note"`
			Disabled *bool   `json:"disabled"`
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		decErr := dec.Decode(&input)
		var extraErr error
		if decErr == nil {
			extraErr = dec.Decode(new(any))
		}
		if decErr != nil {
			var large *http.MaxBytesError
			if errors.As(decErr, &large) {
				writeReviewAPIError(w, 413, "request_too_large", "请求体超过限制")
				break
			}
			writeReviewAPIError(w, 400, "invalid_key", "参数格式错误")
			break
		}
		if !errors.Is(extraErr, io.EOF) {
			writeReviewAPIError(w, 400, "invalid_key", "参数格式错误")
			break
		}
		if input.Name == nil && input.Note == nil && input.Disabled == nil {
			writeReviewAPIError(w, 400, "invalid_key", "至少提供 name、note 或 disabled 中的一项")
			break
		}
		if input.Name != nil {
			if strings.ContainsAny(*input.Name, "\r\n\u0085\u2028\u2029") {
				writeReviewAPIError(w, 400, "invalid_key", "名称须为 1–80 字的单行文本")
				break
			}
			trimmed := strings.TrimSpace(strings.ReplaceAll(*input.Name, "\x00", " "))
			if trimmed == "" || utf8.RuneCountInString(trimmed) > 80 {
				writeReviewAPIError(w, 400, "invalid_key", "名称须为 1–80 字的单行文本")
				break
			}
			input.Name = &trimmed
		}
		if input.Note != nil {
			if strings.ContainsAny(*input.Note, "\r\n\u0085\u2028\u2029") {
				writeReviewAPIError(w, 400, "invalid_key", "备注须为最多 240 字的单行文本")
				break
			}
			trimmed := strings.TrimSpace(strings.ReplaceAll(*input.Note, "\x00", " "))
			if utf8.RuneCountInString(trimmed) > 240 {
				writeReviewAPIError(w, 400, "invalid_key", "备注须为最多 240 字的单行文本")
				break
			}
			input.Note = &trimmed
		}
		var updated ReviewAPIKey
		var err error
		if updater, ok := s.Store.(ReviewAPIKeyUpdater); ok {
			updated, err = updater.UpdateReviewAPIKey(r.Context(), id, input.Name, input.Note, input.Disabled)
		} else if valUpdater, ok := s.Store.(reviewAPIKeyValueUpdater); ok {
			keys, listErr := store.ListReviewAPIKeys(r.Context())
			if listErr != nil {
				writeReviewAPIError(w, 503, "key_update_failed", "密钥更新失败")
				break
			}
			var existing *ReviewAPIKey
			for i := range keys {
				if keys[i].ID == id {
					existing = &keys[i]
					break
				}
			}
			if existing == nil {
				writeReviewAPIError(w, 404, "key_not_found", "密钥不存在")
				break
			}
			name := existing.Name
			if input.Name != nil {
				name = *input.Name
			}
			note := existing.Note
			if input.Note != nil {
				note = *input.Note
			}
			disabled := existing.Disabled
			if input.Disabled != nil {
				disabled = *input.Disabled
			}
			updated, err = valUpdater.UpdateReviewAPIKey(r.Context(), id, name, note, disabled)
		} else {
			writeReviewAPIError(w, 503, "key_update_unavailable", "密钥更新暂不可用")
			break
		}
		if errors.Is(err, ErrNotFound) {
			writeReviewAPIError(w, 404, "key_not_found", "密钥不存在")
			break
		}
		if err != nil {
			writeReviewAPIError(w, 503, "key_update_failed", "密钥更新失败")
			break
		}
		updated.Secret = ""
		payload := reviewAPIKeyPayload(updated, input.Disabled)
		s.recordAdminAudit(r, "review_api_key.update", "review_api_key", id, fmt.Sprintf("更新审核 API 密钥 %s", updated.Name), nil, payload)
		writeJSON(w, payload)
	case strings.HasPrefix(r.URL.Path, "/admin/review-api/keys/") && r.Method == http.MethodDelete:
		id := strings.TrimPrefix(r.URL.Path, "/admin/review-api/keys/")
		if id == "" || strings.Contains(id, "/") {
			writeReviewAPIError(w, 404, "not_found", "接口不存在")
			break
		}
		err := store.RevokeReviewAPIKey(r.Context(), id)
		if errors.Is(err, ErrNotFound) {
			writeReviewAPIError(w, 404, "key_not_found", "密钥不存在")
			break
		}
		if err != nil {
			writeReviewAPIError(w, 503, "key_revocation_failed", "密钥撤销失败")
			break
		}
		s.recordAdminAudit(r, "review_api_key.revoke", "review_api_key", id, fmt.Sprintf("撤销审核 API 密钥 %s", id), nil, map[string]bool{"revoked": true})
		writeJSON(w, map[string]bool{"revoked": true})
	case (r.URL.Path == "/admin/review-api/overview" || r.URL.Path == "/admin/review-api/analytics") && r.Method == http.MethodGet:
		p, err := s.Store.Policy(r.Context())
		if err != nil {
			writeReviewAPIError(w, 503, "policy_unavailable", "配置暂不可用")
			break
		}
		if !p.ReviewAPIEnabled {
			writeJSON(w, map[string]bool{"enabled": false})
			break
		}
		f, err := analyticsFilter(r.URL.Query())
		if err != nil {
			writeReviewAPIError(w, 400, "invalid_range", err.Error())
			break
		}
		result, err := store.ReviewAPIOverview(r.Context(), f.Since, f.Until)
		if err != nil {
			writeReviewAPIError(w, 503, "statistics_unavailable", "审核 API 统计读取失败")
			break
		}
		writeJSON(w, struct {
			ReviewAPIOverview
			Enabled bool `json:"enabled"`
		}{result, true})
	default:
		writeReviewAPIError(w, 404, "not_found", "接口不存在")
	}
	return true
}
