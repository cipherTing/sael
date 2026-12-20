package store

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cipherTing/sael/gateway/internal/gateway"
)

const samplingChangedMsg = "sampling"

// KeySampleRate returns a credential's configured rate, defaulting to 100 percent.
func (s *PG) KeySampleRate(ctx context.Context, fingerprint string) (int, error) {
	if fingerprint == "" {
		return 100, nil
	}
	var rate int
	err := s.pool.QueryRow(ctx, "SELECT sample_rate FROM gateway_key_sampling WHERE fingerprint=$1", fingerprint).Scan(&rate)
	if errors.Is(err, pgx.ErrNoRows) {
		return 100, nil
	}
	return rate, err
}

func (s *PG) allKeySampleRates(ctx context.Context) (map[string]int, error) {
	rows, err := s.pool.Query(ctx, "SELECT fingerprint, sample_rate FROM gateway_key_sampling")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]int)
	for rows.Next() {
		var fp string
		var rate int
		if err := rows.Scan(&fp, &rate); err != nil {
			return nil, err
		}
		out[fp] = rate
	}
	return out, rows.Err()
}

// SetKeySampleRate updates a credential's review sampling percentage.
func (s *PG) SetKeySampleRate(ctx context.Context, fingerprint string, rate int) error {
	if rate < 0 || rate > 100 {
		return errors.New("sample rate must be between 0 and 100")
	}
	result, err := s.pool.Exec(ctx, "UPDATE gateway_key_sampling SET sample_rate=$2 WHERE fingerprint=$1", fingerprint, rate)
	if err != nil {
		return err
	}
	if result.RowsAffected() > 0 {
		return nil
	}
	var upstream string
	var nonce, ciphertext []byte
	err = s.pool.QueryRow(ctx, "SELECT upstream,nonce,ciphertext FROM gateway_credentials WHERE id=$1", fingerprint).Scan(&upstream, &nonce, &ciphertext)
	if errors.Is(err, pgx.ErrNoRows) {
		return gateway.ErrNotFound
	}
	if err != nil {
		return err
	}
	secret, err := openCredential(s.credentialCipher, fingerprint, nonce, ciphertext)
	if err != nil {
		return err
	}
	if gateway.CredentialFingerprint(upstream, secret) != fingerprint {
		return errors.New("stored credential identity mismatch")
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO gateway_key_sampling(fingerprint,upstream,masked_key,sample_rate)
VALUES($1,$2,$3,$4) ON CONFLICT(fingerprint) DO UPDATE SET sample_rate=EXCLUDED.sample_rate`, fingerprint, upstream, maskCredential(secret), rate)
	return err
}

// DeleteKeySampleRate resets a credential back to the default 100% sampling rate.
func (s *PG) DeleteKeySampleRate(ctx context.Context, fingerprint string) error {
	_, err := s.pool.Exec(ctx, "DELETE FROM gateway_key_sampling WHERE fingerprint=$1", strings.TrimSpace(fingerprint))
	return err
}

// SetKeySampleRateBatch updates sampling percentages for multiple trusted credentials
// inside one transaction, returning the number of credentials updated.
func (s *PG) SetKeySampleRateBatch(ctx context.Context, ids []string, rate int) (int, error) {
	if rate < 0 || rate > 100 {
		return 0, errors.New("sample rate must be between 0 and 100")
	}
	seen := make(map[string]struct{}, len(ids))
	unique := make([]string, 0, len(ids))
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}
	if len(unique) == 0 {
		return 0, nil
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	updatedSet := make(map[string]bool, len(unique))
	rows, err := tx.Query(ctx, "UPDATE gateway_key_sampling SET sample_rate=$2 WHERE fingerprint=ANY($1) RETURNING fingerprint", unique, rate)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var fp string
		if err := rows.Scan(&fp); err != nil {
			rows.Close()
			return 0, err
		}
		updatedSet[fp] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	missing := make([]string, 0, len(unique)-len(updatedSet))
	for _, id := range unique {
		if !updatedSet[id] {
			missing = append(missing, id)
		}
	}

	if len(missing) > 0 {
		type credRow struct {
			id, upstream string
			nonce, ct    []byte
		}
		crows, err := tx.Query(ctx, "SELECT id,upstream,nonce,ciphertext FROM gateway_credentials WHERE id=ANY($1)", missing)
		if err != nil {
			return 0, err
		}
		var toInsert []credRow
		for crows.Next() {
			var r credRow
			if err := crows.Scan(&r.id, &r.upstream, &r.nonce, &r.ct); err != nil {
				crows.Close()
				return 0, err
			}
			toInsert = append(toInsert, r)
		}
		if err := crows.Err(); err != nil {
			crows.Close()
			return 0, err
		}
		crows.Close()

		for _, r := range toInsert {
			secret, err := openCredential(s.credentialCipher, r.id, r.nonce, r.ct)
			if err != nil {
				return 0, err
			}
			if gateway.CredentialFingerprint(r.upstream, secret) != r.id {
				return 0, errors.New("stored credential identity mismatch")
			}
			if _, err := tx.Exec(ctx, `INSERT INTO gateway_key_sampling(fingerprint,upstream,masked_key,sample_rate)
VALUES($1,$2,$3,$4) ON CONFLICT(fingerprint) DO UPDATE SET sample_rate=EXCLUDED.sample_rate`, r.id, r.upstream, maskCredential(secret), rate); err != nil {
				return 0, err
			}
			updatedSet[r.id] = true
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(updatedSet), nil
}

// KeySampleRate serves sampling rates from an in-memory snapshot with zero PG
// queries on the hot path, refreshed via Redis Pub/Sub invalidation.
func (s *RedisStore) KeySampleRate(ctx context.Context, fingerprint string) (int, error) {
	if fingerprint == "" {
		return 100, nil
	}
	snap := s.sampleRates.Load()
	if snap == nil {
		if err := s.refreshSampleRates(ctx); err != nil {
			return s.PG.KeySampleRate(ctx, fingerprint)
		}
		snap = s.sampleRates.Load()
	}
	if snap != nil {
		if rate, ok := (*snap)[fingerprint]; ok {
			return rate, nil
		}
	}
	return 100, nil
}

func (s *RedisStore) refreshSampleRates(ctx context.Context) error {
	if s.PG == nil || s.PG.pool == nil {
		empty := map[string]int{}
		s.sampleRates.Store(&empty)
		return nil
	}
	s.sampleRatesMu.Lock()
	defer s.sampleRatesMu.Unlock()
	rates, err := s.PG.allKeySampleRates(ctx)
	if err != nil {
		return err
	}
	s.sampleRates.Store(&rates)
	return nil
}

func (s *RedisStore) publishSamplingChanged(ctx context.Context) {
	if s.redis == nil {
		return
	}
	if err := s.redis.Publish(ctx, configChannel, samplingChangedMsg).Err(); err != nil {
		slog.Warn("sampling invalidation publish failed; periodic refresh will retry", "error", err)
	}
}

// SetKeySampleRate updates PG, updates the local snapshot immediately, and publishes Pub/Sub invalidation.
func (s *RedisStore) SetKeySampleRate(ctx context.Context, fingerprint string, rate int) error {
	if err := s.PG.SetKeySampleRate(ctx, fingerprint, rate); err != nil {
		return err
	}
	s.updateSampleRateLocal(fingerprint, rate, false)
	s.publishSamplingChanged(ctx)
	return nil
}

// DeleteKeySampleRate removes a sampling override, updates the local snapshot, and publishes invalidation.
func (s *RedisStore) DeleteKeySampleRate(ctx context.Context, fingerprint string) error {
	if err := s.PG.DeleteKeySampleRate(ctx, fingerprint); err != nil {
		return err
	}
	s.updateSampleRateLocal(strings.TrimSpace(fingerprint), 100, true)
	s.publishSamplingChanged(ctx)
	return nil
}

// SetKeySampleRateBatch updates PG in batch, refreshes the local snapshot, and publishes invalidation.
func (s *RedisStore) SetKeySampleRateBatch(ctx context.Context, ids []string, rate int) (int, error) {
	updated, err := s.PG.SetKeySampleRateBatch(ctx, ids, rate)
	if err != nil {
		return 0, err
	}
	if err := s.refreshSampleRates(ctx); err != nil {
		slog.Warn("refresh key sample rates failed", "error", err)
	}
	s.publishSamplingChanged(ctx)
	return updated, nil
}

func (s *RedisStore) updateSampleRateLocal(fingerprint string, rate int, remove bool) {
	s.sampleRatesMu.Lock()
	defer s.sampleRatesMu.Unlock()
	prev := s.sampleRates.Load()
	next := make(map[string]int, 8)
	if prev != nil {
		next = make(map[string]int, len(*prev)+1)
		for k, v := range *prev {
			next[k] = v
		}
	}
	if remove {
		delete(next, fingerprint)
	} else {
		next[fingerprint] = rate
	}
	s.sampleRates.Store(&next)
}
