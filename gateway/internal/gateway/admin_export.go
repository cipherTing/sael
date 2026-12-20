package gateway

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	maxExportWindow   = 31 * 24 * time.Hour
	exportFlushEvery  = 50
	exportBatchLimit  = 100
	exportMaxFallback = 100000
)

func parseEventQuery(q url.Values) (EventQuery, bool, error) {
	f, err := analyticsFilter(q)
	if err != nil {
		return EventQuery{}, false, err
	}
	offset, _ := strconv.Atoi(q.Get("offset"))
	if offset < 0 {
		offset = 0
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit < 1 || limit > 100 {
		limit = 50
	}
	source := strings.TrimSpace(q.Get("request_source"))
	if source != "" && source != "gateway" && source != "review_api" {
		return EventQuery{}, false, errors.New("记录来源无效")
	}
	includeUnreviewed := false
	if raw := strings.TrimSpace(q.Get("include_unreviewed")); raw != "" {
		parsed, parseErr := strconv.ParseBool(raw)
		if parseErr != nil {
			return EventQuery{}, false, errors.New("未送审记录开关无效")
		}
		includeUnreviewed = parsed
	}
	transport := strings.TrimSpace(q.Get("transport"))
	if transport != "" && transport != "http" && transport != "ws" {
		return EventQuery{}, false, errors.New("传输协议无效")
	}
	var folded *bool
	if raw := strings.TrimSpace(q.Get("folded")); raw != "" {
		parsed, parseErr := strconv.ParseBool(raw)
		if parseErr != nil {
			return EventQuery{}, false, errors.New("折叠筛选开关无效")
		}
		folded = &parsed
	}
	var beforeTime time.Time
	if raw := strings.TrimSpace(q.Get("before_time")); raw != "" {
		parsed, parseErr := time.Parse(time.RFC3339Nano, raw)
		if parseErr != nil {
			parsed, parseErr = time.Parse(time.RFC3339, raw)
		}
		if parseErr != nil {
			return EventQuery{}, false, errors.New("游标时间格式无效")
		}
		beforeTime = parsed.UTC()
	}
	beforeID := strings.TrimSpace(q.Get("before_id"))
	pagedRaw := strings.TrimSpace(q.Get("paged"))
	paged := pagedRaw == "1" || strings.EqualFold(pagedRaw, "true")

	query := EventQuery{
		EventFilter: EventFilter{
			Since:             f.Since,
			Until:             f.Until,
			Endpoint:          f.Endpoint,
			Model:             f.Model,
			Scene:             q.Get("scene"),
			ErrorKind:         q.Get("error_kind"),
			Kind:              q.Get("kind"),
			Action:            q.Get("action"),
			Search:            q.Get("search"),
			CredentialID:      q.Get("credential_id"),
			ClientIP:          q.Get("client_ip"),
			SessionID:         q.Get("session_id"),
			RequestSource:     source,
			ReviewAPIKeyID:    strings.TrimSpace(q.Get("review_api_key_id")),
			IncludeUnreviewed: includeUnreviewed,
			Limit:             limit,
			Offset:            offset,
		},
		Transport:  transport,
		Folded:     folded,
		BeforeTime: beforeTime,
		BeforeID:   beforeID,
	}
	return query, paged, nil
}

func matchesEventQueryExtras(e Event, q EventQuery) bool {
	if q.Transport == "" && q.Folded == nil && q.BeforeTime.IsZero() && q.ReviewAPIKeyID == "" {
		return true
	}
	if q.ReviewAPIKeyID != "" && e.ReviewAPIKeyID != q.ReviewAPIKeyID {
		return false
	}
	transport, folded, _ := eventExtraFields(e)
	if q.Transport != "" {
		if transport == "" {
			transport = "http"
		}
		if transport != q.Transport {
			return false
		}
	}
	if q.Folded != nil && folded != *q.Folded {
		return false
	}
	if !q.BeforeTime.IsZero() {
		if e.Time.After(q.BeforeTime) {
			return false
		}
		if e.Time.Equal(q.BeforeTime) {
			if q.BeforeID == "" || e.ID >= q.BeforeID {
				return false
			}
		}
	}
	return true
}

func filterEventsFallback(items []Event, q EventQuery) []Event {
	if q.Transport == "" && q.Folded == nil && q.BeforeTime.IsZero() && q.ReviewAPIKeyID == "" {
		return items
	}
	out := make([]Event, 0, len(items))
	for _, item := range items {
		if matchesEventQueryExtras(item, q) {
			out = append(out, item)
		}
	}
	return out
}

func (s *Server) handleListEvents(w http.ResponseWriter, r *http.Request) {
	query, paged, err := parseEventQuery(r.URL.Query())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	requestedLimit := query.Limit
	if paged {
		query.Limit = requestedLimit + 1
	}

	var items []Event
	if qs, ok := s.Store.(EventQueryStore); ok {
		items, err = qs.QueryEvents(r.Context(), query)
	} else {
		items, err = s.Store.Events(r.Context(), query.EventFilter)
		if err == nil {
			items = filterEventsFallback(items, query)
		}
	}
	if err != nil {
		http.Error(w, "events unavailable", http.StatusServiceUnavailable)
		return
	}

	hasMore := false
	if paged && len(items) > requestedLimit {
		hasMore = true
		items = items[:requestedLimit]
	}

	previews := make([]Event, len(items))
	for i, item := range items {
		previews[i] = previewEvent(item)
	}
	if !paged {
		writeJSON(w, previews)
		return
	}
	page := EventPage{
		Items:   previews,
		HasMore: hasMore,
	}
	if hasMore && len(previews) > 0 {
		last := previews[len(previews)-1]
		page.NextCursor = &EventCursor{
			BeforeTime: last.Time.UTC().Format(time.RFC3339Nano),
			BeforeID:   last.ID,
		}
	}
	writeJSON(w, page)
}

func (s *Server) handleExportEvents(w http.ResponseWriter, r *http.Request) {
	query, _, err := parseEventQuery(r.URL.Query())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "" {
		format = "ndjson"
	}
	if format != "csv" && format != "ndjson" {
		http.Error(w, "导出格式必须是 csv 或 ndjson", http.StatusBadRequest)
		return
	}
	if query.Until.Sub(query.Since) > maxExportWindow {
		http.Error(w, "单次导出时间范围不能超过 31 天", http.StatusBadRequest)
		return
	}

	filename := fmt.Sprintf("sael-events-%s-%s.%s",
		query.Since.UTC().Format("20060102"),
		query.Until.UTC().Format("20060102"),
		format,
	)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))

	flusher, _ := w.(http.Flusher)
	var csvWriter *csv.Writer
	var jsonEnc *json.Encoder
	if format == "csv" {
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		csvWriter = csv.NewWriter(w)
		header := []string{
			"id", "time", "kind", "action", "request_source", "transport",
			"protocol", "endpoint", "model", "scene_id", "scene_name",
			"error_kind", "client_ip", "session_id", "masked_key",
			"classifier_ms", "input_chars", "text_folded", "omitted_chars", "text_preview",
		}
		if err := csvWriter.Write(header); err != nil {
			return
		}
	} else {
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		jsonEnc = json.NewEncoder(w)
	}

	ctx := r.Context()
	var exported int64
	emit := func(item Event) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		p := previewEvent(item)
		if format == "csv" {
			transport, folded, omitted := eventExtraFields(p)
			if transport == "" {
				transport = "http"
			}
			row := []string{
				p.ID,
				p.Time.UTC().Format(time.RFC3339Nano),
				p.Kind,
				string(p.Decision.Action),
				p.RequestSource,
				transport,
				p.Protocol,
				p.Endpoint,
				p.Model,
				p.Decision.SceneID,
				p.Decision.SceneName,
				p.ErrorKind,
				p.ClientIP,
				p.SessionID,
				p.MaskedKey,
				strconv.FormatInt(p.ClassifierMS, 10),
				strconv.Itoa(p.InputChars),
				strconv.FormatBool(folded),
				strconv.Itoa(omitted),
				p.TextPreview,
			}
			if err := csvWriter.Write(row); err != nil {
				return err
			}
		} else {
			if err := jsonEnc.Encode(p); err != nil {
				return err
			}
		}
		exported++
		if exported%exportFlushEvery == 0 {
			if csvWriter != nil {
				csvWriter.Flush()
				if err := csvWriter.Error(); err != nil {
					return err
				}
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		return nil
	}

	streamErr := s.streamEventsForExport(ctx, query, emit)
	if csvWriter != nil {
		csvWriter.Flush()
	}
	if streamErr == nil && ctx.Err() == nil {
		if format == "ndjson" {
			_ = jsonEnc.Encode(map[string]any{
				"__export_status__": "complete",
				"exported":          exported,
			})
		}
		if flusher != nil {
			flusher.Flush()
		}
		s.recordAdminAudit(r, "events.export", "events", "", fmt.Sprintf("导出 %d 条审计记录 (%s)", exported, format), nil, map[string]any{"format": format, "exported": exported})
	}
}

func (s *Server) streamEventsForExport(ctx context.Context, query EventQuery, emit func(Event) error) error {
	if streamer, ok := s.Store.(EventQueryStreamer); ok {
		return streamer.StreamEventQuery(ctx, query, emit)
	}
	if streamer, ok := s.Store.(EventStreamer); ok {
		return streamer.StreamEvents(ctx, query.EventFilter, func(e Event) error {
			if !matchesEventQueryExtras(e, query) {
				return nil
			}
			return emit(e)
		})
	}

	// Paginated fallback when store does not implement streaming.
	seen := make(map[string]struct{})
	q := query
	q.Limit = exportBatchLimit
	q.Offset = 0
	var totalEmitted int
	for totalEmitted < exportMaxFallback {
		if err := ctx.Err(); err != nil {
			return err
		}
		var batch []Event
		var err error
		if qs, ok := s.Store.(EventQueryStore); ok {
			batch, err = qs.QueryEvents(ctx, q)
		} else {
			batch, err = s.Store.Events(ctx, q.EventFilter)
			if err == nil {
				batch = filterEventsFallback(batch, q)
			}
		}
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			return nil
		}
		addedThisPage := 0
		for _, item := range batch {
			if item.ID != "" {
				if _, dup := seen[item.ID]; dup {
					continue
				}
				seen[item.ID] = struct{}{}
			}
			if err := emit(item); err != nil {
				return err
			}
			addedThisPage++
			totalEmitted++
		}
		// Stop if fewer than a full page was returned or no unseen records progressed
		// (guards against simple test doubles that ignore Offset/Limit).
		if len(batch) < exportBatchLimit || addedThisPage == 0 {
			return nil
		}
		q.Offset += len(batch)
	}
	return nil
}
