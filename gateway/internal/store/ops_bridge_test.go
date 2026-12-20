package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cipherTing/sael/gateway/internal/gateway"
)

func TestOpsBridgeErrorIdentityAndInterfaceBindings(t *testing.T) {
	if !errors.Is(ErrConflict, gateway.ErrConflict) {
		t.Fatalf("store.ErrConflict does not match gateway.ErrConflict: %v vs %v", ErrConflict, gateway.ErrConflict)
	}

	var pg any = (*PG)(nil)
	var rs any = (*RedisStore)(nil)
	var rc any = (*ReviewCache)(nil)

	check := func(name string, ok bool) {
		t.Helper()
		if !ok {
			t.Errorf("interface binding failed: %s", name)
		}
	}

	_, ok := pg.(gateway.PGHealthStore)
	check("PG -> PGHealthStore", ok)
	_, ok = pg.(gateway.SpoolStatusProvider)
	check("PG -> SpoolStatusProvider", ok)
	_, ok = pg.(gateway.SessionBlockAdminStore)
	check("PG -> SessionBlockAdminStore", ok)
	_, ok = pg.(gateway.SessionBlockMetaStore)
	check("PG -> SessionBlockMetaStore", ok)
	_, ok = pg.(gateway.AuditLogStore)
	check("PG -> AuditLogStore", ok)
	_, ok = pg.(gateway.AlertStore)
	check("PG -> AlertStore", ok)
	_, ok = pg.(gateway.EventQueryStore)
	check("PG -> EventQueryStore", ok)
	_, ok = pg.(gateway.EventStreamer)
	check("PG -> EventStreamer", ok)
	_, ok = pg.(gateway.EventQueryStreamer)
	check("PG -> EventQueryStreamer", ok)
	_, ok = pg.(gateway.ObservedModelsStore)
	check("PG -> ObservedModelsStore", ok)
	_, ok = pg.(gateway.RealtimeRPMStore)
	check("PG -> RealtimeRPMStore", ok)
	_, ok = pg.(gateway.PolicyOptimisticStore)
	check("PG -> PolicyOptimisticStore", ok)
	_, ok = pg.(gateway.PolicyRollbackStore)
	check("PG -> PolicyRollbackStore", ok)
	_, ok = pg.(gateway.ReviewAPIKeyUpdater)
	check("PG -> ReviewAPIKeyUpdater", ok)

	_, ok = rs.(gateway.RuntimeHealthStore)
	check("RedisStore -> RuntimeHealthStore", ok)
	_, ok = rs.(gateway.TrustedKeyQueryStore)
	check("RedisStore -> TrustedKeyQueryStore", ok)
	_, ok = rs.(gateway.TrustedKeyBatchStore)
	check("RedisStore -> TrustedKeyBatchStore", ok)
	_, ok = rs.(gateway.AdminSessionMetaStore)
	check("RedisStore -> AdminSessionMetaStore", ok)
	_, ok = rs.(gateway.SessionBlockBatchUnfreezer)
	check("RedisStore -> SessionBlockBatchUnfreezer", ok)

	_, ok = rc.(gateway.ReviewCachePurger)
	check("ReviewCache -> ReviewCachePurger", ok)
	_, ok = rc.(gateway.ReviewCacheAdmin)
	check("ReviewCache -> ReviewCacheAdmin", ok)
}

func TestBatchAggregateRecordsFoldedMeasurementAndDropsDeadJevMS(t *testing.T) {
	agg := newAggregate()
	now := time.Date(2026, 12, 20, 12, 0, 15, 0, time.UTC)
	agg.add(gateway.Count{
		ID:               "folded-1",
		Time:             now,
		Protocol:         "openai_chat",
		Model:            "gpt-4o",
		Outcome:          "clean",
		Folded:           true,
		ClassifierSample: true,
		ClassifierMS:     120,
		JevMS:            99,
	})
	agg.add(gateway.Count{
		ID:               "normal-1",
		Time:             now,
		Protocol:         "openai_chat",
		Model:            "gpt-4o",
		Outcome:          "clean",
		Folded:           false,
		ClassifierSample: true,
		ClassifierMS:     45,
	})

	var foldedCount, reviewMSCount, jevMSCount int64
	for _, r := range agg.rows() {
		if r.Kind != "measure" {
			continue
		}
		switch r.Metric {
		case "folded":
			foldedCount += r.Count
		case "review_ms":
			reviewMSCount += r.Count
		case "jev_ms":
			jevMSCount += r.Count
		}
	}
	if foldedCount != 1 {
		t.Fatalf("folded measurement count = %d, want 1", foldedCount)
	}
	if reviewMSCount != 2 {
		t.Fatalf("review_ms measurement count = %d, want 2", reviewMSCount)
	}
	if jevMSCount != 0 {
		t.Fatalf("dead jev_ms metric must not be emitted, got %d", jevMSCount)
	}
}

func TestRedisAdminSessionMetaLifecycle(t *testing.T) {
	p, r := redisFixture(t)
	ctx := context.Background()
	s := &RedisStore{PG: p, redis: r}

	now := time.Now().UTC().Truncate(time.Second)
	ttl := time.Hour
	if err := s.PutAdminSession(ctx, "sess-1", ttl); err != nil {
		t.Fatal(err)
	}
	if err := s.PutAdminSessionMeta(ctx, gateway.AdminSessionMeta{
		ID:        "sess-1",
		ClientIP:  "203.0.113.10",
		UserAgent: "SaelConsole/2.0",
		CreatedAt: now,
		ExpiresAt: now.Add(ttl),
	}, ttl); err != nil {
		t.Fatal(err)
	}
	if err := s.PutAdminSession(ctx, "sess-2", ttl); err != nil {
		t.Fatal(err)
	}

	items, err := s.ListAdminSessions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 sessions, got %+v", items)
	}
	byID := map[string]gateway.AdminSessionMeta{}
	for _, item := range items {
		byID[item.ID] = item
	}
	if byID["sess-1"].ClientIP != "203.0.113.10" || byID["sess-1"].UserAgent != "SaelConsole/2.0" {
		t.Fatalf("sess-1 metadata mismatch: %+v", byID["sess-1"])
	}
	if byID["sess-2"].ExpiresAt.IsZero() {
		t.Fatalf("legacy sess-2 missing fallback expiry: %+v", byID["sess-2"])
	}

	if err := s.DeleteAdminSession(ctx, "sess-1"); err != nil {
		t.Fatal(err)
	}
	after, err := s.ListAdminSessions(ctx)
	if err != nil || len(after) != 1 || after[0].ID != "sess-2" {
		t.Fatalf("after delete = %+v err=%v", after, err)
	}
}
