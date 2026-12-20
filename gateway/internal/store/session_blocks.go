package store

import (
	"context"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cipherTing/sael/gateway/internal/gateway"
)

const sessionBlockLengthPrefix = "len:"

var _ gateway.SessionBlockLengthStore = (*PG)(nil)

// SessionBlockMeta describes one active frozen session entry for inspection and unfreezing.
type SessionBlockMeta = gateway.SessionBlockMeta

func previewSessionKey(key string) string {
	if len(key) <= 16 {
		return key
	}
	return key[:8] + "..." + key[len(key)-6:]
}

func sessionScopeLabel(key string) string {
	switch {
	case strings.HasPrefix(key, "scope:"):
		return "scope"
	case strings.HasPrefix(key, sessionBlockLengthPrefix):
		return "transcript_length"
	default:
		return "session"
	}
}

func normalizeSessionBlockLengths(lengths []int) []int {
	if len(lengths) == 0 {
		return nil
	}
	out := make([]int, 0, len(lengths))
	for _, n := range lengths {
		if n > 0 {
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func sessionBlockLengthKey(scope string, length int) string {
	return sessionBlockLengthPrefix + scope + ":" + strconv.Itoa(length)
}

func parseSessionBlockLengthKey(key string) (scope string, length int, ok bool) {
	if !strings.HasPrefix(key, sessionBlockLengthPrefix) {
		return "", 0, false
	}
	idx := strings.LastIndex(key, ":")
	if idx <= len(sessionBlockLengthPrefix) {
		return "", 0, false
	}
	scope = key[len(sessionBlockLengthPrefix):idx]
	n, err := strconv.Atoi(key[idx+1:])
	if err != nil || n <= 0 {
		return "", 0, false
	}
	return scope, n, true
}

// PutSessionBlock stores only a one-way session hash and its expiry.
func (s *PG) PutSessionBlock(ctx context.Context, sessionHash string, until time.Time) error {
	if strings.HasPrefix(sessionHash, "scope:") {
		_, err := s.pool.Exec(ctx, `INSERT INTO gateway_session_blocks(session_hash,expires_at,updated_at) VALUES($1,$2,now()) ON CONFLICT(session_hash) DO UPDATE SET expires_at=greatest(gateway_session_blocks.expires_at,EXCLUDED.expires_at),updated_at=now()`, sessionHash, until)
		return err
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO gateway_session_blocks(session_hash,expires_at,updated_at)
		VALUES ($1,$2,now())
		ON CONFLICT (session_hash) DO UPDATE SET expires_at=CASE
			WHEN gateway_session_blocks.expires_at <= now() THEN EXCLUDED.expires_at
			ELSE gateway_session_blocks.expires_at
		END, updated_at=now()`, sessionHash, until)
	return err
}

// SessionBlockActive tests expiry atomically without racing concurrent renewal.
func (s *PG) SessionBlockActive(ctx context.Context, sessionHash string, now time.Time) (bool, error) {
	var active bool
	err := s.pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM gateway_session_blocks WHERE session_hash=$1 AND expires_at>$2)", sessionHash, now).Scan(&active)
	return active, err
}

// FindSessionBlock preserves candidate order while reading active blocks together.
func (s *PG) FindSessionBlock(ctx context.Context, keys []string, now time.Time) (string, error) {
	if len(keys) == 0 {
		return "", nil
	}
	rows, err := s.pool.Query(ctx, "SELECT session_hash FROM gateway_session_blocks WHERE session_hash=ANY($1) AND expires_at>$2", keys, now)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	active := make(map[string]bool, len(keys))
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return "", err
		}
		active[key] = true
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	for _, key := range keys {
		if active[key] {
			return key, nil
		}
	}
	return "", nil
}

// PutSessionBlockLengths records frozen transcript lengths per scope, extending
// existing expiries only when the new freeze outlives them.
func (s *PG) PutSessionBlockLengths(ctx context.Context, scope string, lengths []int, until time.Time) error {
	if scope == "" || !until.After(time.Now()) {
		return nil
	}
	for _, n := range normalizeSessionBlockLengths(lengths) {
		_, err := s.pool.Exec(ctx, `INSERT INTO gateway_session_blocks(session_hash,expires_at,updated_at) VALUES($1,$2,now()) ON CONFLICT(session_hash) DO UPDATE SET expires_at=greatest(gateway_session_blocks.expires_at,EXCLUDED.expires_at),updated_at=now()`, sessionBlockLengthKey(scope, n), until)
		if err != nil {
			return err
		}
	}
	return nil
}

// SessionBlockLengths returns active frozen transcript lengths for scope in ascending order.
func (s *PG) SessionBlockLengths(ctx context.Context, scope string, now time.Time) ([]int, error) {
	if scope == "" {
		return nil, nil
	}
	rows, err := s.pool.Query(ctx, "SELECT session_hash FROM gateway_session_blocks WHERE session_hash LIKE $1 AND expires_at>$2", sessionBlockLengthPrefix+scope+":%", now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var lengths []int
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		if parsedScope, n, ok := parseSessionBlockLengthKey(key); ok && parsedScope == scope {
			lengths = append(lengths, n)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return normalizeSessionBlockLengths(lengths), nil
}

// PutSessionBlockMeta ensures all session keys listed in meta are recorded in PG
// when running without Redis.
func (s *PG) PutSessionBlockMeta(ctx context.Context, meta SessionBlockMeta) error {
	if !meta.ExpiresAt.After(time.Now()) {
		return nil
	}
	keys := meta.Keys
	if len(keys) == 0 && meta.ID != "" {
		keys = []string{meta.ID}
	}
	for _, key := range keys {
		if err := s.PutSessionBlock(ctx, key, meta.ExpiresAt); err != nil {
			return err
		}
	}
	return nil
}

// ListSessionBlocks returns active PG-backed session blocks when Redis is not used.
func (s *PG) ListSessionBlocks(ctx context.Context) ([]gateway.SessionBlockRecord, error) {
	now := time.Now().UTC()
	rows, err := s.pool.Query(ctx, "SELECT session_hash, expires_at, updated_at FROM gateway_session_blocks WHERE expires_at > $1 ORDER BY updated_at DESC", now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []gateway.SessionBlockRecord{}
	for rows.Next() {
		var hash string
		var expiresAt, updatedAt time.Time
		if err := rows.Scan(&hash, &expiresAt, &updatedAt); err != nil {
			return nil, err
		}
		remaining := int64(math.Ceil(expiresAt.Sub(now).Seconds()))
		if remaining < 0 {
			remaining = 0
		}
		items = append(items, gateway.SessionBlockRecord{
			ID:                  hash,
			Scope:               sessionScopeLabel(hash),
			KeyPreview:          previewSessionKey(hash),
			BlockedAt:           updatedAt.UTC(),
			ExpiresAt:           expiresAt.UTC(),
			TTLRemainingSeconds: remaining,
			KeyCount:            1,
		})
	}
	return items, rows.Err()
}

// UnfreezeSessionBlock deletes a frozen session block from PostgreSQL.
func (s *PG) UnfreezeSessionBlock(ctx context.Context, id string) ([]string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, gateway.ErrNotFound
	}
	var deleted string
	err := s.pool.QueryRow(ctx, "DELETE FROM gateway_session_blocks WHERE session_hash=$1 RETURNING session_hash", id).Scan(&deleted)
	if err != nil {
		if strings.Contains(err.Error(), "no rows") {
			return nil, gateway.ErrNotFound
		}
		return nil, err
	}
	return []string{deleted}, nil
}

// UnfreezeSessionBlocksBatch deletes multiple PG-backed session blocks.
func (s *PG) UnfreezeSessionBlocksBatch(ctx context.Context, ids []string) (int, []string, error) {
	cleaned := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id != "" {
			cleaned = append(cleaned, id)
		}
	}
	if len(cleaned) == 0 {
		return 0, nil, nil
	}
	rows, err := s.pool.Query(ctx, "DELETE FROM gateway_session_blocks WHERE session_hash=ANY($1) RETURNING session_hash", cleaned)
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	var deleted []string
	for rows.Next() {
		var hash string
		if err := rows.Scan(&hash); err != nil {
			return 0, nil, err
		}
		deleted = append(deleted, hash)
	}
	return len(deleted), deleted, rows.Err()
}

// CountSessionBlocks returns the number of active PG-backed session blocks.
func (s *PG) CountSessionBlocks(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, "SELECT count(*) FROM gateway_session_blocks WHERE expires_at > now()").Scan(&n)
	return n, err
}
