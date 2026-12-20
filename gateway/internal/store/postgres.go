// Package store persists gateway policy, audit events, and counters in PostgreSQL.
package store

import (
	"bufio"
	"bytes"
	"context"
	"crypto/cipher"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cipherTing/sael/gateway/internal/gateway"
	"github.com/cipherTing/sael/gateway/internal/policy"
	"github.com/cipherTing/sael/gateway/internal/protocol"
)

//go:embed migrations/*.sql
var migrations embed.FS

const (
	// DefaultRetentionDays is applied when retention_days is unset or non-positive.
	DefaultRetentionDays = 30
	// MaxSpoolBytes caps local fallback spool file growth to protect disk capacity.
	MaxSpoolBytes int64 = 128 << 20
)

var (
	// ErrConflict indicates an optimistic-lock timestamp mismatch during policy updates.
	ErrConflict = gateway.ErrConflict
	// ErrSpoolFull indicates the local fallback spool reached its configured byte cap.
	ErrSpoolFull = errors.New("local spool capacity exceeded")
)

// EventQuery extends gateway.EventFilter with transport, folding, and keyset cursor options.
type EventQuery = gateway.EventQuery

// PolicyChangeRecord extends gateway.PolicyChange with its database ID for rollback targeting.
type PolicyChangeRecord = gateway.PolicyChangeRecord

// PG persists policy, events, and minute counts in PostgreSQL.
type PG struct {
	credentialCipher      cipher.AEAD
	pool                  *pgxpool.Pool
	spoolPath             string
	maxSpoolBytes         int64
	spoolMu               sync.Mutex
	policyMu              sync.RWMutex
	cachedPolicy          policy.Policy
	cachedPolicyUpdatedAt time.Time
	hasCachedPolicy       bool
	jevMu                 sync.RWMutex
	cachedJev             gateway.JevConfig
	hasCachedJev          bool
	upstreamMu            sync.RWMutex
	cachedUpstream        gateway.UpstreamConfig
	hasUpstream           bool

	// Debounced asynchronous last_used_at updates for Review API keys.
	reviewKeyTouchMu    sync.Mutex
	reviewKeyLastTouch  map[string]time.Time
	reviewKeyPending    map[string]time.Time
	reviewKeyTouchStop  chan struct{}
	reviewKeyTouchDone  chan struct{}
	reviewKeyTouchStart sync.Once
	closeOnce           sync.Once
}

// Open connects to PostgreSQL and applies unapplied embedded migrations once.
func Open(ctx context.Context, dsn, spoolPath string) (*PG, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	if err := applyMigrations(ctx, pool); err != nil {
		pool.Close()
		return nil, err
	}
	store := &PG{
		pool:          pool,
		spoolPath:     spoolPath,
		maxSpoolBytes: MaxSpoolBytes,
	}
	if err := store.redactHistoricalEvents(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	if _, err := store.Policy(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	if _, err := store.Jev(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	if _, err := store.Upstream(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return store, nil
}

// Close flushes pending debounced key touches and releases PostgreSQL pool resources.
func (s *PG) Close() {
	s.closeOnce.Do(func() {
		s.stopReviewKeyTouchWorker()
		if s.pool != nil {
			s.pool.Close()
		}
	})
}

func (s *PG) spoolLimit() int64 {
	if s != nil && s.maxSpoolBytes > 0 {
		return s.maxSpoolBytes
	}
	return MaxSpoolBytes
}

// PingPG checks PostgreSQL reachability and returns round-trip latency.
func (s *PG) PingPG(ctx context.Context) (time.Duration, error) {
	start := time.Now()
	err := s.pool.Ping(ctx)
	return time.Since(start), err
}

// SpoolStatus reports whether PG fallback spool files hold pending records.
func (s *PG) SpoolStatus() (spooling bool, pendingBytes int64, pendingLines int64) {
	if s == nil || s.spoolPath == "" {
		return false, 0, 0
	}
	s.spoolMu.Lock()
	defer s.spoolMu.Unlock()
	return inspectSpoolFiles(s.spoolPath, s.spoolPath+".counts")
}

func inspectSpoolFiles(paths ...string) (spooling bool, pendingBytes int64, pendingLines int64) {
	for _, path := range paths {
		if path == "" {
			continue
		}
		info, err := os.Stat(path) // #nosec G703 -- Fixed spool paths from deployment config.
		if err != nil {
			continue
		}
		size := info.Size()
		if size > 0 {
			spooling = true
			pendingBytes += size
			pendingLines += countFileLines(path)
		}
	}
	return spooling, pendingBytes, pendingLines
}

func countFileLines(path string) int64 {
	f, err := os.Open(path) // #nosec G703 -- Fixed spool paths from deployment config.
	if err != nil {
		return 0
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, 32*1024)
	var lines int64
	var sawData, endedWithNewline bool
	for {
		n, err := f.Read(buf)
		if n > 0 {
			sawData = true
			lines += int64(bytes.Count(buf[:n], []byte{'\n'}))
			endedWithNewline = buf[n-1] == '\n'
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return lines
		}
	}
	if sawData && !endedWithNewline {
		lines++
	}
	return lines
}

// Upstream returns the saved forwarding destination, using the last known value during a database outage.
func (s *PG) Upstream(ctx context.Context) (gateway.UpstreamConfig, error) {
	var c gateway.UpstreamConfig
	err := s.pool.QueryRow(ctx, "SELECT base_url,updated_at FROM gateway_upstream WHERE id=1").Scan(&c.BaseURL, &c.UpdatedAt)
	if err != nil {
		s.upstreamMu.RLock()
		defer s.upstreamMu.RUnlock()
		if s.hasUpstream {
			return s.cachedUpstream, nil
		}
		return c, err
	}
	s.upstreamMu.Lock()
	s.cachedUpstream, s.hasUpstream = c, true
	s.upstreamMu.Unlock()
	return c, nil
}

// UpdateUpstream saves the forwarding destination.
func (s *PG) UpdateUpstream(ctx context.Context, c gateway.UpstreamConfig) (gateway.UpstreamConfig, error) {
	err := s.pool.QueryRow(ctx, "UPDATE gateway_upstream SET base_url=$1,updated_at=now() WHERE id=1 RETURNING updated_at", c.BaseURL).Scan(&c.UpdatedAt)
	if err == nil {
		s.upstreamMu.Lock()
		s.cachedUpstream, s.hasUpstream = c, true
		s.upstreamMu.Unlock()
	}
	return c, err
}

// SeedUpstream imports deployment values only when the platform has no saved destination.
func (s *PG) SeedUpstream(ctx context.Context, baseURL string) error {
	if baseURL == "" {
		return nil
	}
	_, err := s.pool.Exec(ctx, "UPDATE gateway_upstream SET base_url=$1,updated_at=now() WHERE id=1 AND base_url=''", baseURL)
	if err != nil {
		return err
	}
	_, err = s.Upstream(ctx)
	return err
}

// Jev returns the current saved classifier connection.
func (s *PG) Jev(ctx context.Context) (gateway.JevConfig, error) {
	var c gateway.JevConfig
	err := s.pool.QueryRow(ctx, "SELECT base_url,model,api_key,timeout_ms,COALESCE(max_input_chars,5000),updated_at FROM gateway_jev WHERE id=1").Scan(&c.BaseURL, &c.Model, &c.APIKey, &c.TimeoutMS, &c.MaxInputChars, &c.UpdatedAt)
	if err != nil {
		s.jevMu.RLock()
		defer s.jevMu.RUnlock()
		if s.hasCachedJev {
			return s.cachedJev, nil
		}
		return c, err
	}
	s.jevMu.Lock()
	s.cachedJev, s.hasCachedJev = c, true
	s.jevMu.Unlock()
	return c, err
}

// UpdateJev saves one complete classifier connection.
func (s *PG) UpdateJev(ctx context.Context, c gateway.JevConfig) (gateway.JevConfig, error) {
	if c.TimeoutMS == 0 {
		c.TimeoutMS = 5000
	}
	if c.MaxInputChars == 0 {
		c.MaxInputChars = gateway.DefaultJevInputChars
	}
	err := s.pool.QueryRow(ctx, "UPDATE gateway_jev SET base_url=$1, model=$2, api_key=$3, timeout_ms=$4, max_input_chars=$5, updated_at=now() WHERE id=1 RETURNING updated_at", c.BaseURL, c.Model, c.APIKey, c.TimeoutMS, c.MaxInputChars).Scan(&c.UpdatedAt)
	if err == nil {
		s.jevMu.Lock()
		s.cachedJev, s.hasCachedJev = c, true
		s.jevMu.Unlock()
	}
	return c, err
}

// SeedJevDefaults initializes the guard once; later console edits survive restarts.
func (s *PG) SeedJevDefaults(ctx context.Context, maxInputChars int) error {
	if maxInputChars <= 0 {
		maxInputChars = gateway.DefaultJevInputChars
	}
	_, err := s.pool.Exec(ctx, "UPDATE gateway_jev SET max_input_chars=$1 WHERE id=1 AND max_input_chars IS NULL", maxInputChars)
	return err
}

// Policy loads the current policy snapshot.
func (s *PG) Policy(ctx context.Context) (policy.Policy, error) {
	p, _, err := s.policyWithUpdatedAt(ctx)
	return p, err
}

// PolicyUpdatedAt returns the timestamp of the last saved policy change.
func (s *PG) PolicyUpdatedAt(ctx context.Context) (time.Time, error) {
	_, updatedAt, err := s.policyWithUpdatedAt(ctx)
	return updatedAt, err
}

func (s *PG) policyWithUpdatedAt(ctx context.Context) (policy.Policy, time.Time, error) {
	var raw []byte
	var updatedAt time.Time
	var result policy.Policy
	err := s.pool.QueryRow(ctx, "SELECT body, updated_at FROM gateway_policy WHERE id=1").Scan(&raw, &updatedAt)
	if err != nil {
		s.policyMu.RLock()
		defer s.policyMu.RUnlock()
		if s.hasCachedPolicy {
			cached := clonePolicy(s.cachedPolicy)
			cached.UpdatedAt = s.cachedPolicyUpdatedAt.UTC()
			return cached, s.cachedPolicyUpdatedAt, nil
		}
		return result, time.Time{}, err
	}
	err = json.Unmarshal(raw, &result)
	if err == nil {
		policy.UpgradeLegacy(&result)
		result.UpdatedAt = updatedAt.UTC()
		s.policyMu.Lock()
		s.cachedPolicy, s.cachedPolicyUpdatedAt, s.hasCachedPolicy = clonePolicy(result), updatedAt, true
		s.policyMu.Unlock()
	}
	return result, updatedAt, err
}

// UpdatePolicy merges submitted fields under the policy row lock and records the change.
func (s *PG) UpdatePolicy(ctx context.Context, update gateway.PolicyUpdate, actor string) (policy.Policy, error) {
	next, _, err := s.UpdatePolicyIfUnmodified(ctx, update, actor, nil)
	return next, err
}

// UpdatePolicyWithLock satisfies gateway.PolicyOptimisticStore.
func (s *PG) UpdatePolicyWithLock(ctx context.Context, update gateway.PolicyUpdate, actor string, expectedUpdatedAt *time.Time) (policy.Policy, time.Time, error) {
	return s.UpdatePolicyIfUnmodified(ctx, update, actor, expectedUpdatedAt)
}

// UpdatePolicyIfUnmodified merges submitted fields under the policy row lock and
// enforces optimistic locking when expectedUpdatedAt is non-nil. On mismatch, it
// returns the latest stored policy, its updated_at timestamp, and ErrConflict.
func (s *PG) UpdatePolicyIfUnmodified(ctx context.Context, update gateway.PolicyUpdate, actor string, expectedUpdatedAt *time.Time) (policy.Policy, time.Time, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return policy.Policy{}, time.Time{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var oldRaw []byte
	var currentUpdatedAt time.Time
	if err := tx.QueryRow(ctx, "SELECT body, updated_at FROM gateway_policy WHERE id=1 FOR UPDATE").Scan(&oldRaw, &currentUpdatedAt); err != nil {
		return policy.Policy{}, time.Time{}, err
	}
	var current policy.Policy
	if err := json.Unmarshal(oldRaw, &current); err != nil {
		return policy.Policy{}, time.Time{}, err
	}
	policy.UpgradeLegacy(&current)
	current.UpdatedAt = currentUpdatedAt.UTC()
	if expectedUpdatedAt != nil && !expectedUpdatedAt.IsZero() && !policyTimestampMatches(currentUpdatedAt, *expectedUpdatedAt) {
		return current, currentUpdatedAt, ErrConflict
	}
	next, err := update.Apply(current)
	if err != nil {
		return policy.Policy{}, time.Time{}, err
	}
	next.UpdatedAt = time.Time{}
	newRaw, err := json.Marshal(next)
	if err != nil {
		return policy.Policy{}, time.Time{}, err
	}
	var nextUpdatedAt time.Time
	if err := tx.QueryRow(ctx, "UPDATE gateway_policy SET body=$1, updated_at=now() WHERE id=1 RETURNING updated_at", newRaw).Scan(&nextUpdatedAt); err != nil {
		return policy.Policy{}, time.Time{}, err
	}
	if _, err := tx.Exec(ctx, "INSERT INTO policy_changes(actor,before,after) VALUES ($1,$2,$3)", actor, oldRaw, newRaw); err != nil {
		return policy.Policy{}, time.Time{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return policy.Policy{}, time.Time{}, err
	}
	next.UpdatedAt = nextUpdatedAt.UTC()
	s.policyMu.Lock()
	s.cachedPolicy, s.cachedPolicyUpdatedAt, s.hasCachedPolicy = clonePolicy(next), nextUpdatedAt, true
	s.policyMu.Unlock()
	return next, nextUpdatedAt, nil
}

func policyTimestampMatches(current, expected time.Time) bool {
	c := current.UTC()
	e := expected.UTC()
	if e.Nanosecond() == 0 {
		return c.Truncate(time.Second).Equal(e.Truncate(time.Second))
	}
	return c.Truncate(time.Microsecond).Equal(e.Truncate(time.Microsecond))
}

func clonePolicy(p policy.Policy) policy.Policy {
	out := p
	out.Thresholds = make(map[string]float64, len(p.Thresholds))
	for key, value := range p.Thresholds {
		out.Thresholds[key] = value
	}
	out.Scenes = make([]policy.Scene, len(p.Scenes))
	for i, scene := range p.Scenes {
		out.Scenes[i] = scene
		out.Scenes[i].Models = append([]string(nil), scene.Models...)
		out.Scenes[i].Endpoints = append([]string(nil), scene.Endpoints...)
		if scene.Enabled != nil {
			value := *scene.Enabled
			out.Scenes[i].Enabled = &value
		}
		out.Scenes[i].Questions = append([]string(nil), scene.Questions...)
		out.Scenes[i].Conditions = append([]policy.Condition(nil), scene.Conditions...)
	}
	if p.PreviewChars != nil {
		value := *p.PreviewChars
		out.PreviewChars = &value
	}
	if p.RetentionDays != nil {
		value := *p.RetentionDays
		out.RetentionDays = &value
	}
	return out
}

func (s *PG) insertEvent(ctx context.Context, event gateway.Event) error {
	return s.insertEventRedacted(ctx, event, false)
}

func (s *PG) insertEventRedacted(ctx context.Context, event gateway.Event, alreadyRedacted bool) error {
	if !alreadyRedacted {
		event.Redact()
	}
	raw, err := marshalPostgresJSON(event)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO audit_events(id,time,kind,action,request_id,body)
 SELECT e->>'id',(e->>'time')::timestamptz,e->>'kind',e->'decision'->>'action',e->>'request_id',e
 FROM (SELECT $1::jsonb AS e) input ON CONFLICT (id) DO NOTHING`, raw)
	return err
}

// WriteEvent persists an event or appends it to the local spool on DB failure.
func (s *PG) WriteEvent(ctx context.Context, event gateway.Event) error {
	event.Redact()
	if err := s.insertEventRedacted(ctx, event, true); err == nil {
		return nil
	}
	if s.spoolPath == "" {
		return errors.New("database event write failed and spool is not configured")
	}
	s.spoolMu.Lock()
	defer s.spoolMu.Unlock()
	return appendSpoolWithLimit(s.spoolPath, event, s.spoolLimit(), s.spoolPath+".counts")
}

func appendSpool(path string, item any) error {
	return appendSpoolWithLimit(path, item, MaxSpoolBytes)
}

func appendSpoolWithLimit(path string, item any, maxBytes int64, siblingPaths ...string) error {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(item); err != nil {
		return err
	}
	if maxBytes > 0 {
		var current int64
		if info, err := os.Stat(path); err == nil { // #nosec G703 -- The spool path is an operator deployment setting, never request data.
			current += info.Size()
		}
		for _, sibling := range siblingPaths {
			if sibling == "" || sibling == path {
				continue
			}
			if info, err := os.Stat(sibling); err == nil { // #nosec G703 -- Fixed sibling spool path.
				current += info.Size()
			}
		}
		if current+int64(buf.Len()) > maxBytes {
			return fmt.Errorf("%w (%d/%d bytes)", ErrSpoolFull, current, maxBytes)
		}
	}
	// #nosec G703 -- The spool path is an operator deployment setting, never request data.
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	// #nosec G703 -- The spool path is an operator deployment setting, never request data.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// Replay imports spooled events and counts after PostgreSQL recovers.
func (s *PG) Replay(ctx context.Context) error {
	if s.spoolPath == "" {
		return nil
	}
	s.spoolMu.Lock()
	defer s.spoolMu.Unlock()
	if err := s.replayEvents(ctx); err != nil {
		return err
	}
	return s.replayCounts(ctx)
}

func (s *PG) replayEvents(ctx context.Context) error {
	// #nosec G703 -- The spool path is an operator deployment setting, never request data.
	f, err := os.Open(s.spoolPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		var event gateway.Event
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			return err
		}
		if err := s.insertEventRedacted(ctx, event, false); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	// #nosec G703 -- The spool path is an operator deployment setting, never request data.
	return os.Remove(s.spoolPath)
}

// Increment adds one request outcome to its minute bucket or local spool.
func (s *PG) Increment(ctx context.Context, count gateway.Count) error {
	err := s.increment(ctx, count)
	if err == nil {
		return nil
	}
	if s.spoolPath == "" || count.ID == "" {
		return err
	}
	s.spoolMu.Lock()
	defer s.spoolMu.Unlock()
	return appendSpoolWithLimit(s.spoolPath+".counts", count, s.spoolLimit(), s.spoolPath)
}

func (s *PG) replayCounts(ctx context.Context) error {
	path := s.spoolPath + ".counts"
	// #nosec G703 -- The spool path is an operator deployment setting, never request data.
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		var count gateway.Count
		if err := json.Unmarshal(scanner.Bytes(), &count); err != nil {
			return err
		}
		if count.ID == "" {
			return errors.New("spooled count is missing ID")
		}
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, "INSERT INTO replayed_counts(id) VALUES ($1) ON CONFLICT DO NOTHING", count.ID)
		if err == nil && tag.RowsAffected() == 1 {
			err = writeCount(ctx, tx, count)
		}
		if err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	// #nosec G703 -- The spool path is an operator deployment setting, never request data.
	return os.Remove(path)
}

// Overview aggregates minute outcomes and event breakdowns.
func (s *PG) Overview(ctx context.Context, since, until time.Time) (gateway.Overview, error) {
	out := gateway.Overview{Since: since, Trend: []gateway.TrendPoint{}, Scenes: []gateway.NamedCount{}, Questions: []gateway.NamedCount{}}
	rows, err := s.pool.Query(ctx, `SELECT bucket,outcome,sum(count),sum(classifier_sum_ms),sum(classifier_samples) FROM gateway_counts_minute WHERE bucket >= date_trunc('minute',$1::timestamptz) AND bucket < $2::timestamptz GROUP BY bucket,outcome ORDER BY bucket`, since, until)
	if err != nil {
		return out, err
	}
	var classifierSum, classifierSamples int64
	for rows.Next() {
		var point gateway.TrendPoint
		if err := rows.Scan(&point.Time, &point.Outcome, &point.Count, &point.ClassifierSumMS, &point.ClassifierSamples); err != nil {
			rows.Close()
			return out, err
		}
		out.Trend = append(out.Trend, point)
		out.Total += point.Count
		classifierSum += point.ClassifierSumMS
		classifierSamples += point.ClassifierSamples
		switch point.Outcome {
		case "clean":
			out.Checked += point.Count
		case "hit_allowed":
			out.Checked += point.Count
			out.Hits += point.Count
		case "blocked":
			out.Checked += point.Count
			out.Hits += point.Count
			out.Blocked += point.Count
		case "unreviewed":
			out.Unreviewed += point.Count
		case "no_text":
			out.NoText += point.Count
		case "disabled":
			out.Disabled += point.Count
		}
	}
	if classifierSamples > 0 {
		out.ClassifierAvgMS = classifierSum / classifierSamples
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	var updatedAt *time.Time
	if err := s.pool.QueryRow(ctx, `SELECT max(last_seen) FROM gateway_counts_minute WHERE bucket >= date_trunc('minute',$1::timestamptz) AND bucket < $2::timestamptz`, since, until).Scan(&updatedAt); err != nil {
		return out, err
	}
	if updatedAt != nil {
		out.UpdatedAt = *updatedAt
	}
	rows, err = s.pool.Query(ctx, `SELECT coalesce(nullif(risk_scene_name,''),nullif(risk_scene_id,''),'unmatched'),count(*) FROM audit_events WHERE kind='hit' AND request_source='gateway' AND time >= $1 AND time < $2 GROUP BY 1 ORDER BY 2 DESC`, since, until)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var item gateway.NamedCount
		if err := rows.Scan(&item.Name, &item.Count); err != nil {
			rows.Close()
			return out, err
		}
		out.Scenes = append(out.Scenes, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return out, err
	}
	rows, err = s.pool.Query(ctx, `SELECT hit->>'question',count(*) FROM audit_events CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN jsonb_typeof(body->'decision'->'hits')='array' THEN body->'decision'->'hits' ELSE '[]'::jsonb END) hit WHERE kind='hit' AND request_source='gateway' AND time >= $1 AND time < $2 GROUP BY 1 ORDER BY 2 DESC`, since, until)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var item gateway.NamedCount
		if err := rows.Scan(&item.Name, &item.Count); err != nil {
			rows.Close()
			return out, err
		}
		out.Questions = append(out.Questions, item)
	}
	err = rows.Err()
	rows.Close()
	return out, err
}

func buildEventsWhere(q EventQuery) (string, []any) {
	var conds []string
	var args []any
	addArg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}

	if !q.Since.IsZero() {
		conds = append(conds, "time >= "+addArg(q.Since))
	}
	if !q.Until.IsZero() {
		conds = append(conds, "time < "+addArg(q.Until))
	}
	if !q.BeforeTime.IsZero() {
		if q.BeforeID != "" {
			tParam := addArg(q.BeforeTime)
			idParam := addArg(q.BeforeID)
			conds = append(conds, fmt.Sprintf("(time, id) < (%s, %s)", tParam, idParam))
		} else {
			conds = append(conds, "time < "+addArg(q.BeforeTime))
		}
	}

	switch {
	case q.Kind == "":
		if !q.IncludeUnreviewed {
			conds = append(conds, "kind NOT IN ('exempt','sampled')")
		}
	case q.Kind == "hit" && q.IncludeUnreviewed:
		conds = append(conds, "kind IN ('hit','exempt','sampled')")
	default:
		conds = append(conds, "kind = "+addArg(q.Kind))
	}

	if q.Action != "" {
		conds = append(conds, "action = "+addArg(q.Action))
	}
	if q.Endpoint == "openai_images" {
		conds = append(conds, "risk_protocol IN ('openai_images','openai_images_generations','openai_images_edits')")
	} else if q.Endpoint != "" {
		conds = append(conds, "risk_protocol = "+addArg(q.Endpoint))
	}
	if q.Model != "" {
		conds = append(conds, "risk_model = "+addArg(q.Model))
	}
	if q.Scene != "" {
		conds = append(conds, "risk_scene_id = "+addArg(q.Scene))
	}
	if q.ErrorKind != "" {
		conds = append(conds, "risk_error_kind = "+addArg(q.ErrorKind))
	}
	if q.CredentialID != "" {
		conds = append(conds, "risk_credential_id = "+addArg(q.CredentialID))
	}
	if q.ClientIP != "" {
		conds = append(conds, "risk_client_ip = "+addArg(q.ClientIP))
	}
	if q.SessionID != "" {
		conds = append(conds, "risk_session_id = "+addArg(q.SessionID))
	}
	if q.RequestSource != "" {
		conds = append(conds, "request_source = "+addArg(q.RequestSource))
	}
	if q.ReviewAPIKeyID != "" {
		conds = append(conds, "body->>'review_api_key_id' = "+addArg(q.ReviewAPIKeyID))
	}
	if q.Transport == "http" {
		conds = append(conds, "(risk_transport = 'http' OR risk_transport = '')")
	} else if q.Transport != "" {
		conds = append(conds, "risk_transport = "+addArg(q.Transport))
	}
	if q.Folded != nil {
		conds = append(conds, "risk_text_folded = "+addArg(*q.Folded))
	}
	if q.Search != "" {
		p := addArg("%" + q.Search + "%")
		conds = append(conds, fmt.Sprintf(`(request_id ILIKE %s OR body->>'text' ILIKE %s OR body->>'text_preview' ILIKE %s OR risk_model ILIKE %s OR risk_client_ip ILIKE %s OR risk_session_id ILIKE %s OR body->>'client_request_id' ILIKE %s OR body->'parameters'->>'conversation_id' ILIKE %s OR body->'parameters'->>'previous_response_id' ILIKE %s)`, p, p, p, p, p, p, p, p, p))
	}

	if len(conds) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

const eventListProjectionSQL = `SELECT (body - 'text') || jsonb_build_object(
	'request_source', request_source,
	'text_available', coalesce(body->>'text', '') <> '',
	'text_chars', char_length(coalesce(body->>'text', '')),
	'text_preview', left(coalesce(nullif(body->>'text', ''), body->>'text_preview', ''), 500)
) FROM audit_events`

// Events returns a filtered page of hit and failure events.
func (s *PG) Events(ctx context.Context, f gateway.EventFilter) ([]gateway.Event, error) {
	return s.QueryEvents(ctx, EventQuery{EventFilter: f})
}

// QueryEvents returns a filtered page of audit events using indexed generated columns
// and optional keyset pagination while stripping heavy full text in SQL.
func (s *PG) QueryEvents(ctx context.Context, q EventQuery) ([]gateway.Event, error) {
	if q.Limit < 1 || q.Limit > 200 {
		q.Limit = 50
	}
	if q.Offset < 0 {
		q.Offset = 0
	}
	where, args := buildEventsWhere(q)
	args = append(args, q.Limit)
	query := eventListProjectionSQL + where + fmt.Sprintf(" ORDER BY time DESC, id DESC LIMIT $%d", len(args))
	if q.BeforeTime.IsZero() && q.Offset > 0 {
		args = append(args, q.Offset)
		query += fmt.Sprintf(" OFFSET $%d", len(args))
	}

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []gateway.Event{}
	for rows.Next() {
		var raw []byte
		var event gateway.Event
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			return nil, err
		}
		event.EndpointGroup = protocol.Group(event.Protocol)
		event.ImageOperation = protocol.ImageOperation(event.Protocol)
		out = append(out, event)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if err := s.hydrateCredentials(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

// StreamEvents streams matching events in bounded keyset pages without holding
// an open database cursor across slow consumers.
func (s *PG) StreamEvents(ctx context.Context, f gateway.EventFilter, fn func(gateway.Event) error) error {
	return s.StreamEventsQuery(ctx, EventQuery{EventFilter: f}, fn)
}

// StreamEventQuery satisfies gateway.EventQueryStreamer.
func (s *PG) StreamEventQuery(ctx context.Context, q EventQuery, fn func(gateway.Event) error) error {
	return s.StreamEventsQuery(ctx, q, fn)
}

// StreamEventsQuery streams matching events using EventQuery filters and keyset paging.
func (s *PG) StreamEventsQuery(ctx context.Context, q EventQuery, fn func(gateway.Event) error) error {
	const pageSize = 200
	cursor := q
	cursor.Offset = 0
	cursor.Limit = pageSize
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		batch, err := s.QueryEvents(ctx, cursor)
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			return nil
		}
		for _, event := range batch {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := fn(event); err != nil {
				return err
			}
		}
		if len(batch) < pageSize {
			return nil
		}
		last := batch[len(batch)-1]
		cursor.BeforeTime = last.Time
		cursor.BeforeID = last.ID
	}
}

// Event retrieves one stored event by ID.
func (s *PG) Event(ctx context.Context, id string) (gateway.Event, error) {
	var raw []byte
	var out gateway.Event
	err := s.pool.QueryRow(ctx, "SELECT body || jsonb_build_object('request_source',request_source) FROM audit_events WHERE id=$1", id).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, gateway.ErrNotFound
	}
	if err != nil {
		return out, err
	}
	err = json.Unmarshal(raw, &out)
	if err != nil {
		return out, err
	}
	out.EndpointGroup = protocol.Group(out.Protocol)
	out.ImageOperation = protocol.ImageOperation(out.Protocol)
	items := []gateway.Event{out}
	err = s.hydrateCredentials(ctx, items)
	return items[0], err
}

// Changes returns recent policy edits in reverse order.
func (s *PG) Changes(ctx context.Context) ([]gateway.PolicyChange, error) {
	records, err := s.listPolicyChanges(ctx, 20)
	if err != nil {
		return nil, err
	}
	out := make([]gateway.PolicyChange, 0, len(records))
	for _, r := range records {
		out = append(out, gateway.PolicyChange{
			ID:     r.ID,
			Time:   r.Time,
			Actor:  r.Actor,
			Before: r.Before,
			After:  r.After,
		})
	}
	return out, nil
}

// ListPolicyChanges returns recent policy edits including database IDs for rollback.
func (s *PG) ListPolicyChanges(ctx context.Context) ([]PolicyChangeRecord, error) {
	return s.listPolicyChanges(ctx, 50)
}

func (s *PG) listPolicyChanges(ctx context.Context, limit int) ([]PolicyChangeRecord, error) {
	if limit < 1 || limit > 200 {
		limit = 20
	}
	rows, err := s.pool.Query(ctx, "SELECT id, time, actor, before, after FROM policy_changes ORDER BY id DESC LIMIT $1", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PolicyChangeRecord{}
	for rows.Next() {
		var change PolicyChangeRecord
		var before, after []byte
		if err := rows.Scan(&change.ID, &change.Time, &change.Actor, &before, &after); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(before, &change.Before); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(after, &change.After); err != nil {
			return nil, err
		}
		out = append(out, change)
	}
	return out, rows.Err()
}

// RollbackPolicyChange restores the policy snapshot saved before change id and
// records the rollback itself as a new policy_changes entry.
func (s *PG) RollbackPolicyChange(ctx context.Context, id int64, actor string) (policy.Policy, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return policy.Policy{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var currentRaw []byte
	if err := tx.QueryRow(ctx, "SELECT body FROM gateway_policy WHERE id=1 FOR UPDATE").Scan(&currentRaw); err != nil {
		return policy.Policy{}, err
	}
	var targetRaw []byte
	err = tx.QueryRow(ctx, "SELECT before FROM policy_changes WHERE id=$1", id).Scan(&targetRaw)
	if errors.Is(err, pgx.ErrNoRows) {
		return policy.Policy{}, gateway.ErrNotFound
	}
	if err != nil {
		return policy.Policy{}, err
	}
	var target policy.Policy
	if err := json.Unmarshal(targetRaw, &target); err != nil {
		return policy.Policy{}, err
	}
	policy.UpgradeLegacy(&target)
	target.UpdatedAt = time.Time{}
	if err := policy.Validate(target); err != nil {
		return policy.Policy{}, fmt.Errorf("%w: %w", gateway.ErrInvalidPolicy, err)
	}
	newRaw, err := json.Marshal(target)
	if err != nil {
		return policy.Policy{}, err
	}
	var updatedAt time.Time
	if err := tx.QueryRow(ctx, "UPDATE gateway_policy SET body=$1, updated_at=now() WHERE id=1 RETURNING updated_at", newRaw).Scan(&updatedAt); err != nil {
		return policy.Policy{}, err
	}
	if actor == "" {
		actor = "admin"
	}
	if _, err := tx.Exec(ctx, "INSERT INTO policy_changes(actor,before,after) VALUES ($1,$2,$3)", actor, currentRaw, newRaw); err != nil {
		return policy.Policy{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return policy.Policy{}, err
	}
	target.UpdatedAt = updatedAt.UTC()
	s.policyMu.Lock()
	s.cachedPolicy, s.cachedPolicyUpdatedAt, s.hasCachedPolicy = clonePolicy(target), updatedAt, true
	s.policyMu.Unlock()
	return target, nil
}

// Prune removes expired session blocks and records older than days (defaulting to 30 days)
// across all time-series, audit, replay, and alerting tables.
func (s *PG) Prune(ctx context.Context, days int) error {
	if _, err := s.pool.Exec(ctx, "DELETE FROM gateway_session_blocks WHERE expires_at <= now()"); err != nil {
		return err
	}
	if days <= 0 {
		days = DefaultRetentionDays
	}
	statements := []string{
		"DELETE FROM audit_events WHERE time < now() - ($1 * interval '1 day')",
		"DELETE FROM gateway_counts_minute WHERE bucket < now() - ($1 * interval '1 day')",
		"DELETE FROM gateway_measurements_minute WHERE bucket < now() - ($1 * interval '1 day')",
		"DELETE FROM gateway_scene_matches_minute WHERE bucket < now() - ($1 * interval '1 day')",
		"DELETE FROM gateway_jev_errors_minute WHERE bucket < now() - ($1 * interval '1 day')",
		"DELETE FROM review_api_counts_minute WHERE bucket < now() - ($1 * interval '1 day')",
		"DELETE FROM review_api_scene_counts_minute WHERE bucket < now() - ($1 * interval '1 day')",
		"DELETE FROM review_api_latency_minute WHERE bucket < now() - ($1 * interval '1 day')",
		"DELETE FROM review_api_requests_second WHERE second < now() - ($1 * interval '1 day')",
		"DELETE FROM replayed_counts WHERE created_at < now() - ($1 * interval '1 day')",
		"DELETE FROM gateway_admin_audit_logs WHERE time < now() - ($1 * interval '1 day')",
		"DELETE FROM gateway_alert_events WHERE time < now() - ($1 * interval '1 day')",
	}
	for _, stmt := range statements {
		if _, err := s.pool.Exec(ctx, stmt, days); err != nil {
			return err
		}
	}
	return nil
}
