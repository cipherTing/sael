package store

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
	"golang.org/x/sync/singleflight"

	"github.com/cipherTing/sael/gateway/internal/gateway"
	"github.com/cipherTing/sael/gateway/internal/policy"
)

const ingestStream = "sael:ingest"
const ingestProducers = "sael:ingest:producers"
const configChannel = "sael:config:changed"
const sessionPrefix = "sael:session:"
const sessionMetaHash = "sael:session:meta"
const forgetKeyPrefix = "forget:"

const telemetryShutdownTimeout = 5 * time.Second
const syncFallbackInterval = 30 * time.Second

type ingestBatch struct {
	RPM         []rpmPoint              `json:"rpm,omitempty"`
	Producer    string                  `json:"producer"`
	Sequence    int64                   `json:"sequence"`
	Rows        []aggregateRow          `json:"rows,omitempty"`
	Events      []gateway.Event         `json:"events,omitempty"`
	ReviewStats []gateway.ReviewAPIStat `json:"review_api_stats,omitempty"`
}

type configSnapshot struct {
	policy          policy.Policy
	policyUpdatedAt time.Time
	jev             gateway.JevConfig
	upstream        gateway.UpstreamConfig
}

type ingestItem struct {
	rpm    *rpmPoint
	count  *gateway.Count
	event  *gateway.Event
	review *gateway.ReviewAPIStat
}

// RedisStore serves configuration from memory and durably batches telemetry in Redis.
// PostgreSQL remains authoritative for configuration and historical aggregates.
type RedisStore struct {
	credentialWrites singleflight.Group
	*PG
	redis            *redis.Client
	snapshot         atomic.Pointer[configSnapshot]
	sampleRates      atomic.Pointer[map[string]int]
	sampleRatesMu    sync.Mutex
	refreshMu        sync.Mutex
	trustedTouch     touchCache
	credTouch        touchCache
	cursorMu         sync.Mutex
	lastCursor       string
	queue            chan ingestItem
	stopCh           chan struct{}
	accepting        sync.RWMutex
	enqueues         sync.WaitGroup
	closed           bool
	producerDone     chan struct{}
	producerCtx      context.Context
	producerCancel   context.CancelFunc
	cancel           context.CancelFunc
	workers          sync.WaitGroup
	spoolMu          sync.Mutex
	spooling         bool
	maxSpoolBytes    int64
	replayMu         sync.Mutex
	producer         string
	producerSequence int64
	producerLock     *os.File
	producerDrained  bool
	retired          map[string]bool
}

// OpenRedis verifies both stores before the listeners accept requests.
func OpenRedis(ctx context.Context, p *PG, endpoint string) (*RedisStore, error) {
	opt, err := redis.ParseURL(endpoint)
	if err != nil {
		return nil, errors.New("invalid REDIS_URL")
	}
	opt.MaxRetries = -1
	opt.DialTimeout = time.Second
	opt.ReadTimeout = time.Second
	opt.WriteTimeout = time.Second
	opt.ContextTimeoutEnabled = true
	r := redis.NewClient(opt)
	s := &RedisStore{
		PG:            p,
		redis:         r,
		queue:         make(chan ingestItem, 8192),
		stopCh:        make(chan struct{}),
		producerDone:  make(chan struct{}),
		maxSpoolBytes: MaxSpoolBytes,
	}
	fail := func(err error) (*RedisStore, error) {
		if s.producerLock != nil {
			_ = s.producerLock.Close()
		}
		_ = r.Close()
		return nil, err
	}
	if err := r.Ping(ctx).Err(); err != nil {
		return fail(err)
	}
	if err := s.refresh(ctx); err != nil {
		return fail(err)
	}
	if err := s.refreshSampleRates(ctx); err != nil {
		return fail(err)
	}
	if err := s.migrateSessionBlocks(ctx); err != nil {
		return fail(err)
	}
	if err := s.migrateAdminSessions(ctx); err != nil {
		return fail(err)
	}
	for _, path := range []string{p.spoolPath + ".redis", p.spoolPath + ".redis.replay"} {
		if _, err := os.Stat(path); err == nil { // #nosec G703 -- Fixed spool filenames from the operator-configured data directory.
			s.spooling = true
		} else if !errors.Is(err, os.ErrNotExist) {
			return fail(err)
		}
	}
	if err := s.initProducer(ctx); err != nil {
		return fail(err)
	}
	work, cancel := context.WithCancel(context.Background())
	producerCtx, producerCancel := context.WithCancel(context.Background())
	s.producerCtx = producerCtx
	s.producerCancel = producerCancel
	s.cancel = cancel
	// #nosec G118 -- Close drains telemetry after HTTP shutdown; the startup context must not cancel accepted records.
	go s.produce()
	s.workers.Add(2)
	go func() { defer s.workers.Done(); s.synchronize(work) }()
	go func() { defer s.workers.Done(); s.consumeLoop(work) }()
	return s, nil
}

// Close drains accepted records before stopping background workers. It does not close PG.
func (s *RedisStore) Close() {
	s.accepting.Lock()
	if s.closed {
		s.accepting.Unlock()
		return
	}
	s.closed = true
	if s.stopCh == nil {
		s.stopCh = make(chan struct{})
	}
	close(s.stopCh)
	s.accepting.Unlock()
	s.enqueues.Wait()
	if s.queue != nil {
		close(s.queue)
	}
	producerStopped := false
	timer := time.NewTimer(telemetryShutdownTimeout)
	select {
	case <-s.producerDone:
		producerStopped = true
	case <-timer.C:
		if s.producerCancel != nil {
			s.producerCancel()
		}
		select {
		case <-s.producerDone:
			producerStopped = true
		case <-time.After(time.Second):
			slog.Error("telemetry producer did not stop before shutdown deadline")
		}
	}
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	if !producerStopped && s.producerCancel != nil {
		s.producerCancel()
	}
	if s.cancel != nil {
		s.cancel()
	}
	s.workers.Wait()
	if producerStopped && s.PG != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		if err := s.cleanupProducerMarkers(ctx, s.producerDrained); err != nil {
			slog.Warn("statistics producer cleanup failed", "error", err)
		}
		cancel()
	}
	if s.producerLock != nil {
		_ = s.producerLock.Close()
	}
	_ = s.redis.Close()
}

func (s *RedisStore) redisSpoolLimit() int64 {
	if s != nil && s.maxSpoolBytes > 0 {
		return s.maxSpoolBytes
	}
	if s != nil && s.PG != nil {
		return s.PG.spoolLimit()
	}
	return MaxSpoolBytes
}

// SpoolStatus reports combined PG and Redis local spool status, pending bytes, and lines.
func (s *RedisStore) SpoolStatus() (spooling bool, pendingBytes int64, pendingLines int64) {
	if s == nil {
		return false, 0, 0
	}
	var pgSpooling bool
	var pgBytes, pgLines int64
	if s.PG != nil {
		pgSpooling, pgBytes, pgLines = s.PG.SpoolStatus()
	}
	s.spoolMu.Lock()
	redisFlag := s.spooling
	var base string
	if s.PG != nil {
		base = s.PG.spoolPath
	}
	s.spoolMu.Unlock()

	var redisSpooling bool
	var redisBytes, redisLines int64
	if base != "" {
		redisSpooling, redisBytes, redisLines = inspectSpoolFiles(base+".redis", base+".redis.replay")
	}
	return pgSpooling || redisSpooling || redisFlag, pgBytes + redisBytes, pgLines + redisLines
}

// RedisHealth checks primary Redis reachability and reports latency and memory usage.
func (s *RedisStore) RedisHealth(ctx context.Context) (latency time.Duration, usedBytes int64, maxBytes int64, err error) {
	if s == nil || s.redis == nil {
		return 0, 0, 0, errors.New("redis client not initialized")
	}
	start := time.Now()
	if err = s.redis.Ping(ctx).Err(); err != nil {
		return time.Since(start), 0, 0, err
	}
	latency = time.Since(start)
	info, err := s.redis.Info(ctx, "memory").Result()
	if err != nil {
		return latency, 0, 0, err
	}
	usedBytes, maxBytes = parseRedisMemoryInfo(info)
	return latency, usedBytes, maxBytes, nil
}

func parseRedisMemoryInfo(info string) (usedBytes, maxBytes int64) {
	for _, line := range strings.Split(info, "\r\n") {
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		v, _ := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
		switch parts[0] {
		case "used_memory":
			usedBytes = v
		case "maxmemory":
			maxBytes = v
		}
	}
	return usedBytes, maxBytes
}

func (s *RedisStore) enqueue(ctx context.Context, item ingestItem) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.accepting.RLock()
	if s.closed {
		s.accepting.RUnlock()
		return errors.New("telemetry store closed")
	}
	if s.stopCh == nil {
		s.accepting.RUnlock()
		s.accepting.Lock()
		if s.closed {
			s.accepting.Unlock()
			return errors.New("telemetry store closed")
		}
		if s.stopCh == nil {
			s.stopCh = make(chan struct{})
		}
		queue, stop := s.queue, s.stopCh
		s.enqueues.Add(1)
		s.accepting.Unlock()
		defer s.enqueues.Done()
		select {
		case queue <- item:
			return nil
		case <-stop:
			return errors.New("telemetry store closed")
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	queue, stop := s.queue, s.stopCh
	s.enqueues.Add(1)
	s.accepting.RUnlock()
	defer s.enqueues.Done()
	// A full queue applies backpressure until shutdown signals stop. Do not hold
	// the lifecycle lock while waiting, or Close could never cancel this send.
	select {
	case queue <- item:
		return nil
	case <-stop:
		return errors.New("telemetry store closed")
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Increment queues one request for aggregation without waiting for network or disk I/O.
func (s *RedisStore) Increment(ctx context.Context, c gateway.Count) error {
	return s.enqueue(ctx, ingestItem{count: &c})
}

// WriteEvent redacts a problem request once before placing it in the bounded queue.
func (s *RedisStore) WriteEvent(ctx context.Context, e gateway.Event) error {
	e.Redact()
	return s.enqueue(ctx, ingestItem{event: &e})
}

// RecordReviewAPIStat queues an independent review API measurement.
func (s *RedisStore) RecordReviewAPIStat(ctx context.Context, stat gateway.ReviewAPIStat) error {
	return s.enqueue(ctx, ingestItem{review: &stat})
}

func (s *RedisStore) produce() {
	defer close(s.producerDone)
	producerCtx := s.producerCtx
	if producerCtx == nil {
		producerCtx = context.Background()
	}
	producer := s.producer
	if producer == "" {
		producer = rand.Text()
		s.producer = producer
	}
	sequence := s.producerSequence
	for {
		var first ingestItem
		select {
		case item, ok := <-s.queue:
			if !ok {
				s.producerDrained = true
				return
			}
			first = item
		case <-producerCtx.Done():
			return
		}
		items := []ingestItem{first}
		timer := time.NewTimer(2 * time.Millisecond)
	collect:
		for len(items) < 128 {
			select {
			case item, ok := <-s.queue:
				if !ok {
					break collect
				}
				items = append(items, item)
			case <-timer.C:
				break collect
			case <-producerCtx.Done():
				timer.Stop()
				return
			}
		}
		timer.Stop()
		a := newAggregate()
		var events []gateway.Event
		var reviewStats []gateway.ReviewAPIStat
		for _, item := range items {
			if item.count != nil {
				a.add(*item.count)
			}
			if item.event != nil {
				events = append(events, *item.event)
			}
			if item.review != nil {
				reviewStats = append(reviewStats, *item.review)
			}
		}
		sequence++
		batch := ingestBatch{Producer: producer, Sequence: sequence, Rows: a.rows(), Events: events, ReviewStats: reviewStats, RPM: collectRPM(items)}
		for {
			ctx, cancel := context.WithTimeout(producerCtx, 250*time.Millisecond)
			err := s.persist(ctx, batch)
			cancel()
			if err == nil {
				break
			}
			if errors.Is(err, ErrSpoolFull) {
				slog.Error("local spool full; dropping telemetry batch to protect disk", "error", err)
				break
			}
			slog.Error("telemetry persistence failed; retaining batch and applying backpressure", "error", err)
			timer := time.NewTimer(100 * time.Millisecond)
			select {
			case <-producerCtx.Done():
				if !errors.Is(producerCtx.Err(), context.Canceled) {
					slog.Warn("telemetry producer stopped before persisting batch", "error", producerCtx.Err())
				}
				if !timer.Stop() {
					<-timer.C
				}
				return
			case <-timer.C:
			}
		}
	}
}

// One sequence per producer makes a lost publish reply safe to retry, without a key per request.
// Producers publish in sequence, including local-spool replay.
var publishBatch = redis.NewScript(`
local last=tonumber(redis.call('HGET',KEYS[2],ARGV[1]) or '0')
if last >= tonumber(ARGV[2]) then return 0 end
redis.call('XADD',KEYS[1],'*','data',ARGV[3])
for _,p in ipairs(cjson.decode(ARGV[4])) do
 local key=ARGV[5]..string.format('%.0f',p.second)
 redis.call('HINCRBY',key,cjson.encode({p.endpoint,p.model}),p.count)
 redis.call('EXPIREAT',key,p.second+120)
end
redis.call('HSET',KEYS[2],ARGV[1],ARGV[2])
return 1`)

func (s *RedisStore) publish(ctx context.Context, b ingestBatch) error {
	raw, err := json.Marshal(b)
	if err != nil {
		return err
	}
	points := []byte("[]")
	if len(b.RPM) > 0 {
		points, err = json.Marshal(b.RPM)
		if err != nil {
			return err
		}
	}
	return publishBatch.Run(ctx, s.redis, []string{ingestStream, ingestProducers}, b.Producer, b.Sequence, raw, points, rpmPrefix).Err()
}

// Policy returns an independent copy of the last saved policy snapshot.
func (s *RedisStore) Policy(context.Context) (policy.Policy, error) {
	snap := s.snapshot.Load()
	p := clonePolicy(snap.policy)
	if !snap.policyUpdatedAt.IsZero() {
		p.UpdatedAt = snap.policyUpdatedAt.UTC()
	}
	return p, nil
}

// PolicyUpdatedAt returns the cached timestamp of the latest saved policy.
func (s *RedisStore) PolicyUpdatedAt(ctx context.Context) (time.Time, error) {
	if snap := s.snapshot.Load(); snap != nil && !snap.policyUpdatedAt.IsZero() {
		return snap.policyUpdatedAt, nil
	}
	return s.PG.PolicyUpdatedAt(ctx)
}

// Jev returns the cached classifier connection.
func (s *RedisStore) Jev(context.Context) (gateway.JevConfig, error) {
	return s.snapshot.Load().jev, nil
}

// Upstream returns the cached forwarding destination.
func (s *RedisStore) Upstream(context.Context) (gateway.UpstreamConfig, error) {
	return s.snapshot.Load().upstream, nil
}

func (s *RedisStore) refresh(ctx context.Context) error {
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	p, updatedAt, err := s.PG.policyWithUpdatedAt(ctx)
	if err != nil {
		return err
	}
	j, err := s.PG.Jev(ctx)
	if err != nil {
		return err
	}
	u, err := s.PG.Upstream(ctx)
	if err != nil {
		return err
	}
	s.snapshot.Store(&configSnapshot{
		policy:          p,
		policyUpdatedAt: updatedAt,
		jev:             j,
		upstream:        u,
	})
	return nil
}

func (s *RedisStore) changed(ctx context.Context) {
	if err := s.refresh(ctx); err != nil {
		slog.Error("refresh saved configuration", "error", err)
	}
	if s.redis == nil {
		return
	}
	if err := s.redis.Publish(ctx, configChannel, "changed").Err(); err != nil {
		slog.Warn("configuration notification failed; periodic refresh will retry", "error", err)
	}
}

// UpdatePolicy persists a policy and refreshes the local and remote snapshots.
func (s *RedisStore) UpdatePolicy(ctx context.Context, update gateway.PolicyUpdate, actor string) (policy.Policy, error) {
	p, err := s.PG.UpdatePolicy(ctx, update, actor)
	if err == nil {
		s.changed(ctx)
	}
	return p, err
}

// UpdatePolicyWithLock persists a policy with optimistic locking and notifies peers.
func (s *RedisStore) UpdatePolicyWithLock(ctx context.Context, update gateway.PolicyUpdate, actor string, expectedUpdatedAt *time.Time) (policy.Policy, time.Time, error) {
	return s.UpdatePolicyIfUnmodified(ctx, update, actor, expectedUpdatedAt)
}

// UpdatePolicyIfUnmodified persists a policy with optimistic locking and notifies peers.
func (s *RedisStore) UpdatePolicyIfUnmodified(ctx context.Context, update gateway.PolicyUpdate, actor string, expectedUpdatedAt *time.Time) (policy.Policy, time.Time, error) {
	p, updatedAt, err := s.PG.UpdatePolicyIfUnmodified(ctx, update, actor, expectedUpdatedAt)
	if err == nil {
		s.changed(ctx)
	}
	return p, updatedAt, err
}

// RollbackPolicyChange restores a historical policy snapshot and notifies peers.
func (s *RedisStore) RollbackPolicyChange(ctx context.Context, id int64, actor string) (policy.Policy, error) {
	p, err := s.PG.RollbackPolicyChange(ctx, id, actor)
	if err == nil {
		s.changed(ctx)
	}
	return p, err
}

// UpdateJev persists the classifier connection and notifies other instances.
func (s *RedisStore) UpdateJev(ctx context.Context, c gateway.JevConfig) (gateway.JevConfig, error) {
	c, err := s.PG.UpdateJev(ctx, c)
	if err == nil {
		s.changed(ctx)
	}
	return c, err
}

// UpdateUpstream persists the destination and notifies other instances.
func (s *RedisStore) UpdateUpstream(ctx context.Context, c gateway.UpstreamConfig) (gateway.UpstreamConfig, error) {
	c, err := s.PG.UpdateUpstream(ctx, c)
	if err == nil {
		s.changed(ctx)
	}
	return c, err
}

func (s *RedisStore) synchronize(ctx context.Context) {
	sub := s.redis.Subscribe(ctx, configChannel)
	defer func() { _ = sub.Close() }()
	ticker := time.NewTicker(syncFallbackInterval)
	defer ticker.Stop()
	// Pub/Sub delivers immediate updates; a 30s fallback reconciles missed/reconnect messages
	// and periodically trims expired trusted keys and local touch caches.
	var tickCount int
	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-sub.Channel():
			if !ok {
				return
			}
			payload := ""
			if msg != nil {
				payload = msg.Payload
			}
			if strings.HasPrefix(payload, forgetKeyPrefix) {
				key := strings.TrimPrefix(payload, forgetKeyPrefix)
				s.trustedTouch.delete(key)
				s.credTouch.delete(key)
				continue
			}
			if payload == samplingChangedMsg {
				work, cancel := context.WithTimeout(ctx, time.Second)
				if err := s.refreshSampleRates(work); err != nil && ctx.Err() == nil {
					slog.Warn("sampling refresh failed", "error", err)
				}
				cancel()
				continue
			}
			if payload == reviewCacheChangedMsg {
				continue
			}
			work, cancel := context.WithTimeout(ctx, time.Second)
			if err := s.refresh(work); err != nil && ctx.Err() == nil {
				slog.Warn("configuration refresh failed", "error", err)
			}
			cancel()
		case <-ticker.C:
			tickCount++
			work, cancel := context.WithTimeout(ctx, 2*time.Second)
			if err := s.refresh(work); err != nil && ctx.Err() == nil {
				slog.Warn("configuration refresh failed", "error", err)
			}
			if err := s.refreshSampleRates(work); err != nil && ctx.Err() == nil {
				slog.Warn("sampling refresh failed", "error", err)
			}
			now := time.Now()
			s.trustedTouch.sweep(now)
			s.credTouch.sweep(now)
			if tickCount%10 == 0 {
				if snap := s.snapshot.Load(); snap != nil {
					if err := s.PruneTrustedKeys(work, snap.policy.TrustedKeyIdle()); err != nil && ctx.Err() == nil {
						slog.Warn("periodic trusted key trim failed", "error", err)
					}
				}
			}
			cancel()
		}
	}
}

// PutSessionBlock freezes a hashed session without extending an existing expiry,
// and tracks the entry in the Redis session-block metadata hash.
func (s *RedisStore) PutSessionBlock(ctx context.Context, key string, until time.Time) error {
	now := time.Now().UTC()
	if !until.After(now) {
		return nil
	}
	if strings.HasPrefix(key, "scope:") {
		if err := extendSessionScope.Run(ctx, s.redis, []string{sessionPrefix + key}, until.UnixMilli()).Err(); err != nil {
			return err
		}
		s.indexSessionBlockKey(ctx, key, now, until.UTC(), true)
		return nil
	}
	// SET NX preserves the original expiry when concurrent requests block the same session.
	err := s.redis.Do(ctx, "SET", sessionPrefix+key, "1", "NX", "PXAT", until.UnixMilli()).Err()
	if errors.Is(err, redis.Nil) {
		return nil
	}
	if err != nil {
		return err
	}
	s.indexSessionBlockKey(ctx, key, now, until.UTC(), false)
	return nil
}

func (s *RedisStore) indexSessionBlockKey(ctx context.Context, key string, blockedAt, expiresAt time.Time, extend bool) {
	if s.redis == nil || key == "" {
		return
	}
	meta := SessionBlockMeta{
		ID:         key,
		Scope:      sessionScopeLabel(key),
		KeyPreview: previewSessionKey(key),
		BlockedAt:  blockedAt,
		ExpiresAt:  expiresAt,
		KeyCount:   1,
		Keys:       []string{key},
	}
	if extend {
		if existingRaw, err := s.redis.HGet(ctx, sessionMetaHash, key).Result(); err == nil {
			var existing SessionBlockMeta
			if json.Unmarshal([]byte(existingRaw), &existing) == nil {
				if existing.ExpiresAt.After(expiresAt) {
					return
				}
				existing.ExpiresAt = expiresAt
				if len(existing.Keys) == 0 {
					existing.Keys = []string{key}
				}
				existing.KeyCount = len(existing.Keys)
				meta = existing
			}
		}
		raw, err := json.Marshal(meta)
		if err == nil {
			_ = s.redis.HSet(ctx, sessionMetaHash, key, raw).Err()
		}
		return
	}
	raw, err := json.Marshal(meta)
	if err == nil {
		_ = s.redis.HSetNX(ctx, sessionMetaHash, key, raw).Err()
	}
}

// PutSessionBlockMeta stores rich session-block metadata in sael:session:meta and
// consolidates any auto-indexed individual key entries covered by meta.Keys.
func (s *RedisStore) PutSessionBlockMeta(ctx context.Context, meta SessionBlockMeta) error {
	now := time.Now().UTC()
	if meta.ID == "" {
		return errors.New("session block metadata requires an ID")
	}
	if !meta.ExpiresAt.After(now) {
		return nil
	}
	if meta.BlockedAt.IsZero() {
		meta.BlockedAt = now
	}
	meta.BlockedAt = meta.BlockedAt.UTC()
	meta.ExpiresAt = meta.ExpiresAt.UTC()
	if len(meta.Keys) == 0 {
		meta.Keys = []string{meta.ID}
	}
	meta.KeyCount = len(meta.Keys)
	if meta.KeyPreview == "" {
		meta.KeyPreview = previewSessionKey(meta.ID)
	}
	if meta.Scope == "" {
		meta.Scope = sessionScopeLabel(meta.ID)
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	_, err = s.redis.TxPipelined(ctx, func(p redis.Pipeliner) error {
		p.HSet(ctx, sessionMetaHash, meta.ID, raw)
		var toClean []string
		for _, k := range meta.Keys {
			if k != "" && k != meta.ID {
				toClean = append(toClean, k)
			}
		}
		if len(toClean) > 0 {
			p.HDel(ctx, sessionMetaHash, toClean...)
		}
		return nil
	})
	return err
}

func sessionBlockRecordFromMeta(field string, meta SessionBlockMeta, now time.Time) gateway.SessionBlockRecord {
	if meta.ID == "" {
		meta.ID = field
	}
	keyCount := len(meta.Keys)
	if keyCount == 0 {
		keyCount = max(1, meta.KeyCount)
	}
	remaining := int64(math.Ceil(meta.ExpiresAt.Sub(now).Seconds()))
	if remaining < 0 {
		remaining = 0
	}
	return gateway.SessionBlockRecord{
		ID:                  meta.ID,
		Scope:               meta.Scope,
		KeyPreview:          meta.KeyPreview,
		SessionID:           meta.SessionID,
		CredentialID:        meta.CredentialID,
		SceneID:             meta.SceneID,
		SceneName:           meta.SceneName,
		Reason:              meta.Reason,
		BlockedAt:           meta.BlockedAt,
		ExpiresAt:           meta.ExpiresAt,
		TTLRemainingSeconds: remaining,
		KeyCount:            keyCount,
	}
}

// ListSessionBlocks lists active session blocks from sael:session:meta and lazily
// prunes expired hash fields.
func (s *RedisStore) ListSessionBlocks(ctx context.Context) ([]gateway.SessionBlockRecord, error) {
	if s.redis == nil {
		return s.PG.ListSessionBlocks(ctx)
	}
	all, err := s.redis.HGetAll(ctx, sessionMetaHash).Result()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	items := make([]gateway.SessionBlockRecord, 0, len(all))
	var expired []string
	for field, raw := range all {
		var meta SessionBlockMeta
		if err := json.Unmarshal([]byte(raw), &meta); err != nil || !meta.ExpiresAt.After(now) {
			expired = append(expired, field)
			continue
		}
		items = append(items, sessionBlockRecordFromMeta(field, meta, now))
	}
	if len(expired) > 0 {
		_ = s.redis.HDel(ctx, sessionMetaHash, expired...).Err()
	}
	slices.SortFunc(items, func(a, b gateway.SessionBlockRecord) int {
		if b.BlockedAt.After(a.BlockedAt) {
			return 1
		}
		if a.BlockedAt.After(b.BlockedAt) {
			return -1
		}
		return strings.Compare(a.ID, b.ID)
	})
	return items, nil
}

// CountSessionBlocks returns the number of active session blocks, lazily pruning expired entries.
func (s *RedisStore) CountSessionBlocks(ctx context.Context) (int, error) {
	if s.redis == nil {
		return s.PG.CountSessionBlocks(ctx)
	}
	items, err := s.ListSessionBlocks(ctx)
	if err != nil {
		return 0, err
	}
	return len(items), nil
}

var unfreezeSessionScript = redis.NewScript(`
local deleted = 0
local metaRemoved = redis.call('HDEL', KEYS[1], ARGV[1])
deleted = deleted + metaRemoved
for i = 2, #KEYS do
	deleted = deleted + redis.call('DEL', KEYS[i])
end
return deleted`)

// UnfreezeSessionBlock atomically removes a session block entry and all of its
// backing Redis keys (and PG fallback rows), returning the logical keys deleted.
func (s *RedisStore) UnfreezeSessionBlock(ctx context.Context, id string) ([]string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, gateway.ErrNotFound
	}
	if s.redis == nil {
		return s.PG.UnfreezeSessionBlock(ctx, id)
	}

	var logicalKeys []string
	var metaFound bool
	raw, err := s.redis.HGet(ctx, sessionMetaHash, id).Result()
	if err == nil {
		metaFound = true
		var meta SessionBlockMeta
		if json.Unmarshal([]byte(raw), &meta) == nil && len(meta.Keys) > 0 {
			logicalKeys = append(logicalKeys, meta.Keys...)
		} else {
			logicalKeys = append(logicalKeys, id)
		}
	} else if !errors.Is(err, redis.Nil) {
		return nil, err
	} else {
		logicalKeys = []string{id}
	}

	// Deduplicate logical keys and build corresponding Redis keys.
	seen := make(map[string]struct{}, len(logicalKeys))
	dedupLogical := make([]string, 0, len(logicalKeys))
	redisKeys := make([]string, 0, len(logicalKeys)*2+1)
	redisKeys = append(redisKeys, sessionMetaHash)
	type lengthMember struct {
		scope  string
		length string
	}
	var lengthMembers []lengthMember
	for _, k := range logicalKeys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		dedupLogical = append(dedupLogical, k)
		if scope, n, ok := parseSessionBlockLengthKey(k); ok {
			lengthMembers = append(lengthMembers, lengthMember{scope: scope, length: strconv.Itoa(n)})
			continue
		}
		redisKeys = append(redisKeys, sessionPrefix+k)
		if strings.HasPrefix(k, "scope:") {
			redisKeys = append(redisKeys, sessionBlockLengthsRedisKey(k))
		}
	}

	deletedCount, err := unfreezeSessionScript.Run(ctx, s.redis, redisKeys, id).Int64()
	if err != nil {
		return nil, err
	}
	for _, lm := range lengthMembers {
		if n, zerr := s.redis.ZRem(ctx, sessionBlockLengthsRedisKey(lm.scope), lm.length).Result(); zerr == nil {
			deletedCount += n
		}
	}

	var pgDeleted int64
	if s.PG != nil && s.PG.pool != nil && len(dedupLogical) > 0 {
		tag, perr := s.PG.pool.Exec(ctx, "DELETE FROM gateway_session_blocks WHERE session_hash = ANY($1)", dedupLogical)
		if perr != nil {
			return nil, perr
		}
		pgDeleted = tag.RowsAffected()
	}

	if !metaFound && deletedCount == 0 && pgDeleted == 0 {
		return nil, gateway.ErrNotFound
	}
	return dedupLogical, nil
}

// UnfreezeSessionBlocksBatch unfreezes multiple session blocks, skipping IDs that already expired.
func (s *RedisStore) UnfreezeSessionBlocksBatch(ctx context.Context, ids []string) (int, []string, error) {
	if s.redis == nil {
		return s.PG.UnfreezeSessionBlocksBatch(ctx, ids)
	}
	unfrozen := 0
	var allDeleted []string
	for _, id := range ids {
		keys, err := s.UnfreezeSessionBlock(ctx, id)
		if errors.Is(err, gateway.ErrNotFound) {
			continue
		}
		if err != nil {
			return unfrozen, allDeleted, err
		}
		unfrozen++
		allDeleted = append(allDeleted, keys...)
	}
	return unfrozen, allDeleted, nil
}

// A shared scope must outlive every exact conversation it guards. Exact keys use NX.
var extendSessionScope = redis.NewScript(`
local expires=redis.call('PEXPIRETIME',KEYS[1])
if expires==-2 then redis.call('SET',KEYS[1],'1','PXAT',ARGV[1])
elseif expires>=0 and expires<tonumber(ARGV[1]) then redis.call('PEXPIREAT',KEYS[1],ARGV[1]) end
return 1`)

// SessionBlockActive checks the Redis expiry for a hashed session.
func (s *RedisStore) SessionBlockActive(ctx context.Context, key string, _ time.Time) (bool, error) {
	n, err := s.redis.Exists(ctx, sessionPrefix+key).Result()
	return n > 0, err
}

// FindSessionBlock follows sub2api's bounded MGET batches and earliest-match order.
func (s *RedisStore) FindSessionBlock(ctx context.Context, keys []string, _ time.Time) (string, error) {
	const batchSize = 128
	for start := 0; start < len(keys); start += batchSize {
		end := min(start+batchSize, len(keys))
		redisKeys := make([]string, end-start)
		for i, key := range keys[start:end] {
			redisKeys[i] = sessionPrefix + key
		}
		values, err := s.redis.MGet(ctx, redisKeys...).Result()
		if err != nil {
			return "", err
		}
		for i, value := range values {
			if value != nil {
				return keys[start+i], nil
			}
		}
	}
	return "", nil
}

var _ gateway.SessionBlockLengthStore = (*RedisStore)(nil)

func sessionBlockLengthsRedisKey(scope string) string {
	return sessionPrefix + "lengths:" + scope
}

var putSessionBlockLengthsScript = redis.NewScript(`
local nowMs = tonumber(ARGV[1])
local untilMs = tonumber(ARGV[2])
redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', nowMs)
for i = 3, #ARGV do
	local member = ARGV[i]
	local cur = redis.call('ZSCORE', KEYS[1], member)
	if not cur or tonumber(cur) < untilMs then
		redis.call('ZADD', KEYS[1], untilMs, member)
	end
	-- Keep the longest expiry per length.
end
local expires = redis.call('PEXPIRETIME', KEYS[1])
if expires == -1 or (expires >= 0 and expires < untilMs) then
	redis.call('PEXPIREAT', KEYS[1], untilMs)
end
return 1`)

// PutSessionBlockLengths records frozen transcript lengths for scope in a Redis ZSET,
// preserving longer existing expiries per length and extending the key TTL to match.
func (s *RedisStore) PutSessionBlockLengths(ctx context.Context, scope string, lengths []int, until time.Time) error {
	now := time.Now()
	if scope == "" || !until.After(now) {
		return nil
	}
	targets := normalizeSessionBlockLengths(lengths)
	if len(targets) == 0 {
		return nil
	}
	args := make([]any, 0, 2+len(targets))
	args = append(args, now.UnixMilli(), until.UnixMilli())
	for _, n := range targets {
		args = append(args, strconv.Itoa(n))
	}
	return putSessionBlockLengthsScript.Run(ctx, s.redis, []string{sessionBlockLengthsRedisKey(scope)}, args...).Err()
}

// SessionBlockLengths returns active frozen transcript lengths for scope in ascending order.
func (s *RedisStore) SessionBlockLengths(ctx context.Context, scope string, now time.Time) ([]int, error) {
	if scope == "" {
		return nil, nil
	}
	members, err := s.redis.ZRangeArgs(ctx, redis.ZRangeArgs{
		Key:     sessionBlockLengthsRedisKey(scope),
		Start:   "(" + strconv.FormatInt(now.UnixMilli(), 10),
		Stop:    "+inf",
		ByScore: true,
	}).Result()
	if err != nil {
		return nil, err
	}
	lengths := make([]int, 0, len(members))
	for _, member := range members {
		if n, err := strconv.Atoi(member); err == nil && n > 0 {
			lengths = append(lengths, n)
		}
	}
	return normalizeSessionBlockLengths(lengths), nil
}

func (s *RedisStore) migrateSessionBlocks(ctx context.Context) error {
	rows, err := s.pool.Query(ctx, "SELECT session_hash,expires_at FROM gateway_session_blocks WHERE expires_at>now()")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var until time.Time
		if err := rows.Scan(&key, &until); err != nil {
			return err
		}
		if strings.HasPrefix(key, sessionBlockLengthPrefix) {
			if scope, n, ok := parseSessionBlockLengthKey(key); ok {
				if err := s.PutSessionBlockLengths(ctx, scope, []int{n}, until); err != nil && !errors.Is(err, redis.Nil) {
					return err
				}
			}
			continue
		}
		if err := s.PutSessionBlock(ctx, key, until); err != nil && !errors.Is(err, redis.Nil) {
			return err
		}
	}
	return rows.Err()
}
