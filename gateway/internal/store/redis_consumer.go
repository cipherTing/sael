package store

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/cipherTing/sael/gateway/internal/gateway"
)

const consumeBlockTimeout = 2 * time.Second

func streamAfter(a, b string) bool {
	aa, bb := strings.SplitN(a, "-", 2), strings.SplitN(b, "-", 2)
	for i := 0; i < 2; i++ {
		x, _ := strconv.ParseUint(aa[i], 10, 64)
		y, _ := strconv.ParseUint(bb[i], 10, 64)
		if x != y {
			return x > y
		}
	}
	return false
}

func (s *PG) cursor(ctx context.Context) (string, error) {
	if _, err := s.pool.Exec(ctx, "INSERT INTO gateway_ingest_cursor(name,last_id) VALUES($1,'0-0') ON CONFLICT DO NOTHING", ingestStream); err != nil {
		return "", err
	}
	var id string
	err := s.pool.QueryRow(ctx, "SELECT last_id FROM gateway_ingest_cursor WHERE name=$1", ingestStream).Scan(&id)
	return id, err
}

func (s *PG) applyStream(ctx context.Context, messages []redis.XMessage) error {
	if _, err := s.cursor(ctx); err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var last string
	if err := tx.QueryRow(ctx, "SELECT last_id FROM gateway_ingest_cursor WHERE name=$1 FOR UPDATE", ingestStream).Scan(&last); err != nil {
		return err
	}
	a := newAggregate()
	var events []gateway.Event
	var reviewStats []gateway.ReviewAPIStat
	for _, m := range messages {
		if !streamAfter(m.ID, last) {
			continue
		}
		raw, ok := m.Values["data"].(string)
		if !ok {
			return errors.New("invalid telemetry batch")
		}
		var b ingestBatch
		if err := json.Unmarshal([]byte(raw), &b); err != nil {
			return err
		}
		for _, r := range b.Rows {
			a.merge(r)
		}
		events = append(events, b.Events...)
		reviewStats = append(reviewStats, b.ReviewStats...)
		last = m.ID
	}
	if err := writeAggregate(ctx, tx, a, events, reviewStats); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "UPDATE gateway_ingest_cursor SET last_id=$2 WHERE name=$1", ingestStream, last); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *RedisStore) cachedCursor(ctx context.Context) (string, error) {
	s.cursorMu.Lock()
	last := s.lastCursor
	s.cursorMu.Unlock()
	if last != "" {
		return last, nil
	}
	id, err := s.PG.cursor(ctx)
	if err != nil {
		return "", err
	}
	s.cursorMu.Lock()
	if s.lastCursor == "" || streamAfter(id, s.lastCursor) {
		s.lastCursor = id
	}
	last = s.lastCursor
	s.cursorMu.Unlock()
	return last, nil
}

func (s *RedisStore) advanceCursor(id string) {
	s.cursorMu.Lock()
	if s.lastCursor == "" || streamAfter(id, s.lastCursor) {
		s.lastCursor = id
	}
	s.cursorMu.Unlock()
}

func (s *RedisStore) resetCursor() {
	s.cursorMu.Lock()
	s.lastCursor = ""
	s.cursorMu.Unlock()
}

func (s *RedisStore) consume(ctx context.Context) (bool, error) {
	return s.consumeWithBlock(ctx, -1)
}

func (s *RedisStore) consumeWithBlock(ctx context.Context, block time.Duration) (bool, error) {
	last, err := s.cachedCursor(ctx)
	if err != nil {
		return false, err
	}
	streams, err := s.redis.XRead(ctx, &redis.XReadArgs{Streams: []string{ingestStream, last}, Count: 32, Block: block}).Result()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if len(streams) == 0 || len(streams[0].Messages) == 0 {
		return false, nil
	}
	messages := streams[0].Messages
	if err := s.applyStream(ctx, messages); err != nil {
		s.resetCursor()
		return false, err
	}
	// Never trim by length: an outage must retain all uncommitted aggregates and events.
	last = messages[len(messages)-1].ID
	s.advanceCursor(last)
	if err := s.redis.XTrimMinID(ctx, ingestStream, last).Err(); err != nil {
		return false, err
	}
	return true, nil
}

func (s *RedisStore) consumeLoop(ctx context.Context) {
	var replayed time.Time
	var nextAttempt, lastWarning, lastReplayWarning time.Time
	var retryDelay time.Duration
	for {
		if ctx.Err() != nil {
			return
		}
		s.spoolMu.Lock()
		spooling := s.spooling
		s.spoolMu.Unlock()
		if spooling && time.Since(replayed) >= time.Second || (!spooling && time.Since(replayed) >= 10*time.Second) {
			replayCtx, cancel := context.WithTimeout(ctx, time.Second)
			if err := s.replay(replayCtx); err != nil && ctx.Err() == nil && time.Since(lastReplayWarning) >= 30*time.Second {
				slog.Warn("Redis spool replay failed", "error", err)
				lastReplayWarning = time.Now()
			}
			cancel()
			replayed = time.Now()
		}

		if now := time.Now(); now.Before(nextAttempt) {
			timer := time.NewTimer(nextAttempt.Sub(now))
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}

		// Block up to 2s inside Redis XREAD when idle instead of polling PG every 100ms.
		block := consumeBlockTimeout
		if spooling {
			block = 250 * time.Millisecond
		}
		work, cancel := context.WithTimeout(ctx, block+3*time.Second)
		more, err := s.consumeWithBlock(work, block)
		if err == nil && more {
			// Drain bursts immediately without blocking while messages remain queued.
			for i := 0; i < 7; i++ {
				more, err = s.consumeWithBlock(work, -1)
				if err != nil || !more {
					break
				}
			}
		}
		cancel()

		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if time.Since(lastWarning) >= 30*time.Second {
				slog.Warn("telemetry persistence delayed", "error", err)
				lastWarning = time.Now()
			}
			retryDelay = min(5*time.Second, max(200*time.Millisecond, retryDelay*2))
			nextAttempt = time.Now().Add(retryDelay)
			continue
		}
		if retryDelay != 0 {
			slog.Info("telemetry persistence recovered")
			retryDelay, nextAttempt, lastWarning = 0, time.Time{}, time.Time{}
		}
	}
}
