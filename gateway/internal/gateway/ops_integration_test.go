package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type liveIntegrationStore struct {
	*fullOpsStore
	metaMu       sync.Mutex
	blockMetas   map[string]SessionBlockMeta
	deletedRates []string
}

func (s *liveIntegrationStore) PutSessionBlockMeta(_ context.Context, meta SessionBlockMeta) error {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	if s.blockMetas == nil {
		s.blockMetas = map[string]SessionBlockMeta{}
	}
	s.blockMetas[meta.ID] = meta
	if s.sessionBlocks == nil {
		s.sessionBlocks = map[string]SessionBlockRecord{}
	}
	s.sessionBlocks[meta.ID] = SessionBlockRecord{
		ID:           meta.ID,
		Scope:        meta.Scope,
		KeyPreview:   meta.KeyPreview,
		SessionID:    meta.SessionID,
		CredentialID: meta.CredentialID,
		SceneID:      meta.SceneID,
		SceneName:    meta.SceneName,
		Reason:       meta.Reason,
		BlockedAt:    meta.BlockedAt,
		ExpiresAt:    meta.ExpiresAt,
		KeyCount:     meta.KeyCount,
	}
	return nil
}

func (s *liveIntegrationStore) UnfreezeSessionBlock(_ context.Context, id string) ([]string, error) {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	meta, ok := s.blockMetas[id]
	if !ok {
		return nil, ErrNotFound
	}
	delete(s.blockMetas, id)
	delete(s.sessionBlocks, id)
	for _, k := range meta.Keys {
		delete(s.blocked, k)
	}
	return append([]string(nil), meta.Keys...), nil
}

func (s *liveIntegrationStore) DeleteKeySampleRate(_ context.Context, fp string) error {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	s.deletedRates = append(s.deletedRates, fp)
	delete(s.sampleRates, fp)
	return nil
}

func TestLiveSessionBlockMetaWiringAndWSInvalidation(t *testing.T) {
	p := activePolicy()
	p.Scenes[0].SessionBlockEnabled = true
	p.Scenes[0].SessionBlockTTLSeconds = 300

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	defer upstream.Close()

	base := &testStore{
		policy:   p,
		upstream: UpstreamConfig{BaseURL: upstream.URL},
		jev:      JevConfig{BaseURL: "https://jev.example/v1", Model: "jev", APIKey: "secret"},
		blocked:  map[string]time.Time{},
	}
	store := &liveIntegrationStore{
		fullOpsStore: &fullOpsStore{
			testStore:     base,
			sessionBlocks: map[string]SessionBlockRecord{},
		},
	}
	c := &testClassifier{answers: fullAnswers(map[string]float64{"cyber_abuse": 0.95})}
	s := New(store, c, "secret")
	defer s.Close()

	// 1. Live request hits blocking scene with freeze enabled -> PutSessionBlockMeta must be called.
	req := authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"danger"}`))
	req.Header.Set("Authorization", "Bearer caller-live")
	req.Header.Set("Session-Id", "sess-live-1")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 block, got %d", w.Code)
	}

	// 2. GET /admin/session-blocks immediately lists the live frozen session with scene metadata.
	listW := adminRequest(t, s, http.MethodGet, "/admin/session-blocks", "")
	var listed struct {
		Items []SessionBlockRecord `json:"items"`
		Total int                  `json:"total"`
	}
	if err := json.Unmarshal(listW.Body.Bytes(), &listed); err != nil || listW.Code != http.StatusOK || listed.Total != 1 {
		t.Fatalf("list session blocks: status=%d err=%v body=%s", listW.Code, err, listW.Body.String())
	}
	rec := listed.Items[0]
	if rec.Scope != "explicit" || rec.SceneID != "block" || rec.KeyCount < 1 {
		t.Fatalf("unexpected live session block metadata: %+v", rec)
	}

	// Register a simulated active WS session carrying the frozen key so we verify immediate invalidation.
	ws := &wsSessionState{}
	ws.markFrozen(rec.ID)
	s.registerWSSession(ws)
	defer s.unregisterWSSession(ws)
	if !ws.connFrozen.Load() {
		t.Fatal("expected ws session to be marked frozen")
	}

	// 3. DELETE /admin/session-blocks/{id} removes Redis/PG block AND invalidates live WS connFrozen.
	delW := adminRequest(t, s, http.MethodDelete, "/admin/session-blocks/"+rec.ID, "")
	if delW.Code != http.StatusOK || !strings.Contains(delW.Body.String(), `"unfrozen":true`) {
		t.Fatalf("unfreeze failed: %d %s", delW.Code, delW.Body.String())
	}
	if ws.connFrozen.Load() {
		t.Fatal("unfreezing session block did not invalidate live WS connFrozen state")
	}

	// 4. Subsequent clean turn for the same caller+session now passes.
	c.answers = fullAnswers(nil)
	req2 := authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"safe now"}`))
	req2.Header.Set("Authorization", "Bearer caller-live")
	req2.Header.Set("Session-Id", "sess-live-1")
	w2 := httptest.NewRecorder()
	s.ServeHTTP(w2, req2)
	if w2.Code != http.StatusCreated {
		t.Fatalf("unfrozen session remained blocked: %d", w2.Code)
	}
}

func TestLiveDataPlaneAlertTriggersForClassifierSpoolAndBlockSpike(t *testing.T) {
	var mu sync.Mutex
	var events []string
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		mu.Lock()
		events = append(events, r.Header.Get("X-Sael-Event"))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()

	base := &testStore{policy: activePolicy()}
	store := &liveIntegrationStore{
		fullOpsStore: &fullOpsStore{
			testStore:  base,
			spooling:   true,
			spoolBytes: 2048,
			spoolLines: 5,
		},
	}
	s := New(store, &testClassifier{}, "secret")
	defer s.Close()

	// Configure alerts with low block_spike_threshold=3.
	cfgBody, _ := json.Marshal(AlertConfig{
		Enabled:             true,
		WebhookURL:          receiver.URL,
		OnClassifierError:   true,
		OnSpoolFallback:     true,
		OnBlockSpike:        true,
		BlockSpikeThreshold: 3,
		CooldownSeconds:     60,
	})
	if w := adminRequest(t, s, http.MethodPut, "/admin/alerts/config", string(cfgBody)); w.Code != http.StatusOK {
		t.Fatalf("put alert config: %d %s", w.Code, w.Body.String())
	}

	// 1. Classifier failure triggers classifier_error alert from markClassifier.
	s.markClassifier(errors.New("dial tcp failed"), false)
	// 2. Live writeEvent with spooling store triggers spool_fallback alert.
	s.writeEvent(context.Background(), Event{ID: "ev-spool", Time: time.Now().UTC(), Kind: "hit"})
	// 3. 3 blocked counts trigger block_spike alert once (4th is cooldown-deduped).
	for i := 0; i < 4; i++ {
		s.recordCount(Count{UserInput: true, Outcome: "blocked"})
	}
	s.waitAlerts()

	mu.Lock()
	got := append([]string(nil), events...)
	mu.Unlock()

	seen := map[string]int{}
	for _, kind := range got {
		seen[kind]++
	}
	for _, want := range []string{"classifier_error", "spool_fallback", "block_spike"} {
		if seen[want] != 1 {
			t.Fatalf("expected 1 alert for %q, got counts=%v (all=%v)", want, seen, got)
		}
	}
}

func TestComputeLatencyStatsSupportsReviewMSAndClassifierMS(t *testing.T) {
	a := Analytics{
		Traffic: []TrafficPoint{
			{Outcome: "clean", Count: 10, ClassifierCalls: 10, ClassifierSumMS: 1200},
		},
		Distributions: []DistributionPoint{
			{Metric: "review_ms", Upper: 50, Count: 5},
			{Metric: "review_ms", Upper: 200, Count: 4},
			{Metric: "review_ms", Upper: 500, Count: 1},
		},
	}
	enrichAnalytics(&a)
	if a.LatencyPercentiles == nil || a.LatencyPercentiles.P50 != 50 || a.LatencyPercentiles.P95 != 500 || a.LatencyPercentiles.Avg != 120 {
		t.Fatalf("review_ms latency percentiles mismatch: %+v", a.LatencyPercentiles)
	}
	if len(a.LatencyHistogram) == 0 || a.LatencyHistogram[0].Count != 5 {
		t.Fatalf("review_ms latency histogram mismatch: %+v", a.LatencyHistogram)
	}
}

func TestDeleteTrustedKeyClearsSampleRateOverride(t *testing.T) {
	store := &liveIntegrationStore{
		fullOpsStore: &fullOpsStore{
			testStore: &testStore{
				policy:      activePolicy(),
				sampleRates: map[string]int{"cred-exempt": 0},
			},
		},
	}
	s := New(store, &testClassifier{}, "secret")
	defer s.Close()

	w := adminRequest(t, s, http.MethodDelete, "/admin/trusted-keys/cred-exempt", "")
	if w.Code != http.StatusOK {
		t.Fatalf("delete trusted key failed: %d %s", w.Code, w.Body.String())
	}
	if len(store.deletedRates) != 1 || store.deletedRates[0] != "cred-exempt" {
		t.Fatalf("expected DeleteKeySampleRate called for cred-exempt, got %v", store.deletedRates)
	}
}

func TestRuntimeOmitsZeroTimestampsUnprobedLatencyAndMapsNotCheckedToUnknown(t *testing.T) {
	store := &fullOpsStore{
		testStore: &testStore{
			policy:   activePolicy(),
			upstream: UpstreamConfig{BaseURL: "https://upstream.example"},
			jev:      JevConfig{BaseURL: "https://jev.example", Model: "jev", APIKey: "secret"},
		},
	}
	s := New(store, &testClassifier{answers: fullAnswers(nil)}, "secret")
	defer s.Close()

	// Before any classifier check or upstream probe:
	// - zero timestamps must be omitted (no "0001-01-01")
	// - classifier & upstream latency_ms must be omitted (no bogus "0 ms")
	// - dependencies.classifier.status must be "unknown" (not "ok")
	w := adminRequest(t, s, http.MethodGet, "/admin/runtime", "")
	if w.Code != http.StatusOK {
		t.Fatalf("runtime status=%d body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if strings.Contains(body, "0001-01-01") {
		t.Fatalf("runtime leaked zero time.Time: %s", body)
	}
	var raw map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if _, hasErrAt := raw["last_error_at"]; hasErrAt {
		t.Fatalf("zero last_error_at should be omitted: %s", body)
	}
	deps := raw["dependencies"].(map[string]any)
	cls := deps["classifier"].(map[string]any)
	if cls["status"] != "unknown" {
		t.Fatalf("not_checked classifier status = %v, want unknown", cls["status"])
	}
	if _, hasLat := cls["latency_ms"]; hasLat {
		t.Fatalf("unmeasured classifier latency_ms should be omitted: %s", body)
	}
	up := deps["upstream"].(map[string]any)
	if up["status"] != "unknown" {
		t.Fatalf("unprobed upstream status = %v, want unknown", up["status"])
	}
	if _, hasLat := up["latency_ms"]; hasLat {
		t.Fatalf("unprobed upstream latency_ms should be omitted: %s", body)
	}

	// Zero updated_at on GET /admin/upstream, /admin/jev, /admin/policy must not emit "0001-01-01" or "".
	for _, ep := range []string{"/admin/upstream", "/admin/jev", "/admin/policy"} {
		ew := adminRequest(t, s, http.MethodGet, ep, "")
		if ew.Code != http.StatusOK || strings.Contains(ew.Body.String(), "0001-01-01") || strings.Contains(ew.Body.String(), `"updated_at":""`) {
			t.Fatalf("%s leaked zero/empty updated_at: %d %s", ep, ew.Code, ew.Body.String())
		}
	}

	// After recording classifier latency & healthy state, dependencies.classifier shows status="ok" and latency_ms > 0.
	s.recordClassifierLatency(42)
	s.markClassifier(nil, false)
	w2 := adminRequest(t, s, http.MethodGet, "/admin/runtime", "")
	var rt2 RuntimeResponse
	if err := json.Unmarshal(w2.Body.Bytes(), &rt2); err != nil || rt2.Dependencies.Classifier.Status != "ok" || rt2.Dependencies.Classifier.LatencyMS != 42 {
		t.Fatalf("expected classifier ok + 42ms latency, got %+v err=%v", rt2.Dependencies.Classifier, err)
	}
}

func TestLatencyHistogramUsesUnified500ms1sBucketLabel(t *testing.T) {
	a := Analytics{
		Distributions: []DistributionPoint{{Metric: "review_ms", Upper: 750, Count: 3}},
	}
	enrichAnalytics(&a)
	found := false
	for _, b := range a.LatencyHistogram {
		if b.Bucket == "500ms-1s" && b.Count == 3 {
			found = true
		}
		if b.Bucket == "500-1000ms" {
			t.Fatalf("stale bucket label 500-1000ms still present: %+v", a.LatencyHistogram)
		}
	}
	if !found {
		t.Fatalf("expected 500ms-1s bucket with count 3, got %+v", a.LatencyHistogram)
	}
}
