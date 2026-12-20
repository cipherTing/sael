package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cipherTing/sael/gateway/internal/policy"
)

type fullOpsStore struct {
	*testStore
	mu                sync.Mutex
	pgLatency         time.Duration
	pgErr             error
	spooling          bool
	spoolBytes        int64
	spoolLines        int64
	redisLatency      time.Duration
	redisUsed         int64
	redisMax          int64
	redisErr          error
	sessionBlocks     map[string]SessionBlockRecord
	unfrozenCalls     []string
	auditLogs         []AdminAuditLog
	policyUpdatedAt   time.Time
	policyChanges     []PolicyChangeRecord
	observedModels    []string
	realtimeRPM       *RealtimeRPM
	analyticsResult   *Analytics
	trustedCreds      []TrustedCredential
	lastTrustedQuery  TrustedCredentialQuery
	forgottenKeys     []string
	batchSampleRates  map[string]int
	reviewKeys        map[string]ReviewAPIKey
	reviewKeyDisabled map[string]bool
}

func (s *fullOpsStore) PingPG(context.Context) (time.Duration, error) {
	return s.pgLatency, s.pgErr
}

func (s *fullOpsStore) SpoolStatus() (bool, int64, int64) {
	return s.spooling, s.spoolBytes, s.spoolLines
}

func (s *fullOpsStore) RedisHealth(context.Context) (time.Duration, int64, int64, error) {
	return s.redisLatency, s.redisUsed, s.redisMax, s.redisErr
}

func (s *fullOpsStore) ListSessionBlocks(context.Context) ([]SessionBlockRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]SessionBlockRecord, 0, len(s.sessionBlocks))
	for _, rec := range s.sessionBlocks {
		out = append(out, rec)
	}
	return out, nil
}

func (s *fullOpsStore) UnfreezeSessionBlock(_ context.Context, id string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.sessionBlocks[id]; !ok {
		return nil, ErrNotFound
	}
	delete(s.sessionBlocks, id)
	s.unfrozenCalls = append(s.unfrozenCalls, id)
	return []string{"sael:session:" + id, "sael:session:prefix:" + id}, nil
}

func (s *fullOpsStore) CountSessionBlocks(context.Context) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessionBlocks), nil
}

func (s *fullOpsStore) WriteAdminAuditLog(_ context.Context, entry AdminAuditLog) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry.ID = int64(len(s.auditLogs) + 1)
	s.auditLogs = append(s.auditLogs, entry)
	return nil
}

func (s *fullOpsStore) ListAdminAuditLogs(_ context.Context, filter AdminAuditLogFilter) (AdminAuditLogPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var matched []AdminAuditLog
	for i := len(s.auditLogs) - 1; i >= 0; i-- {
		item := s.auditLogs[i]
		if filter.Action != "" && item.Action != filter.Action {
			continue
		}
		if filter.Search != "" && !strings.Contains(strings.ToLower(item.Summary+item.Action+item.TargetID), strings.ToLower(filter.Search)) {
			continue
		}
		matched = append(matched, item)
	}
	total := int64(len(matched))
	if filter.Offset >= len(matched) {
		return AdminAuditLogPage{Items: []AdminAuditLog{}, HasMore: false, Total: total}, nil
	}
	end := min(len(matched), filter.Offset+filter.Limit)
	return AdminAuditLogPage{Items: matched[filter.Offset:end], HasMore: end < len(matched), Total: total}, nil
}

func (s *fullOpsStore) PolicyUpdatedAt(context.Context) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.policyUpdatedAt, nil
}

func (s *fullOpsStore) UpdatePolicyWithLock(_ context.Context, update PolicyUpdate, actor string, expected *time.Time) (policy.Policy, time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if expected != nil && !s.policyUpdatedAt.IsZero() && !timestampsMatch(s.policyUpdatedAt, *expected) {
		return policy.Policy{}, time.Time{}, ErrConflict
	}
	before := s.policy
	next, err := update.Apply(before)
	if err != nil {
		return policy.Policy{}, time.Time{}, err
	}
	s.policy = next
	s.policyUpdatedAt = time.Now().UTC().Truncate(time.Millisecond)
	s.policyChanges = append([]PolicyChangeRecord{{
		ID:     int64(len(s.policyChanges) + 1),
		Time:   s.policyUpdatedAt,
		Actor:  actor,
		Before: before,
		After:  next,
	}}, s.policyChanges...)
	return next, s.policyUpdatedAt, nil
}

func (s *fullOpsStore) ListPolicyChanges(context.Context) ([]PolicyChangeRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]PolicyChangeRecord(nil), s.policyChanges...), nil
}

func (s *fullOpsStore) RollbackPolicyChange(_ context.Context, id int64, actor string) (policy.Policy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ch := range s.policyChanges {
		if ch.ID == id {
			before := s.policy
			s.policy = ch.Before
			s.policyUpdatedAt = time.Now().UTC().Truncate(time.Millisecond)
			s.policyChanges = append([]PolicyChangeRecord{{
				ID:     int64(len(s.policyChanges) + 1),
				Time:   s.policyUpdatedAt,
				Actor:  actor + ":rollback",
				Before: before,
				After:  ch.Before,
			}}, s.policyChanges...)
			return ch.Before, nil
		}
	}
	return policy.Policy{}, ErrNotFound
}

func (s *fullOpsStore) ObservedModels(context.Context) ([]string, error) {
	return append([]string(nil), s.observedModels...), nil
}

func (s *fullOpsStore) RealtimeRPM(context.Context, string, string) (RealtimeRPM, error) {
	if s.realtimeRPM != nil {
		return *s.realtimeRPM, nil
	}
	return RealtimeRPM{}, nil
}

func (s *fullOpsStore) Analytics(_ context.Context, f AnalyticsFilter) (Analytics, error) {
	if s.analyticsResult != nil {
		out := *s.analyticsResult
		out.Since, out.Until = f.Since, f.Until
		return out, nil
	}
	return s.testStore.Analytics(context.Background(), f)
}

func (s *fullOpsStore) TrustedCredentialsQuery(_ context.Context, _ time.Duration, q TrustedCredentialQuery) (TrustedCredentials, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastTrustedQuery = q
	list := TrustedCredentials{Items: append([]TrustedCredential(nil), s.trustedCreds...), Total: int64(len(s.trustedCreds))}
	return applyTrustedKeyFallbackFilterSort(list, q.CredentialID, q.SampleFilter, q.Sort), nil
}

func (s *fullOpsStore) ForgetKey(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forgottenKeys = append(s.forgottenKeys, id)
	return nil
}

func (s *fullOpsStore) SetKeySampleRateBatch(_ context.Context, ids []string, rate int) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.batchSampleRates == nil {
		s.batchSampleRates = make(map[string]int)
	}
	for _, id := range ids {
		s.batchSampleRates[id] = rate
	}
	return len(ids), nil
}

func (s *fullOpsStore) AuthenticateReviewAPIKey(context.Context, string) (ReviewAPIKey, error) {
	return ReviewAPIKey{}, ErrInvalidReviewAPIKey
}
func (s *fullOpsStore) CreateReviewAPIKey(_ context.Context, name, note string) (ReviewAPIKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reviewKeys == nil {
		s.reviewKeys = map[string]ReviewAPIKey{}
	}
	k := ReviewAPIKey{ID: "rak_1", Name: name, Note: note, Secret: "sk-sael-review-secret", Prefix: "sk-sael-review-123", Masked: "sk-sael-review-123******"}
	s.reviewKeys[k.ID] = k
	return k, nil
}
func (s *fullOpsStore) ListReviewAPIKeys(context.Context) ([]ReviewAPIKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ReviewAPIKey, 0, len(s.reviewKeys))
	for _, k := range s.reviewKeys {
		out = append(out, k)
	}
	return out, nil
}
func (s *fullOpsStore) RevokeReviewAPIKey(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, ok := s.reviewKeys[id]
	if !ok {
		return ErrNotFound
	}
	now := time.Now().UTC()
	k.RevokedAt = &now
	s.reviewKeys[id] = k
	return nil
}
func (s *fullOpsStore) RecordReviewAPIStat(context.Context, ReviewAPIStat) error { return nil }
func (s *fullOpsStore) ReviewAPIOverview(context.Context, time.Time, time.Time) (ReviewAPIOverview, error) {
	return ReviewAPIOverview{}, nil
}
func (s *fullOpsStore) UpdateReviewAPIKey(_ context.Context, id string, name, note *string, disabled *bool) (ReviewAPIKey, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, ok := s.reviewKeys[id]
	if !ok {
		return ReviewAPIKey{}, ErrNotFound
	}
	if name != nil {
		k.Name = *name
	}
	if note != nil {
		k.Note = *note
	}
	if disabled != nil {
		if s.reviewKeyDisabled == nil {
			s.reviewKeyDisabled = map[string]bool{}
		}
		s.reviewKeyDisabled[id] = *disabled
	}
	s.reviewKeys[id] = k
	return k, nil
}

type mockReviewCacheAdmin struct {
	status ReviewCacheStatus
	purged int64
	err    error
}

func (m *mockReviewCacheAdmin) Lookup(context.Context, []string) (map[string]bool, error) {
	return map[string]bool{}, nil
}
func (m *mockReviewCacheAdmin) Save(context.Context, map[string]bool) error { return nil }
func (m *mockReviewCacheAdmin) Status(context.Context) (ReviewCacheStatus, error) {
	return m.status, m.err
}
func (m *mockReviewCacheAdmin) Configure(_ context.Context, cfg ReviewCacheConfig) error {
	m.status.ReviewCacheConfig = cfg
	return m.err
}
func (m *mockReviewCacheAdmin) PurgeReviewCache(context.Context) (int64, error) {
	if m.err != nil {
		return 0, m.err
	}
	n := m.purged
	m.status.Entries = 0
	return n, nil
}

func TestRuntimeUnifiedHealthDiagnosisAndUpstreamProbe(t *testing.T) {
	var seenAuth, seenAPIKey, seenCookie string
	var probeStatus = http.StatusUnauthorized // Typical unauthenticated upstream reply
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		seenAPIKey = r.Header.Get("X-Api-Key")
		seenCookie = r.Header.Get("Cookie")
		w.WriteHeader(probeStatus)
	}))
	defer upstream.Close()

	base := &testStore{
		policy:   activePolicy(),
		upstream: UpstreamConfig{BaseURL: upstream.URL},
		jev:      JevConfig{BaseURL: "https://jev.example/v1", Model: "jev", APIKey: "secret"},
	}
	store := &fullOpsStore{
		testStore:       base,
		pgLatency:       4 * time.Millisecond,
		redisLatency:    2 * time.Millisecond,
		redisUsed:       10 << 20,
		redisMax:        256 << 20,
		policyUpdatedAt: time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC),
		sessionBlocks: map[string]SessionBlockRecord{
			"sb-1": {ID: "sb-1", Scope: "explicit", KeyPreview: "sk-ab***", ExpiresAt: time.Now().Add(5 * time.Minute)},
		},
	}
	s := New(store, &testClassifier{answers: fullAnswers(nil)}, "secret")
	s.ReviewCache = &mockReviewCacheAdmin{status: ReviewCacheStatus{Available: true, Entries: 42, Lookups: 100, Hits: 75}}
	defer s.Close()

	// 1. Probe upstream — must NOT send secrets and treats <500 as reachable.
	probeW := adminRequest(t, s, http.MethodPost, "/admin/upstream/probe", "")
	if probeW.Code != http.StatusOK {
		t.Fatalf("probe status=%d body=%s", probeW.Code, probeW.Body.String())
	}
	var probeRes UpstreamProbeResult
	if err := json.Unmarshal(probeW.Body.Bytes(), &probeRes); err != nil {
		t.Fatal(err)
	}
	if !probeRes.OK || probeRes.StatusCode != http.StatusUnauthorized || probeRes.URL != upstream.URL || probeRes.Error != "" {
		t.Fatalf("unexpected probe result: %+v", probeRes)
	}
	if seenAuth != "" || seenAPIKey != "" || seenCookie != "" {
		t.Fatalf("probe leaked auth headers: auth=%q apiKey=%q cookie=%q", seenAuth, seenAPIKey, seenCookie)
	}

	// 2. Runtime healthy view
	rtW := adminRequest(t, s, http.MethodGet, "/admin/runtime", "")
	if rtW.Code != http.StatusOK {
		t.Fatalf("runtime status=%d body=%s", rtW.Code, rtW.Body.String())
	}
	var rt RuntimeResponse
	if err := json.Unmarshal(rtW.Body.Bytes(), &rt); err != nil {
		t.Fatal(err)
	}
	if rt.HealthScore != 100 || rt.Classifier != "not_checked" || rt.ClassifierMode == "" {
		t.Fatalf("unexpected healthy runtime: %+v", rt)
	}
	if rt.Dependencies.Postgres.Status != "ok" || rt.Dependencies.Redis.Status != "ok" || rt.Dependencies.ReviewCache.Status != "ok" || rt.Dependencies.ReviewCache.HitRate != 0.75 || rt.Dependencies.Upstream.Status != "ok" {
		t.Fatalf("unexpected dependencies: %+v", rt.Dependencies)
	}
	if rt.ActiveSessionBlocks != 1 || rt.PolicyUpdatedAt == "" || rt.Guardrails.MaxBodyBytes == 0 || rt.Guardrails.HeapAllocBytes == 0 {
		t.Fatalf("unexpected guardrails/meta: blocks=%d updated=%q guardrails=%+v", rt.ActiveSessionBlocks, rt.PolicyUpdatedAt, rt.Guardrails)
	}

	// 3. Degrade dependencies + probe 502 and verify deterministic score drop & sorted diagnosis
	probeStatus = http.StatusBadGateway
	_ = adminRequest(t, s, http.MethodPost, "/admin/upstream/probe", "")
	store.spooling, store.spoolBytes, store.spoolLines = true, 4096, 12
	store.redisErr = errors.New("redis down")
	s.markClassifier(errors.New("timeout"), true)

	rtW2 := adminRequest(t, s, http.MethodGet, "/admin/runtime", "")
	var rt2 RuntimeResponse
	if err := json.Unmarshal(rtW2.Body.Bytes(), &rt2); err != nil {
		t.Fatal(err)
	}
	if rt2.HealthScore >= 50 || rt2.Classifier != "error" || rt2.LastErrorKind != "classifier_timeout" {
		t.Fatalf("expected degraded health score and classifier error: %+v", rt2)
	}
	if rt2.Dependencies.Postgres.Status != "degraded" || !rt2.Dependencies.Postgres.Spooling || rt2.Dependencies.Redis.Status != "error" || rt2.Dependencies.Upstream.Status != "error" {
		t.Fatalf("expected degraded deps: %+v", rt2.Dependencies)
	}
	if len(rt2.Diagnosis) < 4 || rt2.Diagnosis[0].Severity != "critical" {
		t.Fatalf("expected critical diagnosis sorted first: %+v", rt2.Diagnosis)
	}
}

func TestSessionBlocksListUnfreezeAndBatchWithAuditLog(t *testing.T) {
	store := &fullOpsStore{
		testStore: &testStore{policy: activePolicy()},
		sessionBlocks: map[string]SessionBlockRecord{
			"sb-active-1": {ID: "sb-active-1", Scope: "explicit", KeyPreview: "sk-1***", SceneID: "s1", SceneName: "S1", BlockedAt: time.Now().Add(-time.Minute), ExpiresAt: time.Now().Add(10 * time.Minute), KeyCount: 2},
			"sb-active-2": {ID: "sb-active-2", Scope: "history", KeyPreview: "sk-2***", SceneID: "s1", SceneName: "S1", BlockedAt: time.Now().Add(-time.Minute), ExpiresAt: time.Now().Add(10 * time.Minute), KeyCount: 3},
			"sb-expired":  {ID: "sb-expired", Scope: "explicit", ExpiresAt: time.Now().Add(-time.Minute)},
		},
	}
	s := New(store, &testClassifier{}, "secret")
	defer s.Close()

	// List excludes expired entries and recomputes TTL.
	w := adminRequest(t, s, http.MethodGet, "/admin/session-blocks", "")
	var listed struct {
		Items []SessionBlockRecord `json:"items"`
		Total int                  `json:"total"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listed); err != nil || w.Code != http.StatusOK || listed.Total != 2 {
		t.Fatalf("list session blocks: status=%d err=%v body=%s", w.Code, err, w.Body.String())
	}
	for _, item := range listed.Items {
		if item.TTLRemainingSeconds <= 0 {
			t.Fatalf("expected positive ttl_remaining_seconds: %+v", item)
		}
	}

	// Single unfreeze
	w = adminRequest(t, s, http.MethodDelete, "/admin/session-blocks/sb-active-1", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"unfrozen":true`) || !strings.Contains(w.Body.String(), `"sael:session:sb-active-1"`) {
		t.Fatalf("unfreeze single: %d %s", w.Code, w.Body.String())
	}

	// Missing id -> 404
	if w := adminRequest(t, s, http.MethodDelete, "/admin/session-blocks/does-not-exist", ""); w.Code != http.StatusNotFound {
		t.Fatalf("missing session block returned %d, want 404", w.Code)
	}

	// Batch unfreeze (ignores already-missing IDs)
	w = adminRequest(t, s, http.MethodPost, "/admin/session-blocks/unfreeze-batch", `{"ids":["sb-active-2","missing"]}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"unfrozen":1`) {
		t.Fatalf("unfreeze batch: %d %s", w.Code, w.Body.String())
	}
	if len(store.auditLogs) != 2 || store.auditLogs[0].Action != "session_block.unfreeze" || store.auditLogs[1].Action != "session_block.unfreeze_batch" {
		t.Fatalf("expected audit logs for session unfreezes: %+v", store.auditLogs)
	}
	if store.auditLogs[0].Summary != "解冻会话 sb-active-1" {
		t.Fatalf("unexpected unfreeze summary: %q", store.auditLogs[0].Summary)
	}
}

func TestPolicyOptimisticLockConflictAndRollback(t *testing.T) {
	initial := activePolicy()
	initial.TrustedKeyIdleDays = 30
	store := &fullOpsStore{
		testStore: &testStore{
			policy: initial,
			jev:    JevConfig{BaseURL: "https://jev.example/v1", Model: "jev", APIKey: "secret"},
		},
		policyUpdatedAt: time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC),
	}
	s := New(store, &testClassifier{}, "secret")
	defer s.Close()

	// GET /admin/policy returns updated_at
	getW := adminRequest(t, s, http.MethodGet, "/admin/policy", "")
	var policyResp map[string]any
	if err := json.Unmarshal(getW.Body.Bytes(), &policyResp); err != nil || getW.Code != http.StatusOK {
		t.Fatalf("get policy: %d %s", getW.Code, getW.Body.String())
	}
	updatedAt, _ := policyResp["updated_at"].(string)
	if updatedAt == "" {
		t.Fatalf("missing updated_at on GET /admin/policy: %s", getW.Body.String())
	}

	// PATCH with stale expected_updated_at -> 409 Conflict with latest
	staleW := adminRequest(t, s, http.MethodPatch, "/admin/policy", `{"trusted_key_idle_days":90,"expected_updated_at":"2020-01-01T00:00:00Z"}`)
	if staleW.Code != http.StatusConflict {
		t.Fatalf("expected 409 conflict, got %d: %s", staleW.Code, staleW.Body.String())
	}
	var conflict map[string]any
	if err := json.Unmarshal(staleW.Body.Bytes(), &conflict); err != nil || conflict["error"] != "conflict" || conflict["latest"] == nil {
		t.Fatalf("invalid 409 envelope: %s", staleW.Body.String())
	}

	// PATCH with matching expected_updated_at succeeds
	okW := adminRequest(t, s, http.MethodPatch, "/admin/policy", `{"trusted_key_idle_days":60,"expected_updated_at":"`+updatedAt+`"}`)
	if okW.Code != http.StatusOK || store.policy.TrustedKeyIdleDays != 60 {
		t.Fatalf("expected 200 on matching lock: %d %s", okW.Code, okW.Body.String())
	}

	// GET /admin/policy-changes returns entries with ID
	chW := adminRequest(t, s, http.MethodGet, "/admin/policy-changes", "")
	var changes []PolicyChangeRecord
	if err := json.Unmarshal(chW.Body.Bytes(), &changes); err != nil || len(changes) != 1 || changes[0].ID != 1 {
		t.Fatalf("policy changes: %d %s", chW.Code, chW.Body.String())
	}

	// POST /admin/policy-changes/1/rollback restores idle days back to 30
	rbW := adminRequest(t, s, http.MethodPost, "/admin/policy-changes/1/rollback", "")
	if rbW.Code != http.StatusOK || store.policy.TrustedKeyIdleDays != 30 {
		t.Fatalf("rollback failed: %d idle=%d body=%s", rbW.Code, store.policy.TrustedKeyIdleDays, rbW.Body.String())
	}
	if len(store.auditLogs) < 2 || store.auditLogs[len(store.auditLogs)-1].Action != "policy.rollback" {
		t.Fatalf("rollback audit log missing: %+v", store.auditLogs)
	}
}

func TestTrustedKeysFilterSortDeleteBatchCachePurgeAndReviewAPIKeyPatch(t *testing.T) {
	now := time.Now().UTC()
	store := &fullOpsStore{
		testStore: &testStore{policy: activePolicy()},
		trustedCreds: []TrustedCredential{
			{ID: "k-full", MaskedKey: "sk-full***", SampleRate: 100, LastSeenAt: now},
			{ID: "k-partial", MaskedKey: "sk-part***", SampleRate: 25, LastSeenAt: now.Add(-time.Minute)},
			{ID: "k-exempt", MaskedKey: "sk-ex***", SampleRate: 0, LastSeenAt: now.Add(-2 * time.Minute)},
		},
		reviewKeys: map[string]ReviewAPIKey{
			"rak_1": {ID: "rak_1", Name: "Old Name", Note: "Old Note", Prefix: "sk-sael-review-123", Masked: "sk-sael-review-123******", Secret: "top-secret"},
		},
	}
	cache := &mockReviewCacheAdmin{status: ReviewCacheStatus{Available: true, Entries: 15}, purged: 15}
	s := New(store, &testClassifier{}, "secret")
	s.ReviewCache = cache
	defer s.Close()

	// sample_filter=partial
	w := adminRequest(t, s, http.MethodGet, "/admin/trusted-keys?sample_filter=partial&sort=sample_rate", "")
	var list TrustedCredentials
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || w.Code != http.StatusOK || len(list.Items) != 1 || list.Items[0].ID != "k-partial" {
		t.Fatalf("trusted keys partial filter: %d %+v", w.Code, list)
	}
	// sort=sample_rate ascending
	w = adminRequest(t, s, http.MethodGet, "/admin/trusted-keys?sample_filter=all&sort=sample_rate", "")
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || len(list.Items) != 3 || list.Items[0].ID != "k-exempt" || list.Items[2].ID != "k-full" {
		t.Fatalf("trusted keys sort: %d %+v", w.Code, list)
	}
	// Invalid filter -> 400
	if w := adminRequest(t, s, http.MethodGet, "/admin/trusted-keys?sample_filter=bogus", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("invalid sample_filter status=%d", w.Code)
	}

	// DELETE /admin/trusted-keys/{id}
	w = adminRequest(t, s, http.MethodDelete, "/admin/trusted-keys/k-exempt", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"deleted":true`) || len(store.forgottenKeys) != 1 || store.forgottenKeys[0] != "k-exempt" {
		t.Fatalf("delete trusted key: %d %s forgotten=%v", w.Code, w.Body.String(), store.forgottenKeys)
	}

	// POST /admin/trusted-keys/sampling-batch
	w = adminRequest(t, s, http.MethodPost, "/admin/trusted-keys/sampling-batch", `{"ids":["k-full","k-partial"],"sample_rate":40}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"updated":2`) || store.batchSampleRates["k-full"] != 40 {
		t.Fatalf("sampling batch: %d %s rates=%v", w.Code, w.Body.String(), store.batchSampleRates)
	}

	// POST /admin/review-cache/purge
	w = adminRequest(t, s, http.MethodPost, "/admin/review-cache/purge", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"purged":15`) {
		t.Fatalf("cache purge: %d %s", w.Code, w.Body.String())
	}

	// PATCH /admin/review-api/keys/{id}
	w = adminRequest(t, s, http.MethodPatch, "/admin/review-api/keys/rak_1", `{"name":"New Name","note":"Updated Note","disabled":true}`)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "top-secret") || !strings.Contains(w.Body.String(), `"disabled":true`) || !strings.Contains(w.Body.String(), `"New Name"`) {
		t.Fatalf("patch review api key: %d %s", w.Code, w.Body.String())
	}
	if !store.reviewKeyDisabled["rak_1"] {
		t.Fatal("disabled flag not persisted")
	}
}

func TestObservedModelsEnrichedAnalyticsAndAuditLogs(t *testing.T) {
	p := activePolicy()
	p.Scenes[0].Models = []string{"gpt-4.1", "claude-3-7-sonnet"}
	rpm1m := int64(42)
	store := &fullOpsStore{
		testStore:      &testStore{policy: p},
		observedModels: []string{"gemini-2.5-pro", "gpt-4.1"},
		analyticsResult: &Analytics{
			CurrentRPM:  &rpm1m,
			StepSeconds: 60,
			FoldedTotal: 7,
			Traffic: []TrafficPoint{
				{Time: time.Now().UTC().Add(-2 * time.Minute), Outcome: "clean", Count: 100, ClassifierCalls: 100, ClassifierSumMS: 12000},
				{Time: time.Now().UTC().Add(-1 * time.Minute), Outcome: "blocked", Count: 20, ClassifierCalls: 20, ClassifierSumMS: 6000},
			},
			Previous: []TrafficPoint{
				{Outcome: "clean", Count: 80},
				{Outcome: "blocked", Count: 10},
			},
			Distributions: []DistributionPoint{
				{Metric: "classifier_ms", Upper: 50, Count: 50},
				{Metric: "classifier_ms", Upper: 150, Count: 45},
				{Metric: "classifier_ms", Upper: 500, Count: 4},
				{Metric: "classifier_ms", Upper: 1000, Count: 1},
			},
		},
	}
	s := New(store, &testClassifier{}, "secret")
	defer s.Close()

	// GET /admin/models combines observed + scene models, deduplicated & sorted
	w := adminRequest(t, s, http.MethodGet, "/admin/models", "")
	var modelsResp struct {
		Models []string `json:"models"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &modelsResp); err != nil || w.Code != http.StatusOK {
		t.Fatalf("models: %d %s", w.Code, w.Body.String())
	}
	want := []string{"claude-3-7-sonnet", "gemini-2.5-pro", "gpt-4.1"}
	if strings.Join(modelsResp.Models, ",") != strings.Join(want, ",") {
		t.Fatalf("models=%v, want %v", modelsResp.Models, want)
	}

	// GET /admin/analytics exposes folded_total, previous_total, latency_percentiles, latency_histogram, realtime
	w = adminRequest(t, s, http.MethodGet, "/admin/analytics?minutes=60&granularity=1m", "")
	var analytics Analytics
	if err := json.Unmarshal(w.Body.Bytes(), &analytics); err != nil || w.Code != http.StatusOK {
		t.Fatalf("analytics: %d %s", w.Code, w.Body.String())
	}
	if analytics.FoldedTotal != 7 || analytics.PreviousTotal != 90 {
		t.Fatalf("folded=%d prev=%d", analytics.FoldedTotal, analytics.PreviousTotal)
	}
	if analytics.LatencyPercentiles == nil || analytics.LatencyPercentiles.P50 != 50 || analytics.LatencyPercentiles.P95 != 150 || analytics.LatencyPercentiles.P99 != 500 || analytics.LatencyPercentiles.Max != 1000 || analytics.LatencyPercentiles.Avg != 150 {
		t.Fatalf("unexpected latency percentiles: %+v", analytics.LatencyPercentiles)
	}
	if len(analytics.LatencyHistogram) == 0 || analytics.Realtime == nil || analytics.Realtime.PeakRPM < 100 {
		t.Fatalf("unexpected histogram/realtime: hist=%+v rt=%+v", analytics.LatencyHistogram, analytics.Realtime)
	}

	// Audit log query + secret redaction check on PUT /admin/jev
	_ = adminRequest(t, s, http.MethodPut, "/admin/jev", `{"base_url":"https://jev.example/v1","model":"jev-v2","api_key":"never-in-audit-log"}`)
	auditW := adminRequest(t, s, http.MethodGet, "/admin/audit-logs?action=jev.update", "")
	if auditW.Code != http.StatusOK || strings.Contains(auditW.Body.String(), "never-in-audit-log") {
		t.Fatalf("audit log failed or leaked secret: %d %s", auditW.Code, auditW.Body.String())
	}
	var page AdminAuditLogPage
	if err := json.Unmarshal(auditW.Body.Bytes(), &page); err != nil || page.Total != 1 || len(page.Items) != 1 || page.Items[0].Action != "jev.update" {
		t.Fatalf("unexpected audit page: %+v", page)
	}
}

func TestAdminSessionsListAndImmediateRevocation(t *testing.T) {
	s, _, _ := makeServer(t, activePolicy(), &testClassifier{})

	loginWithUA := func(ua string) *http.Cookie {
		r := authorizedRequest(http.MethodPost, "/admin/login", strings.NewReader(`{"password":"secret"}`))
		r.Header.Set("User-Agent", ua)
		w := httptest.NewRecorder()
		s.AdminHandler().ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("login failed: %d", w.Code)
		}
		for _, c := range w.Result().Cookies() {
			if c.Name == "sael_session" {
				return c
			}
		}
		t.Fatal("missing session cookie")
		return nil
	}

	c1 := loginWithUA("Browser-One/1.0")
	c2 := loginWithUA("Browser-Two/2.0")

	req := authorizedRequest(http.MethodGet, "/admin/sessions", http.NoBody)
	req.AddCookie(c1)
	w := httptest.NewRecorder()
	s.AdminHandler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("list sessions: %d %s", w.Code, w.Body.String())
	}
	var listed struct {
		Items []AdminSessionMeta `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listed); err != nil || len(listed.Items) != 2 {
		t.Fatalf("expected 2 sessions: %s %v", w.Body.String(), err)
	}

	var otherID string
	currentCount := 0
	for _, item := range listed.Items {
		if item.ID == c1.Value || item.ID == c2.Value {
			t.Fatal("raw cookie token leaked in session list")
		}
		if item.Current {
			currentCount++
		} else {
			otherID = item.ID
		}
	}
	if currentCount != 1 || otherID == "" {
		t.Fatalf("expected exactly one current session and one peer session: %+v", listed.Items)
	}

	// Revoke c2 using c1
	delReq := authorizedRequest(http.MethodDelete, "/admin/sessions/"+otherID, http.NoBody)
	delReq.AddCookie(c1)
	delW := httptest.NewRecorder()
	s.AdminHandler().ServeHTTP(delW, delReq)
	if delW.Code != http.StatusOK || !strings.Contains(delW.Body.String(), `"revoked":true`) {
		t.Fatalf("revoke session: %d %s", delW.Code, delW.Body.String())
	}

	// c2 MUST now be rejected immediately with 401
	checkC2 := authorizedRequest(http.MethodGet, "/admin/session", http.NoBody)
	checkC2.AddCookie(c2)
	checkW := httptest.NewRecorder()
	s.AdminHandler().ServeHTTP(checkW, checkC2)
	if checkW.Code != http.StatusUnauthorized {
		t.Fatalf("revoked session remained valid: %d", checkW.Code)
	}

	// Deleting nonexistent session returns 404
	missReq := authorizedRequest(http.MethodDelete, "/admin/sessions/nonexistent-id", http.NoBody)
	missReq.AddCookie(c1)
	missW := httptest.NewRecorder()
	s.AdminHandler().ServeHTTP(missW, missReq)
	if missW.Code != http.StatusNotFound {
		t.Fatalf("missing session delete returned %d, want 404", missW.Code)
	}
}

func TestOperatorCopyAndAuditSummaries(t *testing.T) {
	// 1. formatHumanBytes
	byteCases := []struct {
		in   int64
		want string
	}{
		{0, "0 B"},
		{512, "512 B"},
		{1024, "1 KB"},
		{512 << 20, "512 MB"},
		{1 << 30, "1 GB"},
		{1536 << 20, "1.5 GB"},
		{1 << 40, "1 TB"},
	}
	for _, tc := range byteCases {
		if got := formatHumanBytes(tc.in); got != tc.want {
			t.Fatalf("formatHumanBytes(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// 2. policy.update audit summary uses 开启/关闭 instead of %t
	p := activePolicy()
	p.ReviewAPIEnabled = false
	store := &fullOpsStore{
		testStore: &testStore{
			policy: p,
			jev:    JevConfig{BaseURL: "https://jev.example/v1", Model: "jev", APIKey: "secret"},
		},
	}
	s := New(store, &testClassifier{}, "secret")
	defer s.Close()
	w := adminRequest(t, s, http.MethodPatch, "/admin/policy", `{"enabled":true,"review_api_enabled":false}`)
	if w.Code != http.StatusOK {
		t.Fatalf("patch policy: %d %s", w.Code, w.Body.String())
	}
	if len(store.auditLogs) != 1 || store.auditLogs[0].Summary != "更新审核策略（场景数：1，网关审核：开启，审核 API：关闭）" {
		t.Fatalf("unexpected policy.update audit logs: %+v", store.auditLogs)
	}

	// 3. classifierErrorKindLabel + evaluateRuntimeHealth copy
	kindCases := []struct {
		kind string
		want string
	}{
		{"classifier_timeout", "分类器响应超时"},
		{"classifier_unreachable", "无法连接分类器"},
		{"classifier_http_error", "分类器返回异常状态"},
		{"something_else", "分类服务异常"},
	}
	for _, tc := range kindCases {
		resp := RuntimeResponse{
			LastErrorKind: tc.kind,
			Dependencies: RuntimeDependencies{
				Postgres:    PostgresDependencyStatus{Status: "ok"},
				Redis:       RedisDependencyStatus{Status: "ok", UsedMemoryBytes: 90, MaxMemoryBytes: 100},
				ReviewCache: ReviewCacheDependencyStatus{Status: "ok"},
				Classifier:  ClassifierDependencyStatus{Status: "error"},
				Upstream:    UpstreamDependencyStatus{Status: "unknown"},
			},
			Guardrails:          RuntimeGuardrails{AsyncReviewConcurrency: 10, ReviewActive: 9},
			ActiveSessionBlocks: 2,
		}
		_, diag := evaluateRuntimeHealth(resp, activePolicy(), true)
		joined := ""
		for _, d := range diag {
			joined += d.Title + "|" + d.Impact + "|" + d.Action + "\n"
		}
		for _, want := range []string{
			"内存接近上限，可能触发缓存淘汰或写入抖动",
			tc.want,
			"前往系统管理配置上游服务地址并探测连通性",
			"非阻塞场景可能因并发已满跳过审核",
			"命中会话冻结策略的调用方在冻结到期前将被拦截",
		} {
			if !strings.Contains(joined, want) {
				t.Fatalf("kind=%s diagnosis missing %q in:\n%s", tc.kind, want, joined)
			}
		}
		for _, banned := range []string{"maxmemory", "review_busy", "前往设置页", "Base URL", "TTL", "审查", "可信密钥", tc.kind} {
			if strings.Contains(joined, banned) {
				t.Fatalf("kind=%s diagnosis leaked %q in:\n%s", tc.kind, banned, joined)
			}
		}
	}

	// 4. Redis error + unconfigured classifier (enabled and disabled)
	for _, enabled := range []bool{true, false} {
		pol := activePolicy()
		pol.Enabled = enabled
		pol.ReviewAPIEnabled = false
		resp := RuntimeResponse{
			Dependencies: RuntimeDependencies{
				Postgres:    PostgresDependencyStatus{Status: "ok"},
				Redis:       RedisDependencyStatus{Status: "error"},
				ReviewCache: ReviewCacheDependencyStatus{Status: "ok"},
				Classifier:  ClassifierDependencyStatus{Status: "unconfigured"},
				Upstream:    UpstreamDependencyStatus{URL: "https://upstream.example", Status: "ok"},
			},
		}
		_, diag := evaluateRuntimeHealth(resp, pol, true)
		joined := ""
		for _, d := range diag {
			joined += d.Title + "|" + d.Impact + "|" + d.Action + "\n"
		}
		if !strings.Contains(joined, "可信凭证缓存") || !strings.Contains(joined, "前往系统管理") {
			t.Fatalf("enabled=%v diagnosis missing expected copy:\n%s", enabled, joined)
		}
		for _, banned := range []string{"可信密钥", "前往设置页", "审查"} {
			if strings.Contains(joined, banned) {
				t.Fatalf("enabled=%v diagnosis leaked %q:\n%s", enabled, banned, joined)
			}
		}
	}
}
