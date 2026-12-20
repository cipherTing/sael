package gateway

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cipherTing/sael/gateway/internal/policy"
)

type streamingEventsTestStore struct {
	*testStore
	lastQuery EventQuery
	streamed  []Event
}

func (s *streamingEventsTestStore) QueryEvents(_ context.Context, q EventQuery) ([]Event, error) {
	s.lastQuery = q
	filtered := filterEventsFallback(s.events, q)
	if q.Limit > 0 && len(filtered) > q.Limit {
		return filtered[:q.Limit], nil
	}
	return filtered, nil
}

func (s *streamingEventsTestStore) StreamEventQuery(ctx context.Context, q EventQuery, fn func(Event) error) error {
	s.lastQuery = q
	for _, e := range s.streamed {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := fn(e); err != nil {
			return err
		}
	}
	return nil
}

func TestEventsPagedAndFilterForwarding(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	base := &testStore{
		policy: activePolicy(),
		events: []Event{
			{ID: "e3", Time: now, Kind: "hit", Model: "gpt-4.1", Text: "full text 3", Decision: policy.Decision{Action: policy.Block}},
			{ID: "e2", Time: now.Add(-time.Second), Kind: "failure", Model: "gpt-4.1", Text: "full text 2"},
			{ID: "e1", Time: now.Add(-2 * time.Second), Kind: "warning", Model: "gpt-4.1", Text: "full text 1"},
		},
	}
	store := &streamingEventsTestStore{testStore: base}
	s := New(store, &testClassifier{}, "secret")
	defer s.Close()

	// Paged mode returns envelope { items, has_more, next_cursor } and forwards transport/folded/cursor
	cursorTime := now.Add(time.Minute).Format(time.RFC3339)
	w := adminRequest(t, s, http.MethodGet, "/admin/events?paged=1&limit=2&kind=&transport=ws&folded=true&before_time="+cursorTime+"&before_id=e9", "")
	if w.Code != http.StatusOK {
		t.Fatalf("paged events: %d %s", w.Code, w.Body.String())
	}
	if store.lastQuery.Kind != "" || store.lastQuery.Transport != "ws" || store.lastQuery.Folded == nil || !*store.lastQuery.Folded || store.lastQuery.BeforeID != "e9" {
		t.Fatalf("filters not forwarded properly: %+v", store.lastQuery)
	}
	var page EventPage
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	// Note: because filterEventsFallback in mock filters Transport/Folded on unmodified baseline Event, test unfiltered paged query too:
	w2 := adminRequest(t, s, http.MethodGet, "/admin/events?paged=1&limit=2", "")
	if w2.Code != http.StatusOK {
		t.Fatalf("paged list: %d %s", w2.Code, w2.Body.String())
	}
	if err := json.Unmarshal(w2.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 || !page.HasMore || page.NextCursor == nil || page.NextCursor.BeforeID != "e2" {
		t.Fatalf("unexpected paged response: %+v", page)
	}
	if page.Items[0].Text != "" || !page.Items[0].TextAvailable {
		t.Fatalf("expected preview without raw text: %+v", page.Items[0])
	}

	// Next page using cursor
	w3 := adminRequest(t, s, http.MethodGet, "/admin/events?paged=1&limit=2&before_time="+page.NextCursor.BeforeTime+"&before_id="+page.NextCursor.BeforeID, "")
	var page2 EventPage
	if err := json.Unmarshal(w3.Body.Bytes(), &page2); err != nil || w3.Code != http.StatusOK {
		t.Fatalf("second page: %d %s %v", w3.Code, w3.Body.String(), err)
	}
	if len(page2.Items) != 1 || page2.Items[0].ID != "e1" || page2.HasMore || page2.NextCursor != nil {
		t.Fatalf("unexpected second page: %+v", page2)
	}

	// Invalid transport / folded / cursor -> 400
	for _, bad := range []string{"transport=grpc", "folded=maybe", "before_time=not-a-time"} {
		if w := adminRequest(t, s, http.MethodGet, "/admin/events?"+bad, ""); w.Code != http.StatusBadRequest {
			t.Fatalf("invalid param %s returned %d", bad, w.Code)
		}
	}
}

func TestEventsExportCSVNDJSONWindowLimitAndCancellation(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	sampleEvents := make([]Event, 65)
	for i := range sampleEvents {
		sampleEvents[i] = Event{
			ID:       fmt.Sprintf("ev-%03d", i),
			Time:     now.Add(-time.Duration(i) * time.Second),
			Kind:     "hit",
			Protocol: "openai_chat",
			Endpoint: "/v1/chat/completions",
			Model:    "gpt-4.1",
			Text:     fmt.Sprintf("sample prompt %d", i),
			ClientIP: "127.0.0.1",
			Decision: policy.Decision{Action: policy.Block, SceneID: "s1", SceneName: "Danger"},
		}
	}
	store := &streamingEventsTestStore{
		testStore: &testStore{policy: activePolicy(), events: sampleEvents},
		streamed:  sampleEvents,
	}
	s := New(store, &testClassifier{}, "secret")
	defer s.Close()

	// 1. NDJSON streaming export ends with completion trailer
	w := adminRequest(t, s, http.MethodGet, "/admin/events/export?format=ndjson&hours=24", "")
	if w.Code != http.StatusOK {
		t.Fatalf("ndjson export: %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Header().Get("Content-Disposition"), "attachment;") || !strings.Contains(w.Header().Get("Content-Type"), "application/x-ndjson") {
		t.Fatalf("unexpected export headers: %+v", w.Header())
	}
	lines := strings.Split(strings.TrimSpace(w.Body.String()), "\n")
	if len(lines) != len(sampleEvents)+1 {
		t.Fatalf("expected %d NDJSON lines (records + trailer), got %d", len(sampleEvents)+1, len(lines))
	}
	var trailer map[string]any
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &trailer); err != nil {
		t.Fatal(err)
	}
	if trailer["__export_status__"] != "complete" || trailer["exported"] != float64(len(sampleEvents)) {
		t.Fatalf("unexpected NDJSON trailer: %+v", trailer)
	}

	// 2. CSV streaming export produces valid CSV header + rows
	csvW := adminRequest(t, s, http.MethodGet, "/admin/events/export?format=csv&hours=24", "")
	if csvW.Code != http.StatusOK || !strings.Contains(csvW.Header().Get("Content-Type"), "text/csv") {
		t.Fatalf("csv export: %d %+v", csvW.Code, csvW.Header())
	}
	rows, err := csv.NewReader(strings.NewReader(csvW.Body.String())).ReadAll()
	if err != nil {
		t.Fatalf("invalid CSV output: %v", err)
	}
	if len(rows) != len(sampleEvents)+1 || rows[0][0] != "id" || rows[1][0] != "ev-000" {
		t.Fatalf("unexpected CSV rows: count=%d header=%v first=%v", len(rows), rows[0], rows[1])
	}

	// 3. Enforce max 31-day window
	over := adminRequest(t, s, http.MethodGet, "/admin/events/export?format=csv&start=2026-01-01T00:00:00Z&end=2026-03-01T00:00:00Z", "")
	if over.Code != http.StatusBadRequest || !strings.Contains(over.Body.String(), "31 天") {
		t.Fatalf("window > 31d was not rejected: %d %s", over.Code, over.Body.String())
	}

	// 4. Reject invalid format
	badFmt := adminRequest(t, s, http.MethodGet, "/admin/events/export?format=xml", "")
	if badFmt.Code != http.StatusBadRequest {
		t.Fatalf("invalid format status=%d", badFmt.Code)
	}

	// 5. Context cancellation stops streaming early and omits completion trailer
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	cookie := login(t, s)
	req := authorizedRequest(http.MethodGet, "/admin/events/export?format=ndjson&hours=24", http.NoBody).WithContext(cancelCtx)
	req.AddCookie(cookie)
	cancelW := httptest.NewRecorder()
	s.AdminHandler().ServeHTTP(cancelW, req)
	if strings.Contains(cancelW.Body.String(), `"__export_status__":"complete"`) {
		t.Fatalf("canceled export must not emit complete trailer: %s", cancelW.Body.String())
	}
}

func TestEventsExportFallbackDoesNotInfiniteLoopOnMockStore(t *testing.T) {
	now := time.Now().UTC()
	many := make([]Event, 120)
	for i := range many {
		many[i] = Event{ID: fmt.Sprintf("mock-%03d", i), Time: now, Kind: "hit"}
	}
	s, store, _ := makeServer(t, activePolicy(), &testClassifier{})
	store.events = many

	w := adminRequest(t, s, http.MethodGet, "/admin/events/export?format=ndjson&hours=24", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"exported":120`) {
		t.Fatalf("fallback export failed: %d bodyLen=%d", w.Code, w.Body.Len())
	}
}
