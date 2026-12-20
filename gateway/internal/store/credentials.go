package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/cipherTing/sael/gateway/internal/gateway"
)

// TrustedCredentialQuery extends gateway.TrustedCredentialFilter with sampling
// category filtering and sorting without decrypting excluded rows.
type TrustedCredentialQuery = gateway.TrustedCredentialQuery

func newCredentialCipher(key string) (cipher.AEAD, error) {
	raw, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(raw) != 32 {
		return nil, errors.New("CREDENTIAL_ENCRYPTION_KEY 必须是 Base64 编码的 32 字节密钥")
	}
	block, err := aes.NewCipher(raw)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func sealCredential(c cipher.AEAD, id, raw string) (nonce, sealed []byte, err error) {
	nonce = make([]byte, c.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, nil, err
	}
	return nonce, c.Seal(nil, nonce, []byte(raw), []byte(id)), nil
}

func openCredential(c cipher.AEAD, id string, nonce, sealed []byte) (string, error) {
	if c == nil || len(nonce) != c.NonceSize() {
		return "", errors.New("凭据加密配置或密文无效")
	}
	raw, err := c.Open(nil, nonce, sealed, []byte(id))
	if err != nil {
		return "", errors.New("凭据解密失败，请检查主密钥")
	}
	return string(raw), nil
}

func maskCredential(raw string) string {
	r := []rune(raw)
	hidden := (len(r) + 1) / 2
	left := (len(r) - hidden) / 2
	return string(r[:left]) + strings.Repeat("*", min(hidden, 6)) + string(r[left+hidden:])
}

// InitCredentials verifies the persistent key before accepting any requests.
func (s *PG) InitCredentials(ctx context.Context, key string) error {
	c, err := newCredentialCipher(key)
	if err != nil {
		return err
	}
	nonce, sealed, err := sealCredential(c, "master-key", "sael-credentials-v1")
	if err != nil {
		return err
	}
	if _, err = s.pool.Exec(ctx, "INSERT INTO gateway_credential_key(id,nonce,ciphertext) VALUES(1,$1,$2) ON CONFLICT DO NOTHING", nonce, sealed); err != nil {
		return err
	}
	if err := s.pool.QueryRow(ctx, "SELECT nonce,ciphertext FROM gateway_credential_key WHERE id=1").Scan(&nonce, &sealed); err != nil {
		return err
	}
	if _, err = openCredential(c, "master-key", nonce, sealed); err != nil {
		return err
	}
	s.credentialCipher = c
	return nil
}

func (s *PG) saveCredential(ctx context.Context, id, target, raw string) error {
	if s.credentialCipher == nil {
		return errors.New("凭据加密未初始化")
	}
	nonce, sealed, err := sealCredential(s.credentialCipher, id, raw)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, "INSERT INTO gateway_credentials(id,upstream,nonce,ciphertext) VALUES($1,$2,$3,$4) ON CONFLICT(id) DO UPDATE SET retained_at=now()", id, target, nonce, sealed)
	return err
}

// CaptureCredential performs one DB insert per newly verified credential and
// coalesces repeat Redis GETEX marker refreshes in memory over a 30s window.
func (s *RedisStore) CaptureCredential(ctx context.Context, id, target, raw string, idle time.Duration) error {
	if id == "" || raw == "" {
		return nil
	}
	now := time.Now()
	if s.credTouch.fresh(id, idle, now) {
		return nil
	}
	marker := "sael:credential:" + id
	if _, err := s.redis.GetEx(ctx, marker, idle).Result(); err == nil {
		s.credTouch.mark(id, idle, now)
		return nil
	} else if !errors.Is(err, redis.Nil) {
		return err
	}
	_, err, _ := s.credentialWrites.Do(id, func() (any, error) {
		if err := s.saveCredential(ctx, id, target, raw); err != nil {
			return nil, err
		}
		if err := s.redis.Set(ctx, marker, "1", idle).Err(); err != nil {
			return nil, err
		}
		s.credTouch.mark(id, idle, time.Now())
		return nil, nil
	})
	return err
}

// RegisterCredential persists every new proof of validity, including revalidation
// after expiry. An old Redis marker cannot substitute for this durable write.
func (s *RedisStore) RegisterCredential(ctx context.Context, id, target, raw string, idle time.Duration) error {
	if err := s.saveCredential(ctx, id, target, raw); err != nil {
		return err
	}
	if err := s.redis.Set(ctx, "sael:credential:"+id, "1", idle).Err(); err != nil {
		return err
	}
	s.credTouch.mark(id, idle, time.Now())
	return nil
}

func (s *PG) hydrateCredentials(ctx context.Context, events []gateway.Event) error {
	seen := make(map[string]struct{})
	ids := []string{}
	for _, e := range events {
		if e.CredentialID != "" {
			if _, ok := seen[e.CredentialID]; !ok {
				seen[e.CredentialID] = struct{}{}
				ids = append(ids, e.CredentialID)
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := s.pool.Query(ctx, "SELECT id,nonce,ciphertext FROM gateway_credentials WHERE id=ANY($1)", ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	masks := map[string]string{}
	for rows.Next() {
		var id string
		var nonce, sealed []byte
		if err := rows.Scan(&id, &nonce, &sealed); err != nil {
			return err
		}
		raw, err := openCredential(s.credentialCipher, id, nonce, sealed)
		if err != nil {
			return err
		}
		masks[id] = maskCredential(raw)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	applyCredentialMasks(events, masks)
	return nil
}

func applyCredentialMasks(events []gateway.Event, masks map[string]string) {
	for i := range events {
		if events[i].CredentialID != "" {
			events[i].MaskedKey = masks[events[i].CredentialID]
		}
	}
}

// SetCredentialNote changes only the administrative note of an existing credential.
func (s *PG) SetCredentialNote(ctx context.Context, id, note string) error {
	result, err := s.pool.Exec(ctx, "UPDATE gateway_credentials SET note=$2 WHERE id=$1", id, postgresText(note))
	if err != nil {
		return err
	}
	if result.RowsAffected() == 0 {
		return gateway.ErrNotFound
	}
	return nil
}

func matchesSampleFilter(rate int, sampleFilter string) bool {
	switch sampleFilter {
	case "", "all":
		return true
	case "exempt":
		return rate == 0
	case "partial":
		return rate > 0 && rate < 100
	case "full":
		return rate == 100
	default:
		return true
	}
}

// TrustedCredentials lists active trust with decrypted, masked credential metadata.
func (s *RedisStore) TrustedCredentials(ctx context.Context, idle time.Duration, filter gateway.TrustedCredentialFilter) (gateway.TrustedCredentials, error) {
	return s.TrustedCredentialsQuery(ctx, idle, TrustedCredentialQuery{TrustedCredentialFilter: filter})
}

// TrustedCredentialsQuery lists active trusted credentials supporting exact
// credential_id lookup (O(1) via Redis ZSCORE), sample_filter
// ("all"|"exempt"|"partial"|"full"), and sort ("last_seen"|"sample_rate"), avoiding
// unnecessary AES-GCM decryption for excluded or off-page rows.
func (s *RedisStore) TrustedCredentialsQuery(ctx context.Context, idle time.Duration, q TrustedCredentialQuery) (gateway.TrustedCredentials, error) {
	out := gateway.TrustedCredentials{Items: []gateway.TrustedCredential{}}
	q.CredentialID = strings.TrimSpace(q.CredentialID)
	q.KeyPrefix = strings.TrimSpace(q.KeyPrefix)
	q.Note = strings.ToLower(strings.TrimSpace(q.Note))
	q.SampleFilter = strings.ToLower(strings.TrimSpace(q.SampleFilter))
	if q.SampleFilter == "" {
		q.SampleFilter = "all"
	}
	q.Sort = strings.ToLower(strings.TrimSpace(q.Sort))
	if q.Sort == "" {
		q.Sort = "last_seen"
	}
	q.Offset = max(0, q.Offset)
	if q.Limit < 1 || q.Limit > 100 {
		q.Limit = 50
	}
	if err := s.PruneTrustedKeys(ctx, idle); err != nil {
		return out, err
	}

	var entries []redis.Z
	if q.CredentialID != "" {
		// Exact credential_id O(1) lookup via ZSCORE — avoids O(N) scan and key_prefix truncation traps.
		score, err := s.redis.ZScore(ctx, trustedKeys, q.CredentialID).Result()
		if errors.Is(err, redis.Nil) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		entries = []redis.Z{{Score: score, Member: q.CredentialID}}
		if q.KeyPrefix == "" && q.Note == "" && q.SampleFilter == "all" {
			out.Total = 1
			if q.Offset > 0 {
				return out, nil
			}
			values, err := s.loadAndDecryptCredentials(ctx, entries, "", "", "all")
			if err != nil {
				return out, err
			}
			value, ok := values[q.CredentialID]
			if !ok {
				value = gateway.TrustedCredential{ID: q.CredentialID, SampleRate: 100}
			}
			value.LastSeenAt = time.UnixMilli(int64(score)).UTC()
			out.Items = append(out.Items, value)
			return out, nil
		}
	} else {
		// Fast path: unfiltered + last_seen order -> only fetch & decrypt the exact page.
		if q.KeyPrefix == "" && q.Note == "" && q.SampleFilter == "all" && q.Sort == "last_seen" {
			total, err := s.redis.ZCard(ctx, trustedKeys).Result()
			if err != nil {
				return out, err
			}
			out.Total = total
			if total == 0 || int64(q.Offset) >= total {
				return out, nil
			}
			pageEntries, err := s.redis.ZRevRangeWithScores(ctx, trustedKeys, int64(q.Offset), int64(q.Offset+q.Limit-1)).Result()
			if err != nil {
				return out, err
			}
			values, err := s.loadAndDecryptCredentials(ctx, pageEntries, "", "", "all")
			if err != nil {
				return out, err
			}
			for _, entry := range pageEntries {
				id := entry.Member.(string)
				value, ok := values[id]
				if !ok {
					value = gateway.TrustedCredential{ID: id, SampleRate: 100}
				}
				value.LastSeenAt = time.UnixMilli(int64(entry.Score)).UTC()
				out.Items = append(out.Items, value)
			}
			return out, nil
		}

		// Fetch all active entries from Redis once for filtering/sorting.
		var err error
		entries, err = s.redis.ZRevRangeWithScores(ctx, trustedKeys, 0, -1).Result()
		if err != nil {
			return out, err
		}
		if len(entries) == 0 {
			return out, nil
		}
	}

	// Metadata-only path: KeyPrefix == "" allows filtering & sorting WITHOUT decrypting
	// anything except the final <= Limit page items.
	if q.KeyPrefix == "" {
		type candidate struct {
			entry      redis.Z
			id         string
			sampleRate int
		}
		matched := make([]candidate, 0, min(len(entries), 128))
		const metaBatch = 512
		for begin := 0; begin < len(entries); begin += metaBatch {
			chunk := entries[begin:min(begin+metaBatch, len(entries))]
			metaMap, err := s.trustedCredentialMeta(ctx, chunk)
			if err != nil {
				return out, err
			}
			for _, entry := range chunk {
				id := entry.Member.(string)
				meta, ok := metaMap[id]
				if !ok {
					meta = credMeta{sampleRate: 100}
				}
				if q.Note != "" && (!meta.hasCred || !strings.Contains(strings.ToLower(meta.note), q.Note)) {
					continue
				}
				if !matchesSampleFilter(meta.sampleRate, q.SampleFilter) {
					continue
				}
				matched = append(matched, candidate{entry: entry, id: id, sampleRate: meta.sampleRate})
			}
		}
		if q.Sort == "sample_rate" {
			slices.SortFunc(matched, func(a, b candidate) int {
				if a.sampleRate != b.sampleRate {
					return a.sampleRate - b.sampleRate
				}
				if a.entry.Score != b.entry.Score {
					if b.entry.Score > a.entry.Score {
						return 1
					}
					return -1
				}
				return strings.Compare(a.id, b.id)
			})
		}
		out.Total = int64(len(matched))
		if q.Offset >= len(matched) {
			return out, nil
		}
		page := matched[q.Offset:min(q.Offset+q.Limit, len(matched))]
		pageEntries := make([]redis.Z, len(page))
		for i, c := range page {
			pageEntries[i] = c.entry
		}
		values, err := s.loadAndDecryptCredentials(ctx, pageEntries, "", "", "all")
		if err != nil {
			return out, err
		}
		for _, c := range page {
			value, ok := values[c.id]
			if !ok {
				value = gateway.TrustedCredential{ID: c.id, SampleRate: c.sampleRate}
			}
			value.LastSeenAt = time.UnixMilli(int64(c.entry.Score)).UTC()
			out.Items = append(out.Items, value)
		}
		return out, nil
	}

	// Prefix path: filter by Note & SampleFilter BEFORE decrypting each batch.
	const batchSize = 128
	var allMatched []gateway.TrustedCredential
	for begin := 0; begin < len(entries); begin += batchSize {
		batch := entries[begin:min(begin+batchSize, len(entries))]
		values, err := s.loadAndDecryptCredentials(ctx, batch, q.KeyPrefix, q.Note, q.SampleFilter)
		if err != nil {
			return out, err
		}
		for _, entry := range batch {
			id := entry.Member.(string)
			value, ok := values[id]
			if !ok {
				continue
			}
			value.LastSeenAt = time.UnixMilli(int64(entry.Score)).UTC()
			if q.Sort == "sample_rate" {
				allMatched = append(allMatched, value)
				continue
			}
			out.Total++
			if out.Total <= int64(q.Offset) || len(out.Items) == q.Limit {
				continue
			}
			out.Items = append(out.Items, value)
		}
	}
	if q.Sort == "sample_rate" {
		slices.SortFunc(allMatched, func(a, b gateway.TrustedCredential) int {
			if a.SampleRate != b.SampleRate {
				return a.SampleRate - b.SampleRate
			}
			if b.LastSeenAt.After(a.LastSeenAt) {
				return 1
			}
			if a.LastSeenAt.After(b.LastSeenAt) {
				return -1
			}
			return strings.Compare(a.ID, b.ID)
		})
		out.Total = int64(len(allMatched))
		if q.Offset < len(allMatched) {
			out.Items = allMatched[q.Offset:min(q.Offset+q.Limit, len(allMatched))]
		}
	}
	return out, nil
}

type credMeta struct {
	hasCred    bool
	sampleRate int
	note       string
}

func (s *RedisStore) trustedCredentialMeta(ctx context.Context, entries []redis.Z) (map[string]credMeta, error) {
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		ids = append(ids, entry.Member.(string))
	}
	rows, err := s.pool.Query(ctx, `SELECT u.id, (c.id IS NOT NULL), coalesce(k.sample_rate, 100), coalesce(c.note, '')
FROM unnest($1::text[]) AS u(id)
LEFT JOIN gateway_credentials c ON c.id = u.id
LEFT JOIN gateway_key_sampling k ON k.fingerprint = u.id`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]credMeta, len(entries))
	for rows.Next() {
		var id string
		var m credMeta
		if err := rows.Scan(&id, &m.hasCred, &m.sampleRate, &m.note); err != nil {
			return nil, err
		}
		out[id] = m
	}
	return out, rows.Err()
}

func (s *RedisStore) loadAndDecryptCredentials(ctx context.Context, entries []redis.Z, keyPrefix, noteLower, sampleFilter string) (map[string]gateway.TrustedCredential, error) {
	ids := make([]string, 0, len(entries))
	for _, entry := range entries {
		ids = append(ids, entry.Member.(string))
	}
	rows, err := s.pool.Query(ctx, `SELECT c.id,c.upstream,c.nonce,c.ciphertext,c.first_seen_at,coalesce(k.sample_rate,100),c.note
FROM gateway_credentials c LEFT JOIN gateway_key_sampling k ON k.fingerprint=c.id
WHERE c.id=ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := make(map[string]gateway.TrustedCredential, len(entries))
	for rows.Next() {
		var value gateway.TrustedCredential
		var nonce, sealed []byte
		if err := rows.Scan(&value.ID, &value.Upstream, &nonce, &sealed, &value.FirstSeenAt, &value.SampleRate, &value.Note); err != nil {
			return nil, err
		}
		if noteLower != "" && !strings.Contains(strings.ToLower(value.Note), noteLower) {
			continue
		}
		if !matchesSampleFilter(value.SampleRate, sampleFilter) {
			continue
		}
		raw, err := openCredential(s.credentialCipher, value.ID, nonce, sealed)
		if err != nil {
			return nil, err
		}
		if keyPrefix != "" && !strings.HasPrefix(raw, keyPrefix) {
			continue
		}
		value.MaskedKey = maskCredential(raw)
		values[value.ID] = value
	}
	return values, rows.Err()
}

// PruneCredentials removes untrusted credentials without retained audit references.
func (s *RedisStore) PruneCredentials(ctx context.Context) error {
	// Retain credentials while accepted telemetry is still awaiting persistence.
	if len(s.queue) > 0 {
		return nil
	}
	last, err := s.cursor(ctx)
	if err != nil {
		return err
	}
	pending, err := s.redis.XRangeN(ctx, ingestStream, "("+last, "+", 1).Result()
	if err != nil || len(pending) > 0 {
		return err
	}
	s.spoolMu.Lock()
	spooling := s.spooling
	s.spoolMu.Unlock()
	if spooling {
		return nil
	}
	ids, err := s.redis.ZRange(ctx, trustedKeys, 0, -1).Result()
	if err != nil {
		return err
	}
	rows, err := s.pool.Query(ctx, `DELETE FROM gateway_credentials c WHERE retained_at < now()-interval '1 day' AND NOT(id=ANY($1::text[])) AND NOT EXISTS(SELECT 1 FROM audit_events e WHERE e.risk_credential_id=c.id) RETURNING id`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	markers := []string{}
	evicted := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		markers = append(markers, "sael:credential:"+id)
		evicted = append(evicted, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	if len(evicted) > 0 {
		s.credTouch.delete(evicted...)
		s.trustedTouch.delete(evicted...)
	}
	if len(markers) > 0 {
		return s.redis.Del(ctx, markers...).Err()
	}
	return nil
}
