package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/cipherTing/sael/gateway/internal/gateway"
)

const (
	reviewKeyTouchDebounce = 30 * time.Second
	reviewKeyFlushInterval = 2 * time.Second
)

// ReviewAPIKeyRecord aliases gateway.ReviewAPIKey including its disabled toggle state.
type ReviewAPIKeyRecord = gateway.ReviewAPIKey

// ReviewAPIKeyUpdate describes optional fields to patch on a Review API key.
type ReviewAPIKeyUpdate struct {
	Name     *string
	Note     *string
	Disabled *bool
}

func reviewAPISecret() (string, error) {
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return "sk-sael-review-" + hex.EncodeToString(raw[:]), nil
}

func reviewAPIKeyView(id, name, note, prefix string, created time.Time, last, revoked *time.Time, disabled bool, count int64) gateway.ReviewAPIKey {
	return gateway.ReviewAPIKey{ID: id, Name: name, Note: note, Prefix: prefix, Masked: prefix + "******", CreatedAt: created, LastUsedAt: last, RevokedAt: revoked, Disabled: disabled, RequestCount: count}
}

func (s *PG) ensureReviewKeyTouchWorker() {
	s.reviewKeyTouchStart.Do(func() {
		s.reviewKeyTouchMu.Lock()
		if s.reviewKeyLastTouch == nil {
			s.reviewKeyLastTouch = make(map[string]time.Time)
		}
		if s.reviewKeyPending == nil {
			s.reviewKeyPending = make(map[string]time.Time)
		}
		s.reviewKeyTouchStop = make(chan struct{})
		s.reviewKeyTouchDone = make(chan struct{})
		stopCh := s.reviewKeyTouchStop
		doneCh := s.reviewKeyTouchDone
		s.reviewKeyTouchMu.Unlock()

		go func() {
			defer close(doneCh)
			ticker := time.NewTicker(reviewKeyFlushInterval)
			defer ticker.Stop()
			for {
				select {
				case <-stopCh:
					s.flushReviewKeyTouches()
					return
				case <-ticker.C:
					s.flushReviewKeyTouches()
				}
			}
		}()
	})
}

func (s *PG) stopReviewKeyTouchWorker() {
	s.reviewKeyTouchMu.Lock()
	stopCh := s.reviewKeyTouchStop
	doneCh := s.reviewKeyTouchDone
	s.reviewKeyTouchStop = nil
	s.reviewKeyTouchMu.Unlock()
	if stopCh != nil {
		close(stopCh)
		if doneCh != nil {
			<-doneCh
		}
	}
}

func (s *PG) scheduleReviewKeyTouch(id string, at time.Time) {
	if id == "" || s.pool == nil {
		return
	}
	s.ensureReviewKeyTouchWorker()
	s.reviewKeyTouchMu.Lock()
	defer s.reviewKeyTouchMu.Unlock()
	if s.reviewKeyTouchStop == nil {
		return
	}
	if last, ok := s.reviewKeyLastTouch[id]; ok && at.Sub(last) < reviewKeyTouchDebounce {
		return
	}
	s.reviewKeyLastTouch[id] = at
	s.reviewKeyPending[id] = at
}

func (s *PG) flushReviewKeyTouches() {
	s.reviewKeyTouchMu.Lock()
	if len(s.reviewKeyPending) == 0 {
		s.reviewKeyTouchMu.Unlock()
		return
	}
	batchMap := s.reviewKeyPending
	s.reviewKeyPending = make(map[string]time.Time)
	s.reviewKeyTouchMu.Unlock()

	if s.pool == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	batch := &pgx.Batch{}
	for id, at := range batchMap {
		batch.Queue("UPDATE review_api_keys SET last_used_at = GREATEST(COALESCE(last_used_at, $2), $2) WHERE id=$1", id, at.UTC())
	}
	if err := s.pool.SendBatch(ctx, batch).Close(); err != nil {
		slog.Warn("debounced review API key last_used_at flush failed", "error", err)
	}
}

// AuthenticateReviewAPIKey verifies a stored secret hash, rejects revoked or
// disabled keys, and records last_used_at asynchronously without hot-path row locks.
func (s *PG) AuthenticateReviewAPIKey(ctx context.Context, secret string) (gateway.ReviewAPIKey, error) {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return gateway.ReviewAPIKey{}, gateway.ErrInvalidReviewAPIKey
	}
	hash := sha256.Sum256([]byte(secret))
	var key gateway.ReviewAPIKey
	var created time.Time
	var last, revoked *time.Time
	err := s.pool.QueryRow(ctx, `SELECT id,name,note,prefix,created_at,last_used_at,revoked_at
		FROM review_api_keys
		WHERE secret_hash=$1 AND revoked_at IS NULL AND NOT disabled`, hash[:]).Scan(&key.ID, &key.Name, &key.Note, &key.Prefix, &created, &last, &revoked)
	if errors.Is(err, pgx.ErrNoRows) {
		return gateway.ReviewAPIKey{}, gateway.ErrInvalidReviewAPIKey
	}
	if err != nil {
		return gateway.ReviewAPIKey{}, err
	}
	now := time.Now().UTC()
	key.CreatedAt, key.LastUsedAt, key.RevokedAt = created, &now, revoked
	key.Masked = key.Prefix + "******"
	s.scheduleReviewKeyTouch(key.ID, now)
	return key, nil
}

// CreateReviewAPIKey persists a hash and returns the new secret exactly once.
func (s *PG) CreateReviewAPIKey(ctx context.Context, name, note string) (gateway.ReviewAPIKey, error) {
	name, note = strings.TrimSpace(name), strings.TrimSpace(note)
	if name == "" || len([]rune(name)) > 80 || len([]rune(note)) > 240 {
		return gateway.ReviewAPIKey{}, fmt.Errorf("审核 API Key 名称或备注无效")
	}
	secret, err := reviewAPISecret()
	if err != nil {
		return gateway.ReviewAPIKey{}, err
	}
	hash := sha256.Sum256([]byte(secret))
	idBytes := make([]byte, 12)
	if _, err := rand.Read(idBytes); err != nil {
		return gateway.ReviewAPIKey{}, err
	}
	id := "rak_" + hex.EncodeToString(idBytes)
	prefix := secret[:min(18, len(secret))]
	var created time.Time
	err = s.pool.QueryRow(ctx, `INSERT INTO review_api_keys(id,name,note,secret_hash,prefix) VALUES($1,$2,$3,$4,$5) RETURNING created_at`, id, postgresText(name), postgresText(note), hash[:], prefix).Scan(&created)
	if err != nil {
		return gateway.ReviewAPIKey{}, err
	}
	view := reviewAPIKeyView(id, name, note, prefix, created, nil, nil, false, 0)
	view.Secret = secret
	return view, nil
}

// ListReviewAPIKeys returns masked credentials, disabled state, and request counts.
func (s *PG) ListReviewAPIKeys(ctx context.Context) ([]gateway.ReviewAPIKey, error) {
	return s.ListReviewAPIKeyRecords(ctx)
}

// ListReviewAPIKeyRecords returns masked credentials, request counts, and disabled states.
func (s *PG) ListReviewAPIKeyRecords(ctx context.Context) ([]ReviewAPIKeyRecord, error) {
	rows, err := s.pool.Query(ctx, `SELECT k.id,k.name,k.note,k.prefix,k.created_at,k.last_used_at,k.revoked_at,k.disabled,COALESCE(sum(c.count),0)
FROM review_api_keys k LEFT JOIN review_api_counts_minute c ON c.key_id=k.id
GROUP BY k.id ORDER BY k.created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []ReviewAPIKeyRecord{}
	for rows.Next() {
		var id, name, note, prefix string
		var created time.Time
		var last, revoked *time.Time
		var disabled bool
		var count int64
		if err := rows.Scan(&id, &name, &note, &prefix, &created, &last, &revoked, &disabled, &count); err != nil {
			return nil, err
		}
		items = append(items, reviewAPIKeyView(id, name, note, prefix, created, last, revoked, disabled, count))
	}
	return items, rows.Err()
}

// UpdateReviewAPIKey partially updates name, note, and/or disabled flag on an existing Review API key.
func (s *PG) UpdateReviewAPIKey(ctx context.Context, id string, name, note *string, disabled *bool) (gateway.ReviewAPIKey, error) {
	return s.PatchReviewAPIKey(ctx, id, ReviewAPIKeyUpdate{
		Name:     name,
		Note:     note,
		Disabled: disabled,
	})
}

// PatchReviewAPIKey partially updates name, note, and/or disabled on a Review API key.
func (s *PG) PatchReviewAPIKey(ctx context.Context, id string, patch ReviewAPIKeyUpdate) (ReviewAPIKeyRecord, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return ReviewAPIKeyRecord{}, gateway.ErrNotFound
	}
	var current ReviewAPIKeyRecord
	var created time.Time
	var last, revoked *time.Time
	err := s.pool.QueryRow(ctx, `SELECT id,name,note,prefix,created_at,last_used_at,revoked_at,disabled
		FROM review_api_keys WHERE id=$1`, id).Scan(
		&current.ID, &current.Name, &current.Note, &current.Prefix, &created, &last, &revoked, &current.Disabled,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReviewAPIKeyRecord{}, gateway.ErrNotFound
	}
	if err != nil {
		return ReviewAPIKeyRecord{}, err
	}
	nextName := current.Name
	if patch.Name != nil {
		nextName = strings.TrimSpace(*patch.Name)
		if nextName == "" || len([]rune(nextName)) > 80 {
			return ReviewAPIKeyRecord{}, fmt.Errorf("审核 API Key 名称无效")
		}
	}
	nextNote := current.Note
	if patch.Note != nil {
		nextNote = strings.TrimSpace(*patch.Note)
		if len([]rune(nextNote)) > 240 {
			return ReviewAPIKeyRecord{}, fmt.Errorf("审核 API Key 备注无效")
		}
	}
	nextDisabled := current.Disabled
	if patch.Disabled != nil {
		nextDisabled = *patch.Disabled
	}

	if _, err := s.pool.Exec(ctx, `UPDATE review_api_keys SET name=$2, note=$3, disabled=$4 WHERE id=$1`,
		id, postgresText(nextName), postgresText(nextNote), nextDisabled); err != nil {
		return ReviewAPIKeyRecord{}, err
	}
	var count int64
	if err := s.pool.QueryRow(ctx, `SELECT COALESCE(sum(count),0) FROM review_api_counts_minute WHERE key_id=$1`, id).Scan(&count); err != nil {
		return ReviewAPIKeyRecord{}, err
	}
	return reviewAPIKeyView(id, nextName, nextNote, current.Prefix, created, last, revoked, nextDisabled, count), nil
}

// RevokeReviewAPIKey makes a dedicated review credential unusable.
func (s *PG) RevokeReviewAPIKey(ctx context.Context, id string) error {
	command, err := s.pool.Exec(ctx, "UPDATE review_api_keys SET revoked_at=COALESCE(revoked_at,now()) WHERE id=$1", strings.TrimSpace(id))
	if err != nil {
		return err
	}
	if command.RowsAffected() == 0 {
		return gateway.ErrNotFound
	}
	return nil
}

func reviewAPIUpperMS(duration int64) int64 {
	for _, upper := range []int64{10, 25, 50, 100, 250, 500, 1000, 2000, 5000, 10000, 30000} {
		if duration <= upper {
			return upper
		}
	}
	return 60000
}

// reviewAPIBucketSeconds picks a responsive chart step (1m / 5m / 1h / 1d) by range.
func reviewAPIBucketSeconds(since, until time.Time) int64 {
	span := until.Sub(since)
	switch {
	case span <= 2*time.Hour:
		return 60
	case span <= 12*time.Hour:
		return 300
	case span <= 7*24*time.Hour:
		return 3600
	default:
		return 86400
	}
}

// RecordReviewAPIStat persists one HTTP review measurement transactionally.
func (s *PG) RecordReviewAPIStat(ctx context.Context, stat gateway.ReviewAPIStat) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := writeAggregate(ctx, tx, newAggregate(), nil, []gateway.ReviewAPIStat{stat}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ReviewAPIOverview reads HTTP review statistics independently of gateway ingress,
// executing subqueries in parallel and bucketing trend points by window width.
func (s *PG) ReviewAPIOverview(ctx context.Context, since, until time.Time) (gateway.ReviewAPIOverview, error) {
	out := gateway.ReviewAPIOverview{
		Since:    since,
		Until:    until,
		Outcomes: []gateway.NamedCount{},
		Scenes:   []gateway.NamedCount{},
		Keys:     []gateway.NamedCount{},
		Trend:    []gateway.ReviewAPITrend{},
	}
	stepSecs := reviewAPIBucketSeconds(since, until)

	var (
		outcomes  []gateway.NamedCount
		requests  int64
		cacheHits int64
		allowed   int64
		hits      int64
		blocked   int64
		errCount  int64
		rpm       int64
		allLat    map[int64]int64
		perBucket map[time.Time]map[int64]int64
		scenes    []gateway.NamedCount
		keys      []gateway.NamedCount
		trend     []gateway.ReviewAPITrend
	)

	g, gctx := errgroup.WithContext(ctx)

	g.Go(func() error {
		rows, err := s.pool.Query(gctx, `SELECT outcome,sum(count),sum(cache_hits) FROM review_api_counts_minute WHERE bucket >= $1 AND bucket < $2 GROUP BY outcome ORDER BY outcome`, since, until)
		if err != nil {
			return err
		}
		defer rows.Close()
		list := []gateway.NamedCount{}
		for rows.Next() {
			var outcome string
			var count, cache int64
			if err := rows.Scan(&outcome, &count, &cache); err != nil {
				return err
			}
			requests += count
			cacheHits += cache
			switch outcome {
			case "allowed":
				allowed += count
			case "hit":
				hits += count
			case "blocked":
				hits += count
				blocked += count
			case "error":
				errCount += count
			}
			list = append(list, gateway.NamedCount{Name: outcome, Count: count})
		}
		if err := rows.Err(); err != nil {
			return err
		}
		outcomes = list
		return nil
	})

	g.Go(func() error {
		return s.pool.QueryRow(gctx, `SELECT coalesce(sum(count),0) FROM review_api_requests_second WHERE second > date_trunc('second',now()) - interval '60 seconds' AND second <= now()`).Scan(&rpm)
	})

	g.Go(func() error {
		rows, err := s.pool.Query(gctx, `SELECT date_bin(make_interval(secs => $3::double precision), bucket, '1970-01-01T00:00:00Z'::timestamptz) AS b, upper_ms, sum(count)
			FROM review_api_latency_minute WHERE bucket >= $1 AND bucket < $2 GROUP BY 1, 2 ORDER BY 1, 2`, since, until, stepSecs)
		if err != nil {
			return err
		}
		defer rows.Close()
		all := map[int64]int64{}
		pb := map[time.Time]map[int64]int64{}
		for rows.Next() {
			var bucket time.Time
			var upper, n int64
			if err := rows.Scan(&bucket, &upper, &n); err != nil {
				return err
			}
			all[upper] += n
			if pb[bucket] == nil {
				pb[bucket] = map[int64]int64{}
			}
			pb[bucket][upper] += n
		}
		if err := rows.Err(); err != nil {
			return err
		}
		allLat = all
		perBucket = pb
		return nil
	})

	g.Go(func() error {
		rows, err := s.pool.Query(gctx, `SELECT scene_name,sum(count) FROM review_api_scene_counts_minute WHERE bucket >= $1 AND bucket < $2 GROUP BY scene_name ORDER BY 2 DESC,1 LIMIT 20`, since, until)
		if err != nil {
			return err
		}
		defer rows.Close()
		list := []gateway.NamedCount{}
		for rows.Next() {
			var item gateway.NamedCount
			if err := rows.Scan(&item.Name, &item.Count); err != nil {
				return err
			}
			list = append(list, item)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		scenes = list
		return nil
	})

	g.Go(func() error {
		rows, err := s.pool.Query(gctx, `SELECT CASE WHEN c.key_id='' THEN '未认证' ELSE coalesce(k.name,c.key_id)||' · '||coalesce(k.prefix||'******','') END,sum(c.count),c.key_id FROM review_api_counts_minute c LEFT JOIN review_api_keys k ON k.id=c.key_id WHERE bucket >= $1 AND bucket < $2 GROUP BY c.key_id,k.name,k.prefix ORDER BY 2 DESC,1,3 LIMIT 20`, since, until)
		if err != nil {
			return err
		}
		defer rows.Close()
		list := []gateway.NamedCount{}
		for rows.Next() {
			var item gateway.NamedCount
			if err := rows.Scan(&item.Name, &item.Count, &item.ID); err != nil {
				return err
			}
			list = append(list, item)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		keys = list
		return nil
	})

	g.Go(func() error {
		rows, err := s.pool.Query(gctx, `SELECT date_bin(make_interval(secs => $3::double precision), bucket, '1970-01-01T00:00:00Z'::timestamptz) AS b,
			sum(count),
			coalesce(sum(count) FILTER(WHERE outcome IN ('hit','blocked')),0),
			coalesce(sum(count) FILTER(WHERE outcome='blocked'),0),
			coalesce(sum(count) FILTER(WHERE outcome='error'),0),
			round(sum(duration_sum_ms)/greatest(sum(duration_samples),1))::bigint
			FROM review_api_counts_minute WHERE bucket >= $1 AND bucket < $2 GROUP BY 1 ORDER BY 1`, since, until, stepSecs)
		if err != nil {
			return err
		}
		defer rows.Close()
		list := []gateway.ReviewAPITrend{}
		for rows.Next() {
			var point gateway.ReviewAPITrend
			if err := rows.Scan(&point.Time, &point.Requests, &point.Hits, &point.Blocked, &point.Errors, &point.Duration); err != nil {
				return err
			}
			list = append(list, point)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		trend = list
		return nil
	})

	if err := g.Wait(); err != nil {
		return out, err
	}

	out.Requests = requests
	out.CacheHits = cacheHits
	out.Allowed = allowed
	out.Hits = hits
	out.Blocked = blocked
	out.Errors = errCount
	out.RPM = rpm
	out.Outcomes = outcomes
	out.Scenes = scenes
	out.Keys = keys
	out.P50MS = reviewAPIQuantile(allLat, 50)
	out.P95MS = reviewAPIQuantile(allLat, 95)
	for i := range trend {
		buckets := perBucket[trend[i].Time]
		trend[i].P50MS = reviewAPIQuantile(buckets, 50)
		trend[i].P95MS = reviewAPIQuantile(buckets, 95)
	}
	out.Trend = trend
	return out, nil
}

func reviewAPIQuantile(buckets map[int64]int64, percentile int64) int64 {
	var total int64
	for _, n := range buckets {
		total += n
	}
	if total == 0 {
		return 0
	}
	target := (total*percentile + 99) / 100
	var seen int64
	for _, upper := range []int64{10, 25, 50, 100, 250, 500, 1000, 2000, 5000, 10000, 30000, 60000} {
		seen += buckets[upper]
		if seen >= target {
			return upper
		}
	}
	return 60000
}
