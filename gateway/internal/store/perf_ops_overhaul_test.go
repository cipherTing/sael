package store

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/cipherTing/sael/gateway/internal/gateway"
	"github.com/cipherTing/sael/gateway/internal/policy"
)

// --- Pure unit tests (run everywhere without external DB/Redis) ---

func TestTouchCacheDebounceIdleChangeAndEviction(t *testing.T) {
	var tc touchCache
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	idle30d := 30 * 24 * time.Hour

	if tc.fresh("k1", idle30d, now) {
		t.Fatal("empty cache reported fresh")
	}
	tc.mark("k1", idle30d, now)
	if !tc.fresh("k1", idle30d, now.Add(29*time.Second)) {
		t.Fatal("entry should remain fresh within 30s debounce window")
	}
	if tc.fresh("k1", idle30d, now.Add(30*time.Second)) {
		t.Fatal("entry should expire at 30s debounce window")
	}
	// Changing idle duration must invalidate cached touch immediately.
	if tc.fresh("k1", 7*24*time.Hour, now.Add(time.Second)) {
		t.Fatal("changed idle duration hit stale cache entry")
	}
	// Short idle duration scales debounce window to idle/4.
	shortIdle := 4 * time.Second
	tc.mark("short", shortIdle, now)
	if !tc.fresh("short", shortIdle, now.Add(500*time.Millisecond)) {
		t.Fatal("short idle entry should be fresh within idle/4")
	}
	if tc.fresh("short", shortIdle, now.Add(time.Second)) {
		t.Fatal("short idle entry should expire at idle/4")
	}
	tc.delete("k1")
	if tc.fresh("k1", idle30d, now.Add(time.Second)) {
		t.Fatal("deleted entry remained fresh")
	}
	tc.sweep(now.Add(time.Minute))
	if len(tc.entries) != 0 {
		t.Fatalf("sweep left expired entries: %d", len(tc.entries))
	}
}

func TestSpoolCapAndSpoolStatus(t *testing.T) {
	dir := t.TempDir()
	spoolPath := filepath.Join(dir, "events.jsonl")
	pg := &PG{spoolPath: spoolPath, maxSpoolBytes: 256}

	spooling, bytesPending, lines := pg.SpoolStatus()
	if spooling || bytesPending != 0 || lines != 0 {
		t.Fatalf("empty spool status = (%v, %d, %d)", spooling, bytesPending, lines)
	}

	item := map[string]string{"id": "1", "msg": strings.Repeat("a", 80)}
	if err := appendSpoolWithLimit(spoolPath, item, pg.spoolLimit()); err != nil {
		t.Fatalf("first append failed: %v", err)
	}
	if err := appendSpoolWithLimit(spoolPath, item, pg.spoolLimit()); err != nil {
		t.Fatalf("second append failed: %v", err)
	}
	// Third append exceeds 256 bytes and must return ErrSpoolFull.
	if err := appendSpoolWithLimit(spoolPath, item, pg.spoolLimit()); !errors.Is(err, ErrSpoolFull) {
		t.Fatalf("expected ErrSpoolFull, got %v", err)
	}

	spooling, bytesPending, lines = pg.SpoolStatus()
	if !spooling || bytesPending <= 0 || lines != 2 {
		t.Fatalf("unexpected spool status = (%v, %d, %d)", spooling, bytesPending, lines)
	}

	// RedisStore.SpoolStatus combines PG and Redis spool files.
	rs := &RedisStore{PG: pg, maxSpoolBytes: 512}
	if err := appendSpoolWithLimit(spoolPath+".redis", item, rs.redisSpoolLimit()); err != nil {
		t.Fatalf("redis spool append failed: %v", err)
	}
	rSpooling, rBytes, rLines := rs.SpoolStatus()
	if !rSpooling || rBytes <= bytesPending || rLines != 3 {
		t.Fatalf("unexpected redis combined spool status = (%v, %d, %d)", rSpooling, rBytes, rLines)
	}
}

func TestReviewStatInMemoryPreAggregation(t *testing.T) {
	base := time.Date(2026, 12, 20, 10, 0, 15, 500_000_000, time.UTC)
	stats := make([]gateway.ReviewAPIStat, 0, 100)
	for i := 0; i < 100; i++ {
		outcome := "allowed"
		cacheHit := false
		var scenes []gateway.ReviewAPIScene
		if i%4 == 0 {
			outcome = "blocked"
			cacheHit = true
			scenes = []gateway.ReviewAPIScene{{ID: "s1", Name: "Scene One"}}
		}
		stats = append(stats, gateway.ReviewAPIStat{
			Time:       base.Add(time.Duration(i%2) * time.Second),
			APIKeyID:   "rak_1",
			Outcome:    outcome,
			DurationMS: 42,
			CacheHit:   cacheHit,
			Scenes:     scenes,
		})
	}
	agg := aggregateReviewStats(stats)
	if len(agg.seconds) != 2 {
		t.Fatalf("expected 2 second buckets, got %d", len(agg.seconds))
	}
	var secTotal int64
	for _, s := range agg.seconds {
		secTotal += s.Count
	}
	if secTotal != 100 {
		t.Fatalf("second bucket sum = %d, want 100", secTotal)
	}
	if len(agg.counts) != 2 {
		t.Fatalf("expected 2 (bucket,key,outcome) rows, got %d", len(agg.counts))
	}
	var countTotal, cacheTotal, durTotal int64
	for _, c := range agg.counts {
		countTotal += c.Count
		cacheTotal += c.CacheHits
		durTotal += c.DurationSumMS
	}
	if countTotal != 100 || cacheTotal != 25 || durTotal != 4200 {
		t.Fatalf("counts=(%d, cache=%d, dur=%d)", countTotal, cacheTotal, durTotal)
	}
	if len(agg.scenes) != 1 || agg.scenes[0].Count != 25 {
		t.Fatalf("unexpected scenes: %+v", agg.scenes)
	}
	if len(agg.latencies) != 1 || agg.latencies[0].UpperMS != 50 || agg.latencies[0].Count != 100 {
		t.Fatalf("unexpected latencies: %+v", agg.latencies)
	}
}

func TestConcurrentEnqueueRLockAndShutdownRaceFree(t *testing.T) {
	s := &RedisStore{
		queue:        make(chan ingestItem, 64),
		stopCh:       make(chan struct{}),
		producerDone: make(chan struct{}),
	}
	// Drain queue asynchronously to simulate produce().
	go func() {
		defer close(s.producerDone)
		for range s.queue {
		}
	}()

	var wg sync.WaitGroup
	var accepted atomic.Int64
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				if err := s.Increment(context.Background(), gateway.Count{Protocol: "openai_chat", Outcome: "clean"}); err == nil {
					accepted.Add(1)
				}
			}
		}(g)
	}
	time.Sleep(2 * time.Millisecond)
	s.accepting.Lock()
	s.closed = true
	close(s.stopCh)
	s.accepting.Unlock()
	s.enqueues.Wait()
	close(s.queue)
	<-s.producerDone
	wg.Wait()

	if accepted.Load() == 0 {
		t.Fatal("no concurrent enqueues succeeded before close")
	}
	if err := s.Increment(context.Background(), gateway.Count{}); err == nil {
		t.Fatal("enqueue after close succeeded")
	}
}

func TestLatencySummaryAndDistinctModels(t *testing.T) {
	distributions := []gateway.DistributionPoint{
		{Metric: "review_ms", Upper: 20, Count: 50},
		{Metric: "review_ms", Upper: 100, Count: 40},
		{Metric: "review_ms", Upper: 500, Count: 8},
		{Metric: "review_ms", Upper: 2000, Count: 2},
		{Metric: "cache_hit", Upper: 0, Count: 999}, // ignored for latency
	}
	traffic := []gateway.TrafficPoint{
		{Model: "gpt-4o", ClassifierCalls: 100, ClassifierSumMS: 8500},
		{Model: "claude-3", ClassifierCalls: 0, ClassifierSumMS: 0},
		{Model: "gpt-4o", ClassifierCalls: 0, ClassifierSumMS: 0},
		{Model: "", ClassifierCalls: 0, ClassifierSumMS: 0},
	}
	pcts, hist := computeLatencySummary(distributions, traffic)
	if pcts.P50 != 20 || pcts.P95 != 500 || pcts.P99 != 2000 || pcts.Avg != 85 || pcts.Max != 2000 {
		t.Fatalf("unexpected percentiles: %+v", pcts)
	}
	histMap := map[string]int64{}
	for _, b := range hist {
		histMap[b.Bucket] = b.Count
	}
	if histMap["<=50ms"] != 50 || histMap["50-100ms"] != 40 || histMap["200-500ms"] != 8 || histMap["1-2s"] != 2 {
		t.Fatalf("unexpected histogram: %+v", hist)
	}
	models := distinctModelsFromTraffic(traffic)
	if !slices.Equal(models, []string{"claude-3", "gpt-4o"}) {
		t.Fatalf("distinct models = %v", models)
	}
}

func TestBuildEventsWhereUsesGeneratedRiskColumnsAndKeyset(t *testing.T) {
	folded := true
	before := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	where, args := buildEventsWhere(EventQuery{
		EventFilter: gateway.EventFilter{
			Since:         before.Add(-time.Hour),
			Kind:          "",
			Endpoint:      "openai_chat",
			Model:         "gpt-4o",
			Scene:         "scene-1",
			ErrorKind:     "timeout",
			CredentialID:  "cred-1",
			ClientIP:      "203.0.113.9",
			SessionID:     "sess-1",
			RequestSource: "gateway",
		},
		Transport:  "ws",
		Folded:     &folded,
		BeforeTime: before,
		BeforeID:   "evt-99",
	})
	for _, col := range []string{"risk_protocol", "risk_model", "risk_scene_id", "risk_error_kind", "risk_credential_id", "risk_client_ip", "risk_session_id", "risk_transport", "risk_text_folded", "(time, id) <"} {
		if !strings.Contains(where, col) {
			t.Fatalf("where clause missing %q: %s", col, where)
		}
	}
	if strings.Contains(where, "body->>") {
		t.Fatalf("unsearched query should not inspect body->> JSONB: %s", where)
	}
	if len(args) == 0 {
		t.Fatal("expected positional args")
	}

	// transport="http" must also match legacy rows where risk_transport=''
	httpWhere, _ := buildEventsWhere(EventQuery{Transport: "http"})
	if !strings.Contains(httpWhere, "risk_transport = 'http' OR risk_transport = ''") {
		t.Fatalf("http transport filter missed legacy empty rows: %s", httpWhere)
	}
}

func TestReviewAPIBucketSecondsAndPolicyTimestampMatching(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 123456000, time.UTC)
	if reviewAPIBucketSeconds(now.Add(-30*time.Minute), now) != 60 {
		t.Fatal("expected 1m step for <=2h")
	}
	if reviewAPIBucketSeconds(now.Add(-6*time.Hour), now) != 300 {
		t.Fatal("expected 5m step for <=12h")
	}
	if reviewAPIBucketSeconds(now.Add(-48*time.Hour), now) != 3600 {
		t.Fatal("expected 1h step for <=7d")
	}
	if reviewAPIBucketSeconds(now.Add(-30*24*time.Hour), now) != 86400 {
		t.Fatal("expected 1d step for >7d")
	}
	if !policyTimestampMatches(now, now.Truncate(time.Second)) {
		t.Fatal("RFC3339 second-precision timestamp should match")
	}
	if !policyTimestampMatches(now, now.Truncate(time.Microsecond)) {
		t.Fatal("microsecond-precision timestamp should match")
	}
	if policyTimestampMatches(now, now.Add(time.Second)) {
		t.Fatal("different timestamp should conflict")
	}
	if !matchesSampleFilter(0, "exempt") || matchesSampleFilter(50, "exempt") {
		t.Fatal("exempt filter mismatch")
	}
	if !matchesSampleFilter(50, "partial") || matchesSampleFilter(0, "partial") || matchesSampleFilter(100, "partial") {
		t.Fatal("partial filter mismatch")
	}
	if !matchesSampleFilter(100, "full") || matchesSampleFilter(99, "full") {
		t.Fatal("full filter mismatch")
	}
}

// --- Full PostgreSQL + Redis integration tests ---

func TestSchemaMigrationTrackingSkipsReRunAndSeedsLegacyDB(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	s, err := Open(ctx, dsn, filepath.Join(t.TempDir(), "spool"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var trackedCount int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM gateway_schema_migrations").Scan(&trackedCount); err != nil {
		t.Fatal(err)
	}
	if trackedCount != len(orderedMigrations) {
		t.Fatalf("tracked migrations = %d, want %d", trackedCount, len(orderedMigrations))
	}

	// Verify 017 updated default retention_days to 30 when NULL.
	p, err := s.Policy(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if p.RetentionDays != nil && *p.RetentionDays <= 0 {
		t.Fatalf("invalid retention_days after 017: %v", *p.RetentionDays)
	}

	// Record applied_at of 011, reopen, and assert 011 was NOT re-executed.
	var applied011Before time.Time
	if err := s.pool.QueryRow(ctx, "SELECT applied_at FROM gateway_schema_migrations WHERE name='011_remove_policy_version.sql'").Scan(&applied011Before); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, dsn, filepath.Join(t.TempDir(), "spool2"))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var applied011After time.Time
	if err := reopened.pool.QueryRow(ctx, "SELECT applied_at FROM gateway_schema_migrations WHERE name='011_remove_policy_version.sql'").Scan(&applied011After); err != nil {
		t.Fatal(err)
	}
	if !applied011Before.Equal(applied011After) {
		t.Fatalf("011 migration timestamp changed across restart: %v -> %v", applied011Before, applied011After)
	}

	// Simulate an existing pre-tracking DB: drop gateway_schema_migrations and verify
	// seeding recognizes 001..016 without failing or clobbering existing rows.
	if _, err := reopened.pool.Exec(ctx, "DROP TABLE gateway_schema_migrations"); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(ctx, dsn, filepath.Join(t.TempDir(), "spool3"))
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	if err := upgraded.pool.QueryRow(ctx, "SELECT count(*) FROM gateway_schema_migrations").Scan(&trackedCount); err != nil || trackedCount != len(orderedMigrations) {
		t.Fatalf("legacy seed count = %d err=%v, want %d", trackedCount, err, len(orderedMigrations))
	}
}

func TestPruneDefaultsTo30DaysAndCleansAllTables(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	s, err := Open(ctx, dsn, filepath.Join(t.TempDir(), "spool"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	_, _ = s.pool.Exec(ctx, `TRUNCATE audit_events, gateway_session_blocks, gateway_counts_minute,
		gateway_measurements_minute, gateway_scene_matches_minute, gateway_jev_errors_minute,
		review_api_counts_minute, review_api_scene_counts_minute, review_api_latency_minute,
		review_api_requests_second, replayed_counts, gateway_admin_audit_logs, gateway_alert_events`)

	oldTime := time.Now().UTC().AddDate(0, 0, -35).Truncate(time.Minute)
	newTime := time.Now().UTC().AddDate(0, 0, -5).Truncate(time.Minute)

	for _, pair := range []struct {
		tag string
		ts  time.Time
	}{{"old", oldTime}, {"new", newTime}} {
		if err := s.WriteEvent(ctx, gateway.Event{ID: "prune-" + pair.tag, Time: pair.ts, Kind: "hit", RequestID: pair.tag, Decision: policy.Decision{Action: policy.Block}}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.pool.Exec(ctx, "INSERT INTO gateway_counts_minute(bucket,protocol,model,outcome,count,last_seen) VALUES($1,'openai_chat','m','clean',1,$1)", pair.ts); err != nil {
			t.Fatal(err)
		}
		if _, err := s.pool.Exec(ctx, "INSERT INTO gateway_measurements_minute(bucket,protocol,model,metric,upper_bound,count) VALUES($1,'openai_chat','m','review_ms',100,1)", pair.ts); err != nil {
			t.Fatal(err)
		}
		if _, err := s.pool.Exec(ctx, "INSERT INTO review_api_counts_minute(bucket,key_id,outcome,count) VALUES($1,'k','allowed',1)", pair.ts); err != nil {
			t.Fatal(err)
		}
		if _, err := s.pool.Exec(ctx, "INSERT INTO review_api_latency_minute(bucket,upper_ms,count) VALUES($1,50,1)", pair.ts); err != nil {
			t.Fatal(err)
		}
		if _, err := s.pool.Exec(ctx, "INSERT INTO review_api_requests_second(second,count) VALUES($1,1)", pair.ts); err != nil {
			t.Fatal(err)
		}
		if _, err := s.pool.Exec(ctx, "INSERT INTO replayed_counts(id,created_at) VALUES($1,$2)", "rc-"+pair.tag, pair.ts); err != nil {
			t.Fatal(err)
		}
		if err := s.WriteAdminAuditLog(ctx, AdminAuditLog{Time: pair.ts, Actor: "admin", Action: "policy.update", TargetType: "policy", Summary: pair.tag}); err != nil {
			t.Fatal(err)
		}
		if err := s.WriteAlertEvent(ctx, AlertEvent{Time: pair.ts, Kind: "spool", Severity: "warning", Title: pair.tag, Message: pair.tag}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.pool.Exec(ctx, "INSERT INTO gateway_session_blocks(session_hash,expires_at) VALUES('expired', now()-interval '1 minute'), ('active', now()+interval '1 hour')"); err != nil {
		t.Fatal(err)
	}

	// days <= 0 defaults to 30 days.
	if err := s.Prune(ctx, 0); err != nil {
		t.Fatal(err)
	}

	tables := []string{
		"audit_events",
		"gateway_session_blocks",
		"gateway_counts_minute",
		"gateway_measurements_minute",
		"review_api_counts_minute",
		"review_api_latency_minute",
		"review_api_requests_second",
		"replayed_counts",
		"gateway_admin_audit_logs",
		"gateway_alert_events",
	}
	for _, tbl := range tables {
		var n int
		if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM "+tbl).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", tbl, err)
		}
		if n != 1 {
			t.Fatalf("table %s has %d rows after 30-day prune, want 1", tbl, n)
		}
	}
}

func TestRedisKeySampleRateZeroPGHotPathAndPubSubInvalidation(t *testing.T) {
	p, _ := redisFixture(t)
	ctx := context.Background()
	if err := p.InitCredentials(ctx, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))); err != nil {
		t.Fatal(err)
	}
	if _, err := p.pool.Exec(ctx, "TRUNCATE gateway_key_sampling, gateway_credentials"); err != nil {
		t.Fatal(err)
	}
	secret1, secret2 := "sk-hot-sample-1", "sk-hot-sample-2"
	id1 := gateway.CredentialFingerprint("https://relay.example", secret1)
	id2 := gateway.CredentialFingerprint("https://relay.example", secret2)
	if err := p.saveCredential(ctx, id1, "https://relay.example", secret1); err != nil {
		t.Fatal(err)
	}
	if err := p.saveCredential(ctx, id2, "https://relay.example", secret2); err != nil {
		t.Fatal(err)
	}

	r1, err := OpenRedis(ctx, p, os.Getenv("TEST_REDIS_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer r1.Close()

	// Second RedisStore sharing same PG & Redis verifies Pub/Sub invalidation.
	p2, err := Open(ctx, os.Getenv("TEST_DATABASE_URL"), filepath.Join(t.TempDir(), "spool2"))
	if err != nil {
		t.Fatal(err)
	}
	defer p2.Close()
	if err := p2.InitCredentials(ctx, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))); err != nil {
		t.Fatal(err)
	}
	r2, err := OpenRedis(ctx, p2, os.Getenv("TEST_REDIS_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer r2.Close()

	if err := r1.SetKeySampleRate(ctx, id1, 25); err != nil {
		t.Fatal(err)
	}
	if rate, err := r1.KeySampleRate(ctx, id1); err != nil || rate != 25 {
		t.Fatalf("r1 rate = %d err=%v, want 25", rate, err)
	}
	// Wait briefly for Pub/Sub invalidation on r2.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if rate, _ := r2.KeySampleRate(ctx, id1); rate == 25 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if rate, err := r2.KeySampleRate(ctx, id1); err != nil || rate != 25 {
		t.Fatalf("r2 pubsub did not refresh rate = %d err=%v, want 25", rate, err)
	}

	// Batch update and delete.
	updated, err := r1.SetKeySampleRateBatch(ctx, []string{id1, id2, "missing-id"}, 0)
	if err != nil || updated != 2 {
		t.Fatalf("batch updated=%d err=%v, want 2", updated, err)
	}
	if rate, _ := r1.KeySampleRate(ctx, id2); rate != 0 {
		t.Fatalf("id2 rate = %d, want 0", rate)
	}
	if err := r1.DeleteKeySampleRate(ctx, id2); err != nil {
		t.Fatal(err)
	}
	if rate, _ := r1.KeySampleRate(ctx, id2); rate != 100 {
		t.Fatalf("deleted id2 rate = %d, want 100", rate)
	}

	// Verify hot-path KeySampleRate executes ZERO PG queries even if PG pool is closed!
	p2.pool.Close()
	if rate, err := r2.KeySampleRate(ctx, id1); err != nil || (rate != 0 && rate != 25) {
		t.Fatalf("hot-path KeySampleRate touched closed PG: rate=%d err=%v", rate, err)
	}
}

type commandCountHook struct {
	mu       sync.Mutex
	counts   map[string]int
	evalBody []string
}

func (*commandCountHook) DialHook(next redis.DialHook) redis.DialHook { return next }
func (*commandCountHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}
func (h *commandCountHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		h.mu.Lock()
		if h.counts == nil {
			h.counts = map[string]int{}
		}
		h.counts[cmd.Name()]++
		if cmd.Name() == "eval" && len(cmd.Args()) > 1 {
			if body, ok := cmd.Args()[1].(string); ok {
				h.evalBody = append(h.evalBody, body)
			}
		}
		h.mu.Unlock()
		return next(ctx, cmd)
	}
}
func (h *commandCountHook) total(names ...string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	sum := 0
	for _, n := range names {
		sum += h.counts[n]
	}
	return sum
}

func TestTrustedKeyAndCaptureCredentialDebounce(t *testing.T) {
	p, r := redisFixture(t)
	ctx := context.Background()
	if err := p.InitCredentials(ctx, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))); err != nil {
		t.Fatal(err)
	}
	client := redis.NewClient(r.Options())
	defer client.Close()
	hook := &commandCountHook{}
	client.AddHook(hook)

	s := &RedisStore{PG: p, redis: client}
	idle := 30 * 24 * time.Hour
	if err := s.RegisterCredential(ctx, "debounced-id", "https://relay.example", "sk-debounced-secret-1234", idle); err != nil {
		t.Fatal(err)
	}
	if err := s.RememberKey(ctx, "debounced-id", idle); err != nil {
		t.Fatal(err)
	}

	// Reset counters after setup.
	hook.mu.Lock()
	hook.counts = map[string]int{}
	hook.evalBody = nil
	hook.mu.Unlock()

	for i := 0; i < 50; i++ {
		ok, err := s.TrustedKey(ctx, "debounced-id", idle)
		if err != nil || !ok {
			t.Fatalf("TrustedKey[%d] = (%v, %v)", i, ok, err)
		}
		if err := s.CaptureCredential(ctx, "debounced-id", "https://relay.example", "sk-debounced-secret-1234", idle); err != nil {
			t.Fatalf("CaptureCredential[%d]: %v", i, err)
		}
	}

	// Only 1 Lua eval for TrustedKey (first miss) and 0 GETEX (already marked by RegisterCredential).
	if evals := hook.total("evalsha", "eval"); evals > 2 {
		t.Fatalf("expected coalesced TrustedKey Redis calls <=2, got %d", evals)
	}
	if getex := hook.total("getex"); getex > 0 {
		t.Fatalf("expected 0 GETEX calls within debounce window, got %d", getex)
	}
	for _, body := range hook.evalBody {
		if strings.Contains(body, "ZREMRANGEBYSCORE") {
			t.Fatal("hot-path TrustedKey Lua script must not run ZREMRANGEBYSCORE")
		}
	}

	// ForgetKey evicts local cache immediately.
	if err := s.ForgetKey(ctx, "debounced-id"); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.TrustedKey(ctx, "debounced-id", idle); err != nil || ok {
		t.Fatalf("forgotten key still trusted: (%v, %v)", ok, err)
	}
}

func TestEventsQueryKeysetTransportFoldedAndStreamEvents(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	s, err := Open(ctx, dsn, filepath.Join(t.TempDir(), "spool"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_, _ = s.pool.Exec(ctx, "TRUNCATE audit_events")

	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	insertRaw := func(id string, at time.Time, kind, transport string, folded bool, text string) {
		t.Helper()
		payload := map[string]any{
			"id":             id,
			"time":           at.Format(time.RFC3339Nano),
			"kind":           kind,
			"request_id":     "req-" + id,
			"request_source": "gateway",
			"protocol":       "openai_responses",
			"model":          "gpt-4o",
			"transport":      transport,
			"text_folded":    folded,
			"text":           text,
			"decision":       map[string]any{"action": "block", "scene_id": "s1", "scene_name": "S1"},
		}
		raw, _ := json.Marshal(payload)
		if _, err := s.pool.Exec(ctx, `INSERT INTO audit_events(id,time,kind,action,request_id,body) VALUES($1,$2,$3,'block',$4,$5::jsonb)`,
			id, at, kind, "req-"+id, raw); err != nil {
			t.Fatal(err)
		}
	}

	insertRaw("e1", base.Add(1*time.Second), "hit", "http", false, "short http text")
	insertRaw("e2", base.Add(2*time.Second), "hit", "ws", true, strings.Repeat("x", 800))
	insertRaw("e3", base.Add(3*time.Second), "failure", "ws", false, "ws failure text")
	insertRaw("e4", base.Add(4*time.Second), "hit", "http", true, strings.Repeat("y", 600))

	// Kind="" returns hits + failures (4 rows), ordered newest first, with text stripped.
	page1, err := s.QueryEvents(ctx, EventQuery{EventFilter: gateway.EventFilter{Since: base, Limit: 2}})
	if err != nil || len(page1) != 2 || page1[0].ID != "e4" || page1[1].ID != "e3" {
		t.Fatalf("page1 = %+v err=%v", page1, err)
	}
	if page1[0].Text != "" || !page1[0].TextAvailable || page1[0].TextChars != 600 {
		t.Fatalf("page1 did not strip text or preserve metadata: %+v", page1[0])
	}

	// Keyset cursor fetches exact next page without offset drift.
	page2, err := s.QueryEvents(ctx, EventQuery{
		EventFilter: gateway.EventFilter{Since: base, Limit: 2},
		BeforeTime:  page1[1].Time,
		BeforeID:    page1[1].ID,
	})
	if err != nil || len(page2) != 2 || page2[0].ID != "e2" || page2[1].ID != "e1" {
		t.Fatalf("page2 = %+v err=%v", page2, err)
	}

	// Transport + folded filters use generated columns.
	folded := true
	wsFolded, err := s.QueryEvents(ctx, EventQuery{
		EventFilter: gateway.EventFilter{Since: base, Limit: 10},
		Transport:   "ws",
		Folded:      &folded,
	})
	if err != nil || len(wsFolded) != 1 || wsFolded[0].ID != "e2" {
		t.Fatalf("ws+folded = %+v err=%v", wsFolded, err)
	}

	// StreamEvents visits all 4 records in reverse chronological order.
	var streamed []string
	if err := s.StreamEvents(ctx, gateway.EventFilter{Since: base}, func(e gateway.Event) error {
		streamed = append(streamed, e.ID)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(streamed, []string{"e4", "e3", "e2", "e1"}) {
		t.Fatalf("streamed = %v", streamed)
	}
}

func TestAnalyticsDetailedObservedModelsAndRealtimeRPM(t *testing.T) {
	p, _ := redisFixture(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Minute)
	prev := now.Add(-10 * time.Minute)
	for _, c := range []gateway.Count{
		{ID: "prev-1", Time: prev, Protocol: "openai_chat", Model: "gpt-4o", Outcome: "clean", ClassifierSample: true, ClassifierMS: 30},
		{ID: "cur-1", Time: now.Add(-2 * time.Minute), Protocol: "openai_chat", Model: "gpt-4o", Outcome: "clean", ClassifierSample: true, ClassifierMS: 40},
		{ID: "cur-2", Time: now.Add(-1 * time.Minute), Protocol: "openai_chat", Model: "claude-3", Outcome: "blocked", ClassifierSample: true, ClassifierMS: 200},
	} {
		if err := p.Increment(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	// Insert a folded event in current window.
	if _, err := p.pool.Exec(ctx, `INSERT INTO audit_events(id,time,kind,action,request_id,body) VALUES('folded-1',$1,'hit','block','req-f','{"protocol":"openai_chat","model":"gpt-4o","text_folded":true}'::jsonb)`, now.Add(-1*time.Minute)); err != nil {
		t.Fatal(err)
	}

	rich, err := p.AnalyticsDetailed(ctx, gateway.AnalyticsFilter{Since: now.Add(-5 * time.Minute), Until: now.Add(time.Minute), Granularity: "1m"})
	if err != nil {
		t.Fatal(err)
	}
	if rich.PreviousTotal != 1 {
		t.Fatalf("PreviousTotal = %d, want 1", rich.PreviousTotal)
	}
	if rich.FoldedTotal != 1 {
		t.Fatalf("FoldedTotal = %d, want 1", rich.FoldedTotal)
	}
	if rich.LatencyPercentiles.P50 <= 0 || rich.LatencyPercentiles.Max < 200 || len(rich.LatencyHistogram) == 0 {
		t.Fatalf("unexpected latency summary: %+v %+v", rich.LatencyPercentiles, rich.LatencyHistogram)
	}
	if !slices.Equal(rich.Models, []string{"claude-3", "gpt-4o"}) {
		t.Fatalf("analytics models = %v", rich.Models)
	}
	models, err := p.ObservedModels(ctx)
	if err != nil || !slices.Equal(models, []string{"claude-3", "gpt-4o"}) {
		t.Fatalf("ObservedModels = %v err=%v", models, err)
	}
	if rich.Realtime.PeakRPM < 1 {
		t.Fatalf("expected realtime peak >= 1, got %+v", rich.Realtime)
	}
}

func TestTrustedCredentialsSampleFilterAndSort(t *testing.T) {
	p, r := redisFixture(t)
	ctx := context.Background()
	if err := p.InitCredentials(ctx, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))); err != nil {
		t.Fatal(err)
	}
	if _, err := p.pool.Exec(ctx, "TRUNCATE gateway_credentials, gateway_key_sampling"); err != nil {
		t.Fatal(err)
	}
	s := &RedisStore{PG: p, redis: r}
	idle := 30 * 24 * time.Hour
	now := time.Now().UTC()

	specs := []struct {
		secret string
		rate   int
		offset time.Duration
	}{
		{secret: "sk-sort-full-111111", rate: 100, offset: 0},
		{secret: "sk-sort-part-222222", rate: 40, offset: -time.Minute},
		{secret: "sk-sort-exmp-333333", rate: 0, offset: -2 * time.Minute},
	}
	ids := make([]string, len(specs))
	for i, sp := range specs {
		id := gateway.CredentialFingerprint("https://relay.example", sp.secret)
		ids[i] = id
		if err := s.RegisterCredential(ctx, id, "https://relay.example", sp.secret, idle); err != nil {
			t.Fatal(err)
		}
		if sp.rate != 100 {
			if err := p.SetKeySampleRate(ctx, id, sp.rate); err != nil {
				t.Fatal(err)
			}
		}
		if err := r.ZAdd(ctx, trustedKeys, redis.Z{Score: float64(now.Add(sp.offset).UnixMilli()), Member: id}).Err(); err != nil {
			t.Fatal(err)
		}
	}

	exempt, err := s.TrustedCredentialsQuery(ctx, idle, TrustedCredentialQuery{SampleFilter: "exempt"})
	if err != nil || exempt.Total != 1 || exempt.Items[0].ID != ids[2] {
		t.Fatalf("exempt filter = %+v err=%v", exempt, err)
	}
	partial, err := s.TrustedCredentialsQuery(ctx, idle, TrustedCredentialQuery{SampleFilter: "partial"})
	if err != nil || partial.Total != 1 || partial.Items[0].ID != ids[1] {
		t.Fatalf("partial filter = %+v err=%v", partial, err)
	}
	full, err := s.TrustedCredentialsQuery(ctx, idle, TrustedCredentialQuery{SampleFilter: "full"})
	if err != nil || full.Total != 1 || full.Items[0].ID != ids[0] {
		t.Fatalf("full filter = %+v err=%v", full, err)
	}
	sorted, err := s.TrustedCredentialsQuery(ctx, idle, TrustedCredentialQuery{Sort: "sample_rate"})
	if err != nil || len(sorted.Items) != 3 || sorted.Items[0].SampleRate != 0 || sorted.Items[1].SampleRate != 40 || sorted.Items[2].SampleRate != 100 {
		t.Fatalf("sample_rate sort = %+v err=%v", sorted, err)
	}
	// Exact O(1) credential_id lookup (hit, miss, combined filter, offset).
	exact, err := s.TrustedCredentialsQuery(ctx, idle, TrustedCredentialQuery{
		TrustedCredentialFilter: gateway.TrustedCredentialFilter{CredentialID: ids[1]},
	})
	if err != nil || exact.Total != 1 || len(exact.Items) != 1 || exact.Items[0].ID != ids[1] || exact.Items[0].SampleRate != 40 {
		t.Fatalf("exact credential_id lookup = %+v err=%v", exact, err)
	}
	exactMiss, err := s.TrustedCredentialsQuery(ctx, idle, TrustedCredentialQuery{
		TrustedCredentialFilter: gateway.TrustedCredentialFilter{CredentialID: "missing-cred-id"},
	})
	if err != nil || exactMiss.Total != 0 || len(exactMiss.Items) != 0 {
		t.Fatalf("missing credential_id lookup = %+v err=%v", exactMiss, err)
	}
	exactMismatch, err := s.TrustedCredentialsQuery(ctx, idle, TrustedCredentialQuery{
		TrustedCredentialFilter: gateway.TrustedCredentialFilter{CredentialID: ids[1]},
		SampleFilter:            "exempt",
	})
	if err != nil || exactMismatch.Total != 0 || len(exactMismatch.Items) != 0 {
		t.Fatalf("mismatched sample_filter with credential_id = %+v err=%v", exactMismatch, err)
	}
	exactOffset, err := s.TrustedCredentialsQuery(ctx, idle, TrustedCredentialQuery{
		TrustedCredentialFilter: gateway.TrustedCredentialFilter{CredentialID: ids[1], Offset: 1},
	})
	if err != nil || exactOffset.Total != 1 || len(exactOffset.Items) != 0 {
		t.Fatalf("offset credential_id lookup = %+v err=%v", exactOffset, err)
	}
}

func TestReviewAPIDisablePatchAndBucketedOverview(t *testing.T) {
	p, _ := redisFixture(t)
	ctx := context.Background()
	_, _ = p.pool.Exec(ctx, "TRUNCATE review_api_keys, review_api_counts_minute, review_api_scene_counts_minute, review_api_latency_minute, review_api_requests_second")

	key, err := p.CreateReviewAPIKey(ctx, "alpha", "initial")
	if err != nil {
		t.Fatal(err)
	}
	nameV2, noteV2, disTrue, noteRe, disFalse := "alpha-v2", "updated note", true, "re-enabled", false
	updated, err := p.UpdateReviewAPIKey(ctx, key.ID, &nameV2, &noteV2, &disTrue)
	if err != nil || updated.Name != "alpha-v2" || updated.Note != "updated note" || !updated.Disabled {
		t.Fatalf("UpdateReviewAPIKey = %+v err=%v", updated, err)
	}
	// Disabled key must fail authentication.
	if _, err := p.AuthenticateReviewAPIKey(ctx, key.Secret); !errors.Is(err, gateway.ErrInvalidReviewAPIKey) {
		t.Fatalf("disabled key authenticated: err=%v", err)
	}
	// Re-enable and authenticate -> debounced last_used_at flushes cleanly.
	if _, err := p.UpdateReviewAPIKey(ctx, key.ID, &nameV2, &noteRe, &disFalse); err != nil {
		t.Fatal(err)
	}
	if _, err := p.AuthenticateReviewAPIKey(ctx, key.Secret); err != nil {
		t.Fatalf("re-enabled key auth failed: %v", err)
	}
	p.flushReviewKeyTouches()
	records, err := p.ListReviewAPIKeyRecords(ctx)
	if err != nil || len(records) != 1 || records[0].Disabled || records[0].LastUsedAt == nil {
		t.Fatalf("records = %+v err=%v", records, err)
	}

	// Verify 30-day ReviewAPIOverview aggregates into daily buckets rather than raw minutes.
	now := time.Now().UTC().Truncate(time.Hour)
	for i := 0; i < 4; i++ {
		ts := now.Add(-time.Duration(i*24)*time.Hour - time.Hour)
		if err := p.RecordReviewAPIStat(ctx, gateway.ReviewAPIStat{Time: ts, APIKeyID: key.ID, Outcome: "allowed", DurationMS: 30}); err != nil {
			t.Fatal(err)
		}
		if err := p.RecordReviewAPIStat(ctx, gateway.ReviewAPIStat{Time: ts.Add(5 * time.Minute), APIKeyID: key.ID, Outcome: "blocked", DurationMS: 91, SceneID: "s1", SceneName: "S1"}); err != nil {
			t.Fatal(err)
		}
	}
	ov, err := p.ReviewAPIOverview(ctx, now.Add(-30*24*time.Hour), now.Add(time.Hour))
	if err != nil || ov.Requests != 8 || len(ov.Trend) > 5 {
		t.Fatalf("30d bucketed overview = %+v err=%v", ov, err)
	}
}

func TestSessionBlockIndexListCountUnfreezeAndPGFallback(t *testing.T) {
	p, r := redisFixture(t)
	ctx := context.Background()
	s := &RedisStore{PG: p, redis: r}
	now := time.Now().UTC()

	// Record rich block with multiple backing keys + one expired entry.
	until := now.Add(5 * time.Minute)
	if err := s.PutSessionBlock(ctx, "exact-k1", until); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSessionBlock(ctx, "scope:sc1", until); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSessionBlockLengths(ctx, "scope:sc1", []int{3, 5}, until); err != nil {
		t.Fatal(err)
	}
	if err := p.PutSessionBlock(ctx, "exact-k1", until); err != nil {
		t.Fatal(err)
	}
	if err := s.PutSessionBlockMeta(ctx, SessionBlockMeta{
		ID:           "blk-1",
		Scope:        "conversation",
		KeyPreview:   "sk-ab******cd",
		SessionID:    "sess-redis-1",
		CredentialID: "cred-redis-1",
		SceneID:      "scene-block",
		SceneName:    "Prompt Injection",
		Reason:       "high risk",
		BlockedAt:    now,
		ExpiresAt:    until,
		Keys:         []string{"exact-k1", "scope:sc1"},
	}); err != nil {
		t.Fatal(err)
	}
	// Inject an expired meta entry to verify lazy pruning.
	expiredRaw, _ := json.Marshal(SessionBlockMeta{
		ID:        "blk-expired",
		ExpiresAt: now.Add(-time.Minute),
		Keys:      []string{"old-k"},
	})
	if err := r.HSet(ctx, sessionMetaHash, "blk-expired", expiredRaw).Err(); err != nil {
		t.Fatal(err)
	}

	items, err := s.ListSessionBlocks(ctx)
	if err != nil || len(items) != 1 || items[0].ID != "blk-1" || items[0].KeyCount != 2 || items[0].TTLRemainingSeconds <= 0 || items[0].SessionID != "sess-redis-1" || items[0].CredentialID != "cred-redis-1" {
		t.Fatalf("ListSessionBlocks = %+v err=%v", items, err)
	}
	if r.HExists(ctx, sessionMetaHash, "blk-expired").Val() {
		t.Fatal("expired meta entry was not lazily pruned")
	}
	cnt, err := s.CountSessionBlocks(ctx)
	if err != nil || cnt != 1 {
		t.Fatalf("CountSessionBlocks = %d err=%v", cnt, err)
	}

	deleted, err := s.UnfreezeSessionBlock(ctx, "blk-1")
	if err != nil || len(deleted) != 2 {
		t.Fatalf("UnfreezeSessionBlock = %v err=%v", deleted, err)
	}
	if active, _ := s.SessionBlockActive(ctx, "exact-k1", now); active {
		t.Fatal("exact-k1 still active in Redis after unfreeze")
	}
	if active, _ := s.SessionBlockActive(ctx, "scope:sc1", now); active {
		t.Fatal("scope:sc1 still active in Redis after unfreeze")
	}
	if active, _ := p.SessionBlockActive(ctx, "exact-k1", now); active {
		t.Fatal("exact-k1 still active in PG after unfreeze")
	}
	if cnt, _ := s.CountSessionBlocks(ctx); cnt != 0 {
		t.Fatalf("CountSessionBlocks after unfreeze = %d", cnt)
	}

	// Verify PG fallback when Redis is not used.
	if err := p.PutSessionBlock(ctx, "pg-only-1", until); err != nil {
		t.Fatal(err)
	}
	pgList, err := p.ListSessionBlocks(ctx)
	if err != nil || len(pgList) != 1 || pgList[0].ID != "pg-only-1" {
		t.Fatalf("PG ListSessionBlocks = %+v err=%v", pgList, err)
	}
	if pgCnt, err := p.CountSessionBlocks(ctx); err != nil || pgCnt != 1 {
		t.Fatalf("PG CountSessionBlocks = %d err=%v", pgCnt, err)
	}
	if pgDel, err := p.UnfreezeSessionBlock(ctx, "pg-only-1"); err != nil || len(pgDel) != 1 {
		t.Fatalf("PG UnfreezeSessionBlock = %v err=%v", pgDel, err)
	}
}

func TestPolicyOptimisticLockAndRollback(t *testing.T) {
	p, _ := redisFixture(t)
	ctx := context.Background()
	_, _ = p.pool.Exec(ctx, "TRUNCATE policy_changes")

	initial := policy.Policy{
		Enabled: true,
		Scenes: []policy.Scene{{
			ID: "v1", Name: "Version 1", Match: policy.Any, Action: policy.Block,
			Conditions: []policy.Condition{{Question: "gore", Threshold: 1.5}},
		}},
	}
	_, updatedAt1, err := p.UpdatePolicyIfUnmodified(ctx, gateway.PolicyUpdate{Replace: &initial}, "alice", nil)
	if err != nil || updatedAt1.IsZero() {
		t.Fatalf("initial update: %v %v", updatedAt1, err)
	}

	// Matching expectedUpdatedAt succeeds.
	v2 := initial
	v2.Scenes = []policy.Scene{{
		ID: "v2", Name: "Version 2", Match: policy.Any, Action: policy.Block,
		Conditions: []policy.Condition{{Question: "gore", Threshold: 2.0}},
	}}
	_, updatedAt2, err := p.UpdatePolicyIfUnmodified(ctx, gateway.PolicyUpdate{Replace: &v2}, "bob", &updatedAt1)
	if err != nil || updatedAt2.IsZero() {
		t.Fatalf("optimistic lock update failed: %v", err)
	}

	// Stale expectedUpdatedAt must fail with ErrConflict and return latest policy.
	latest, latestTS, err := p.UpdatePolicyIfUnmodified(ctx, gateway.PolicyUpdate{Replace: &initial}, "charlie", &updatedAt1)
	if !errors.Is(err, ErrConflict) || latest.Scenes[0].ID != "v2" || !latestTS.Equal(updatedAt2) {
		t.Fatalf("expected ErrConflict with v2, got err=%v latest=%+v ts=%v", err, latest, latestTS)
	}

	changes, err := p.ListPolicyChanges(ctx)
	if err != nil || len(changes) < 2 || changes[0].ID == 0 {
		t.Fatalf("ListPolicyChanges = %+v err=%v", changes, err)
	}

	// Rollback change[0] (v1 -> v2) restores v1.
	restored, err := p.RollbackPolicyChange(ctx, changes[0].ID, "ops")
	if err != nil || len(restored.Scenes) != 1 || restored.Scenes[0].ID != "v1" {
		t.Fatalf("RollbackPolicyChange = %+v err=%v", restored, err)
	}
}

func TestAdminAuditLogsAlertsHealthAndCachePurge(t *testing.T) {
	p, r := redisFixture(t)
	ctx := context.Background()
	_, _ = p.pool.Exec(ctx, "TRUNCATE gateway_admin_audit_logs, gateway_alert_events, gateway_alert_config")

	// PingPG & RedisHealth
	if lat, err := p.PingPG(ctx); err != nil || lat < 0 {
		t.Fatalf("PingPG = (%v, %v)", lat, err)
	}
	rs := &RedisStore{PG: p, redis: r}
	if lat, used, _, err := rs.RedisHealth(ctx); err != nil || lat < 0 || used <= 0 {
		t.Fatalf("RedisHealth = (%v, %d, %v)", lat, used, err)
	}

	// Admin audit logs
	for i := 0; i < 3; i++ {
		if err := p.WriteAdminAuditLog(ctx, AdminAuditLog{
			Actor:      "admin",
			Action:     fmt.Sprintf("action.%d", i%2),
			TargetType: "policy",
			TargetID:   fmt.Sprintf("id-%d", i),
			Summary:    fmt.Sprintf("summary-%d", i),
			BeforeJSON: json.RawMessage(`{"a":1}`),
			AfterJSON:  json.RawMessage(`{"a":2}`),
			ClientIP:   "127.0.0.1",
		}); err != nil {
			t.Fatal(err)
		}
	}
	page, err := p.ListAdminAuditLogs(ctx, AdminAuditLogFilter{Action: "action.0", Limit: 1, Offset: 0})
	if err != nil || page.Total != 2 || len(page.Items) != 1 || !page.HasMore {
		t.Fatalf("ListAdminAuditLogs = %+v err=%v", page, err)
	}

	// Alert config secret preservation & alert events
	saved, err := p.UpdateAlertConfig(ctx, AlertConfig{
		Enabled:             true,
		WebhookURL:          "https://hooks.example/alert",
		Secret:              "super-secret",
		OnClassifierError:   true,
		BlockSpikeThreshold: 15,
		CooldownSeconds:     120,
	})
	if err != nil || !saved.HasSecret || saved.Secret != "super-secret" {
		t.Fatalf("UpdateAlertConfig = %+v err=%v", saved, err)
	}
	// Updating without Secret while HasSecret=true preserves stored secret.
	saved2, err := p.UpdateAlertConfig(ctx, AlertConfig{
		Enabled:             true,
		WebhookURL:          "https://hooks.example/alert-v2",
		HasSecret:           true,
		BlockSpikeThreshold: 25,
		CooldownSeconds:     60,
	})
	if err != nil || saved2.Secret != "super-secret" || !saved2.HasSecret {
		t.Fatalf("secret not preserved: %+v err=%v", saved2, err)
	}
	if err := p.WriteAlertEvent(ctx, AlertEvent{Kind: "classifier_error", Severity: "critical", Title: "Jev down", Message: "timeout", Delivered: true}); err != nil {
		t.Fatal(err)
	}
	alertEvents, err := p.ListAlertEvents(ctx, 10)
	if err != nil || len(alertEvents) != 1 || !alertEvents[0].Delivered {
		t.Fatalf("ListAlertEvents = %+v err=%v", alertEvents, err)
	}

	// ReviewCache PurgeReviewCache (when TEST_REVIEW_CACHE_URL is available)
	if cacheURL := os.Getenv("TEST_REVIEW_CACHE_URL"); cacheURL != "" {
		c, err := OpenReviewCache(ctx, p, cacheURL, os.Getenv("TEST_REDIS_URL"))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if err := c.Save(ctx, map[string]bool{
			"sael:review:v2:purge-a": true,
			"sael:review:v2:purge-b": false,
		}); err != nil {
			t.Fatal(err)
		}
		purged, err := c.PurgeReviewCache(ctx)
		if err != nil || purged < 2 {
			t.Fatalf("PurgeReviewCache = (%d, %v)", purged, err)
		}
		got, err := c.Lookup(ctx, []string{"sael:review:v2:purge-a", "sael:review:v2:purge-b"})
		if err != nil || len(got) != 0 {
			t.Fatalf("purged keys still returned: %v %v", got, err)
		}
		if _, _, used, _, err := c.Health(ctx); err != nil || used <= 0 {
			t.Fatalf("ReviewCache.Health failed: used=%d err=%v", used, err)
		}
	}
}
