package store

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cipherTing/sael/gateway/internal/gateway"
)

const sessionBlockLengthPrefix = "len:"

var _ gateway.SessionBlockLengthStore = (*PG)(nil)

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
