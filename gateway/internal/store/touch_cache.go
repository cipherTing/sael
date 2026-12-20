package store

import (
	"sync"
	"time"
)

const (
	defaultTouchDebounce = 30 * time.Second
	maxTouchCacheEntries = 100_000
)

type touchEntry struct {
	touchedAt time.Time
	idle      time.Duration
}

// touchCache coalesces repetitive hot-path Redis activity touches per fingerprint.
type touchCache struct {
	mu       sync.RWMutex
	entries  map[string]touchEntry
	debounce time.Duration
}

func (c *touchCache) window(idle time.Duration) time.Duration {
	w := c.debounce
	if w <= 0 {
		w = defaultTouchDebounce
	}
	if idle <= 0 {
		return 0
	}
	// Never cache longer than a quarter of the configured idle TTL so short-TTL
	// configurations and tests observe expiry promptly.
	if quarter := idle / 4; quarter < w {
		w = quarter
	}
	return w
}

func (c *touchCache) fresh(key string, idle time.Duration, now time.Time) bool {
	w := c.window(idle)
	if w <= 0 {
		return false
	}
	c.mu.RLock()
	entry, ok := c.entries[key]
	c.mu.RUnlock()
	if !ok {
		return false
	}
	if entry.idle != idle {
		return false
	}
	return now.Sub(entry.touchedAt) < w
}

func (c *touchCache) mark(key string, idle time.Duration, now time.Time) {
	if key == "" || idle <= 0 {
		return
	}
	c.mu.Lock()
	if c.entries == nil {
		c.entries = make(map[string]touchEntry)
	}
	if len(c.entries) >= maxTouchCacheEntries {
		c.evictLocked(now)
	}
	if len(c.entries) >= maxTouchCacheEntries {
		clear(c.entries)
	}
	c.entries[key] = touchEntry{touchedAt: now, idle: idle}
	c.mu.Unlock()
}

func (c *touchCache) delete(keys ...string) {
	if len(keys) == 0 {
		return
	}
	c.mu.Lock()
	for _, k := range keys {
		delete(c.entries, k)
	}
	c.mu.Unlock()
}

func (c *touchCache) sweep(now time.Time) {
	c.mu.Lock()
	c.evictLocked(now)
	c.mu.Unlock()
}

func (c *touchCache) evictLocked(now time.Time) {
	for k, e := range c.entries {
		w := c.window(e.idle)
		if w <= 0 || now.Sub(e.touchedAt) >= w {
			delete(c.entries, k)
		}
	}
}
