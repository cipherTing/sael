package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cipherTing/sael/gateway/internal/policy"
)

type fallbackTrustedListerStore struct {
	*testStore
	lastFilter TrustedCredentialFilter
	items      []TrustedCredential
}

func (s *fallbackTrustedListerStore) TrustedCredentials(_ context.Context, _ time.Duration, f TrustedCredentialFilter) (TrustedCredentials, error) {
	s.lastFilter = f
	return TrustedCredentials{
		Items: append([]TrustedCredential(nil), s.items...),
		Total: int64(len(s.items)),
	}, nil
}

func TestEventsReviewAPIKeyIDFilterAndExportForwarding(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	events := []Event{
		{ID: "ev-rak-a", Time: now, Kind: "hit", RequestSource: "review_api", ReviewAPIKeyID: "rak_alpha", Decision: policy.Decision{Action: policy.Block}},
		{ID: "ev-rak-b", Time: now.Add(-time.Second), Kind: "hit", RequestSource: "review_api", ReviewAPIKeyID: "rak_beta", Decision: policy.Decision{Action: policy.Block}},
		{ID: "ev-gw", Time: now.Add(-2 * time.Second), Kind: "hit", RequestSource: "gateway", Decision: policy.Decision{Action: policy.Block}},
	}

	// 1. EventQueryStore forwarding + filtering (with whitespace trimming)
	qStore := &streamingEventsTestStore{
		testStore: &testStore{policy: activePolicy(), events: events},
		streamed:  events,
	}
	s := New(qStore, &testClassifier{}, "secret")
	defer s.Close()

	w := adminRequest(t, s, http.MethodGet, "/admin/events?request_source=review_api&review_api_key_id=%20rak_alpha%20", "")
	if w.Code != http.StatusOK {
		t.Fatalf("events query status=%d body=%s", w.Code, w.Body.String())
	}
	if qStore.lastQuery.ReviewAPIKeyID != "rak_alpha" {
		t.Fatalf("ReviewAPIKeyID not forwarded/trimmed: got %q", qStore.lastQuery.ReviewAPIKeyID)
	}
	var got []Event
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "ev-rak-a" {
		t.Fatalf("expected only rak_alpha event, got %+v", got)
	}

	// 2. Streaming export forwards review_api_key_id
	expW := adminRequest(t, s, http.MethodGet, "/admin/events/export?format=ndjson&hours=24&review_api_key_id=rak_alpha", "")
	if expW.Code != http.StatusOK {
		t.Fatalf("export status=%d body=%s", expW.Code, expW.Body.String())
	}
	if qStore.lastQuery.ReviewAPIKeyID != "rak_alpha" {
		t.Fatalf("export did not forward ReviewAPIKeyID: got %q", qStore.lastQuery.ReviewAPIKeyID)
	}

	// 3. Fallback Store (non-EventQueryStore) filters in memory for both list and export
	fbServer, fbStore, _ := makeServer(t, activePolicy(), &testClassifier{})
	fbStore.events = events

	fbW := adminRequest(t, fbServer, http.MethodGet, "/admin/events?review_api_key_id=rak_beta", "")
	if fbW.Code != http.StatusOK {
		t.Fatalf("fallback list status=%d body=%s", fbW.Code, fbW.Body.String())
	}
	var fbGot []Event
	if err := json.Unmarshal(fbW.Body.Bytes(), &fbGot); err != nil {
		t.Fatal(err)
	}
	if len(fbGot) != 1 || fbGot[0].ID != "ev-rak-b" {
		t.Fatalf("fallback list did not filter review_api_key_id: %+v", fbGot)
	}

	fbExpW := adminRequest(t, fbServer, http.MethodGet, "/admin/events/export?format=ndjson&hours=24&review_api_key_id=rak_beta", "")
	if fbExpW.Code != http.StatusOK || !strings.Contains(fbExpW.Body.String(), `"ev-rak-b"`) || strings.Contains(fbExpW.Body.String(), `"ev-rak-a"`) {
		t.Fatalf("fallback export did not filter review_api_key_id: %d %s", fbExpW.Code, fbExpW.Body.String())
	}
}

func TestNamedCountJSONSerializesIDOnlyWhenPresent(t *testing.T) {
	ov := ReviewAPIOverview{
		Outcomes: []NamedCount{{Name: "blocked", Count: 2}},
		Scenes:   []NamedCount{{Name: "Danger", Count: 2}},
		Keys: []NamedCount{
			{ID: "rak_prod_1", Name: "prod · sk-sael-review-123******", Count: 5},
			{Name: "未认证", Count: 1},
		},
	}
	raw, err := json.Marshal(ov)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	keys := decoded["keys"].([]any)
	first := keys[0].(map[string]any)
	second := keys[1].(map[string]any)
	if first["id"] != "rak_prod_1" {
		t.Fatalf("expected keyed TopKey id=rak_prod_1, got %+v", first)
	}
	if _, hasID := second["id"]; hasID {
		t.Fatalf("unauthenticated TopKey must omit empty id: %+v", second)
	}
	outcomes := decoded["outcomes"].([]any)
	if _, hasID := outcomes[0].(map[string]any)["id"]; hasID {
		t.Fatalf("outcome NamedCount must omit empty id: %+v", outcomes[0])
	}
}

func TestSessionBlockMetaPopulatesSessionAndCredentialIDs(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	defer upstream.Close()

	makeLiveStore := func(p policy.Policy) *liveIntegrationStore {
		return &liveIntegrationStore{
			fullOpsStore: &fullOpsStore{
				testStore: &testStore{
					policy:   p,
					upstream: UpstreamConfig{BaseURL: upstream.URL},
					jev:      JevConfig{BaseURL: "https://jev.example/v1", Model: "jev", APIKey: "secret"},
					blocked:  map[string]time.Time{},
				},
				sessionBlocks: map[string]SessionBlockRecord{},
			},
		}
	}

	// 1. Blocking scene freeze populates session_id and credential_id on SessionBlockMeta & GET /admin/session-blocks.
	pBlock := activePolicy()
	pBlock.Scenes[0].SessionBlockEnabled = true
	pBlock.Scenes[0].SessionBlockTTLSeconds = 300
	storeBlock := makeLiveStore(pBlock)
	sBlock := New(storeBlock, &testClassifier{answers: fullAnswers(map[string]float64{"cyber_abuse": 0.95})}, "secret")
	defer sBlock.Close()

	wantCredID := CredentialFingerprint(upstream.URL, "caller-blocking-key")
	req := authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"danger"}`))
	req.Header.Set("Authorization", "Bearer caller-blocking-key")
	req.Header.Set("Session-Id", "sess-blocking-42")
	w := httptest.NewRecorder()
	sBlock.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("blocking freeze status=%d, want 403", w.Code)
	}

	listW := adminRequest(t, sBlock, http.MethodGet, "/admin/session-blocks", "")
	if listW.Code != http.StatusOK {
		t.Fatalf("list session blocks: %d %s", listW.Code, listW.Body.String())
	}
	var listed struct {
		Items []SessionBlockRecord `json:"items"`
		Total int                  `json:"total"`
	}
	if err := json.Unmarshal(listW.Body.Bytes(), &listed); err != nil || listed.Total != 1 {
		t.Fatalf("unexpected list response: %v %s", err, listW.Body.String())
	}
	rec := listed.Items[0]
	if rec.SessionID != "sess-blocking-42" || rec.CredentialID != wantCredID {
		t.Fatalf("blocking SessionBlockRecord missing correlation IDs: got session_id=%q credential_id=%q (want %q, %q)", rec.SessionID, rec.CredentialID, "sess-blocking-42", wantCredID)
	}

	// 2. Non-blocking (async) scene freeze also populates session_id and credential_id.
	pAsync := activePolicy()
	pAsync.Scenes[0].ReviewMode = policy.NonBlocking
	pAsync.Scenes[0].SessionBlockEnabled = true
	pAsync.Scenes[0].SessionBlockTTLSeconds = 300
	storeAsync := makeLiveStore(pAsync)
	sAsync := New(storeAsync, &testClassifier{answers: fullAnswers(map[string]float64{"cyber_abuse": 0.95})}, "secret")

	wantAsyncCred := CredentialFingerprint(upstream.URL, "caller-async-key")
	reqAsync := authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"danger async"}`))
	reqAsync.Header.Set("Authorization", "Bearer caller-async-key")
	reqAsync.Header.Set("Session-Id", "sess-async-99")
	wAsync := httptest.NewRecorder()
	sAsync.ServeHTTP(wAsync, reqAsync)
	sAsync.Close() // waits for async review goroutines to finish

	if len(storeAsync.blockMetas) != 1 {
		t.Fatalf("expected 1 async session block meta, got %d", len(storeAsync.blockMetas))
	}
	for _, meta := range storeAsync.blockMetas {
		if meta.SessionID != "sess-async-99" || meta.CredentialID != wantAsyncCred {
			t.Fatalf("async SessionBlockMeta missing correlation IDs: got session_id=%q credential_id=%q", meta.SessionID, meta.CredentialID)
		}
	}

	// 3. Secret-like session IDs are redacted identically to Event.SessionID before storing in metadata.
	reqSecret := authorizedRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"input":"danger secret"}`))
	reqSecret.Header.Set("Authorization", "Bearer caller-secret-sess")
	reqSecret.Header.Set("Session-Id", "sess-sk-secretvalue123456")
	wSecret := httptest.NewRecorder()
	sBlock.ServeHTTP(wSecret, reqSecret)
	foundSecretMeta := false
	for _, meta := range storeBlock.blockMetas {
		if strings.Contains(meta.SessionID, "sk-secretvalue123456") {
			t.Fatalf("SessionBlockMeta leaked unredacted secret in session_id: %q", meta.SessionID)
		}
		if strings.Contains(meta.SessionID, "[已隐藏]") {
			foundSecretMeta = true
		}
	}
	if !foundSecretMeta {
		t.Fatalf("expected redacted session_id in blockMetas, got %+v", storeBlock.blockMetas)
	}

	// 4. Backward compatibility: legacy metadata JSON without session_id/credential_id decodes cleanly and omits empty fields.
	legacyJSON := `{"id":"legacy-hash","scope":"explicit","key_preview":"sk-old***","scene_id":"s1","scene_name":"S1","reason":"hit","blocked_at":"2026-12-20T00:00:00Z","expires_at":"2026-12-21T00:00:00Z","key_count":1,"keys":["legacy-hash"]}`
	var meta SessionBlockMeta
	if err := json.Unmarshal([]byte(legacyJSON), &meta); err != nil {
		t.Fatalf("legacy SessionBlockMeta unmarshal failed: %v", err)
	}
	if meta.SessionID != "" || meta.CredentialID != "" {
		t.Fatalf("expected empty optional fields on legacy JSON, got %+v", meta)
	}
	outBytes, err := json.Marshal(SessionBlockRecord{ID: meta.ID, Scope: meta.Scope, KeyPreview: meta.KeyPreview})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(outBytes), "session_id") || strings.Contains(string(outBytes), "credential_id") {
		t.Fatalf("empty session_id/credential_id must be omitted from JSON: %s", outBytes)
	}
}

func TestTrustedKeysExactCredentialIDLookup(t *testing.T) {
	now := time.Now().UTC()
	creds := []TrustedCredential{
		{ID: "cred-alpha-hash", MaskedKey: "sk-al******1111", SampleRate: 100, LastSeenAt: now},
		{ID: "cred-beta-hash", MaskedKey: "sk-be******2222", SampleRate: 25, LastSeenAt: now.Add(-time.Minute)},
	}

	// 1. TrustedKeyQueryStore receives CredentialID and returns only exact match.
	qStore := &fullOpsStore{
		testStore:    &testStore{policy: activePolicy()},
		trustedCreds: creds,
	}
	s := New(qStore, &testClassifier{}, "secret")
	defer s.Close()

	w := adminRequest(t, s, http.MethodGet, "/admin/trusted-keys?credential_id=%20cred-beta-hash%20", "")
	if w.Code != http.StatusOK {
		t.Fatalf("trusted-keys credential_id status=%d body=%s", w.Code, w.Body.String())
	}
	if qStore.lastTrustedQuery.CredentialID != "cred-beta-hash" {
		t.Fatalf("CredentialID not forwarded/trimmed: got %q", qStore.lastTrustedQuery.CredentialID)
	}
	var page TrustedCredentials
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != "cred-beta-hash" {
		t.Fatalf("expected exact cred-beta-hash match, got %+v", page)
	}

	// Missing credential_id returns empty list with Total=0.
	missW := adminRequest(t, s, http.MethodGet, "/admin/trusted-keys?credential_id=nonexistent-hash", "")
	if missW.Code != http.StatusOK {
		t.Fatalf("missing credential_id status=%d", missW.Code)
	}
	var missPage TrustedCredentials
	if err := json.Unmarshal(missW.Body.Bytes(), &missPage); err != nil {
		t.Fatal(err)
	}
	if missPage.Total != 0 || len(missPage.Items) != 0 {
		t.Fatalf("expected empty result for missing credential_id, got %+v", missPage)
	}

	// 2. Fallback CredentialLister (non-TrustedKeyQueryStore) forwards CredentialID and narrows results.
	fbStore := &fallbackTrustedListerStore{
		testStore: &testStore{policy: activePolicy()},
		items:     creds,
	}
	sFB := New(fbStore, &testClassifier{}, "secret")
	defer sFB.Close()

	fbW := adminRequest(t, sFB, http.MethodGet, "/admin/trusted-keys?credential_id=cred-alpha-hash", "")
	if fbW.Code != http.StatusOK {
		t.Fatalf("fallback credential_id status=%d body=%s", fbW.Code, fbW.Body.String())
	}
	if fbStore.lastFilter.CredentialID != "cred-alpha-hash" {
		t.Fatalf("fallback filter CredentialID = %q, want cred-alpha-hash", fbStore.lastFilter.CredentialID)
	}
	var fbPage TrustedCredentials
	if err := json.Unmarshal(fbW.Body.Bytes(), &fbPage); err != nil {
		t.Fatal(err)
	}
	if fbPage.Total != 1 || len(fbPage.Items) != 1 || fbPage.Items[0].ID != "cred-alpha-hash" {
		t.Fatalf("fallback exact match failed: %+v", fbPage)
	}
}

func TestRuntimeDiagnosisRoutesFixBrokenSettingsAndScenesTargets(t *testing.T) {
	pDisabled := activePolicy()
	pDisabled.Enabled = false

	// Helper to locate a diagnosis item by title substring.
	findByTitle := func(items []RuntimeDiagnosis, needle string) (RuntimeDiagnosis, bool) {
		for _, item := range items {
			if strings.Contains(item.Title, needle) {
				return item, true
			}
		}
		return RuntimeDiagnosis{}, false
	}

	// Case A: PG error + Redis error + guardrails + disabled global review
	respA := RuntimeResponse{
		Dependencies: RuntimeDependencies{
			Postgres:    PostgresDependencyStatus{Status: "error"},
			Redis:       RedisDependencyStatus{Status: "error"},
			ReviewCache: ReviewCacheDependencyStatus{Status: "ok"},
			Classifier:  ClassifierDependencyStatus{Status: "ok"},
			Upstream:    UpstreamDependencyStatus{URL: "https://upstream.example", Status: "ok"},
		},
		Guardrails: RuntimeGuardrails{
			MaxInFlightBodyBytes:   100,
			InFlightBodyBytes:      90,
			AsyncReviewConcurrency: 10,
			ReviewActive:           9,
		},
	}
	_, diagA := evaluateRuntimeHealth(respA, pDisabled, true)

	if d, ok := findByTitle(diagA, "网关审核总开关"); !ok {
		t.Fatalf("missing disabled global review diagnosis: %+v", diagA)
	} else if d.Route != "/settings?section=storage" || d.Action != "在系统管理「数据与开关」开启全局审核" {
		t.Fatalf("disabled global review diagnosis wrong: route=%q action=%q", d.Route, d.Action)
	}

	if d, ok := findByTitle(diagA, "PostgreSQL 连接异常"); !ok {
		t.Fatalf("missing PG error diagnosis: %+v", diagA)
	} else if d.Route != "/settings?section=storage" {
		t.Fatalf("PG error route=%q, want /settings?section=storage", d.Route)
	}

	if d, ok := findByTitle(diagA, "主 Redis 连接异常"); !ok {
		t.Fatalf("missing Redis error diagnosis: %+v", diagA)
	} else if d.Route != "/" && d.Route != "/settings?section=cache" {
		t.Fatalf("Redis error route=%q, want / or /settings?section=cache", d.Route)
	}

	for _, d := range diagA {
		if d.Route == "/settings" || d.Route == "/scenes" {
			t.Fatalf("diagnosis still points to broken bare route %q: %+v", d.Route, d)
		}
	}

	// Case B: Spool backlog (PG degraded) + Redis high memory
	respB := RuntimeResponse{
		Dependencies: RuntimeDependencies{
			Postgres:    PostgresDependencyStatus{Status: "degraded", Spooling: true, SpoolLines: 12, SpoolBytes: 4096},
			Redis:       RedisDependencyStatus{Status: "ok", UsedMemoryBytes: 90, MaxMemoryBytes: 100},
			ReviewCache: ReviewCacheDependencyStatus{Status: "ok"},
			Classifier:  ClassifierDependencyStatus{Status: "ok"},
			Upstream:    UpstreamDependencyStatus{URL: "https://upstream.example", Status: "ok"},
		},
	}
	_, diagB := evaluateRuntimeHealth(respB, activePolicy(), true)

	if d, ok := findByTitle(diagB, "本地故障队列"); !ok {
		t.Fatalf("missing spool backlog diagnosis: %+v", diagB)
	} else if d.Route != "/settings?section=storage" {
		t.Fatalf("spool backlog route=%q, want /settings?section=storage", d.Route)
	}

	if d, ok := findByTitle(diagB, "主 Redis 内存使用率偏高"); !ok {
		t.Fatalf("missing Redis high-memory diagnosis: %+v", diagB)
	} else if d.Route != "/" && d.Route != "/settings?section=cache" {
		t.Fatalf("Redis high-memory route=%q, want / or /settings?section=cache", d.Route)
	}

	for _, d := range diagB {
		if d.Route == "/settings" || d.Route == "/scenes" {
			t.Fatalf("diagnosis still points to broken bare route %q: %+v", d.Route, d)
		}
	}
}
