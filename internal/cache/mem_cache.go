package cache

import (
	"sync"
	"sync/atomic"
	"time"
)

type memItem[V any] struct {
	v        V
	expireAt int64 // UnixNano; 0 means no expiration
}

func (it memItem[V]) expired(nowNano int64) bool {
	return it.expireAt > 0 && nowNano >= it.expireAt
}

type memShard[V any] struct {
	mu      sync.RWMutex
	entries map[string]memItem[V] // lazily allocated on first Set; nil when empty
	peak    int
}

type memCacheConfig struct {
	shards     int
	maxEntries int
}

// MemCacheOption configures a MemCache instance.
type MemCacheOption[V any] func(*memCacheConfig)

// WithShards sets the requested shard count (normalized to a power of two).
func WithShards[V any](shards int) MemCacheOption[V] {
	return func(cfg *memCacheConfig) {
		if shards > 0 {
			cfg.shards = normalizeShards(shards)
		}
	}
}

// WithMaxEntries bounds the total number of entries across all shards.
func WithMaxEntries[V any](maxEntries int) MemCacheOption[V] {
	return func(cfg *memCacheConfig) {
		cfg.maxEntries = maxEntries
	}
}

// MemSetOption configures a single MemCache.Set call.
type MemSetOption func() int64

// WithEx sets a relative expiration TTL on the stored item.
func WithEx[V any](d time.Duration) MemSetOption {
	return func() int64 {
		if d <= 0 {
			return -1
		}
		return time.Now().Add(d).UnixNano()
	}
}

// MemCache is a zero-idle-goroutine, lazily-allocated, power-of-two sharded
// in-memory TTL cache that automatically compacts empty/shrunk maps during idle GC.
type MemCache[V any] struct {
	shards       []memShard[V]
	shardMask    uint64
	maxEntries   atomic.Int64
	totalEntries atomic.Int64
	evictCursor  atomic.Uint64
}

// NewMemCache creates a sharded MemCache without spawning per-cache ticker
// goroutines or preallocating inner maps until keys are inserted.
func NewMemCache[V any](opts ...MemCacheOption[V]) *MemCache[V] {
	cfg := memCacheConfig{
		shards: defaultCacheShards(),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	shards := normalizeShards(cfg.shards)
	c := &MemCache[V]{
		shards:    make([]memShard[V], shards),
		shardMask: uint64(shards - 1),
	}
	if cfg.maxEntries > 0 {
		c.maxEntries.Store(int64(cfg.maxEntries))
	}
	registerManagedGC(c.GC, c.Len)
	return c
}

func (c *MemCache[V]) shardFor(k string) *memShard[V] {
	return &c.shards[hashKey(k)&c.shardMask]
}

// Len returns the approximate live entry count in O(1) without locking.
func (c *MemCache[V]) Len() int {
	n := int(c.totalEntries.Load())
	if n < 0 {
		return 0
	}
	return n
}

// SetMaxEntries updates the maximum entry capacity and evicts excess entries immediately.
func (c *MemCache[V]) SetMaxEntries(maxEntries int) {
	c.maxEntries.Store(int64(maxEntries))
	if maxEntries > 0 && c.totalEntries.Load() > int64(maxEntries) {
		c.enforceMaxEntries(int64(maxEntries))
	}
}

func (c *MemCache[V]) enforceMaxEntries(limit int64) {
	if limit <= 0 || c.totalEntries.Load() <= limit {
		return
	}
	nowNano := time.Now().UnixNano()
	nShards := uint64(len(c.shards))
	start := c.evictCursor.Add(1)
	// Pass 1: sweep expired entries across shards if needed.
	for i := range nShards {
		if c.totalEntries.Load() <= limit {
			return
		}
		s := &c.shards[(start+i)&c.shardMask]
		s.mu.Lock()
		removed := 0
		for k, it := range s.entries {
			if it.expired(nowNano) {
				delete(s.entries, k)
				removed++
			}
		}
		if removed > 0 {
			s.entries, s.peak = compactStringMap(s.entries, s.peak)
			c.totalEntries.Add(-int64(removed))
		}
		s.mu.Unlock()
	}
	// Pass 2: evict arbitrary entries round-robin across shards until within limit.
	for c.totalEntries.Load() > limit {
		evictedAny := false
		for i := range nShards {
			if c.totalEntries.Load() <= limit {
				return
			}
			s := &c.shards[(start+i)&c.shardMask]
			s.mu.Lock()
			for k := range s.entries {
				delete(s.entries, k)
				c.totalEntries.Add(-1)
				evictedAny = true
				break
			}
			if len(s.entries) == 0 {
				s.entries = nil
				s.peak = 0
			}
			s.mu.Unlock()
		}
		if !evictedAny {
			break
		}
	}
}

func (c *MemCache[V]) Set(k string, v V, opts ...MemSetOption) bool {
	var exp int64
	for _, opt := range opts {
		if opt != nil {
			exp = opt()
		}
	}
	if exp < 0 {
		c.Del(k)
		return true
	}
	s := c.shardFor(k)
	s.mu.Lock()
	if s.entries == nil {
		s.entries = make(map[string]memItem[V])
	}
	_, existed := s.entries[k]
	s.entries[k] = memItem[V]{v: v, expireAt: exp}
	if len(s.entries) > s.peak {
		s.peak = len(s.entries)
	}
	if !existed {
		c.totalEntries.Add(1)
	}
	s.mu.Unlock()

	if limit := c.maxEntries.Load(); limit > 0 && c.totalEntries.Load() > limit {
		c.enforceMaxEntries(limit)
	}
	NotifyActivity()
	return true
}

func (c *MemCache[V]) Get(k string) (V, bool) {
	var zero V
	if c.totalEntries.Load() <= 0 {
		return zero, false
	}
	s := c.shardFor(k)
	s.mu.RLock()
	it, ok := s.entries[k]
	s.mu.RUnlock()
	if !ok {
		return zero, false
	}
	if it.expireAt > 0 && time.Now().UnixNano() >= it.expireAt {
		s.mu.Lock()
		if cur, exists := s.entries[k]; exists && cur.expireAt == it.expireAt {
			delete(s.entries, k)
			if len(s.entries) == 0 {
				s.entries = nil
				s.peak = 0
			}
			c.totalEntries.Add(-1)
		}
		s.mu.Unlock()
		return zero, false
	}
	return it.v, true
}

func (c *MemCache[V]) GetDel(k string) (V, bool) {
	var zero V
	if c.totalEntries.Load() <= 0 {
		return zero, false
	}
	s := c.shardFor(k)
	s.mu.Lock()
	it, ok := s.entries[k]
	if ok {
		delete(s.entries, k)
		if len(s.entries) == 0 {
			s.entries = nil
			s.peak = 0
		}
		c.totalEntries.Add(-1)
	}
	s.mu.Unlock()
	if !ok || (it.expireAt > 0 && time.Now().UnixNano() >= it.expireAt) {
		return zero, false
	}
	return it.v, true
}

func (c *MemCache[V]) Del(keys ...string) int {
	if c.totalEntries.Load() <= 0 {
		return 0
	}
	nowNano := time.Now().UnixNano()
	removedLive := 0
	for _, k := range keys {
		s := c.shardFor(k)
		s.mu.Lock()
		if it, ok := s.entries[k]; ok {
			delete(s.entries, k)
			if len(s.entries) == 0 {
				s.entries = nil
				s.peak = 0
			}
			c.totalEntries.Add(-1)
			if !it.expired(nowNano) {
				removedLive++
			}
		}
		s.mu.Unlock()
	}
	return removedLive
}

func (c *MemCache[V]) Exists(keys ...string) bool {
	if c.totalEntries.Load() <= 0 {
		return len(keys) == 0
	}
	for _, k := range keys {
		if _, ok := c.Get(k); !ok {
			return false
		}
	}
	return true
}

func (c *MemCache[V]) Expire(k string, d time.Duration) bool {
	if d <= 0 {
		return c.Del(k) > 0
	}
	if c.totalEntries.Load() <= 0 {
		return false
	}
	nowNano := time.Now().UnixNano()
	newExp := nowNano + int64(d)
	s := c.shardFor(k)
	s.mu.Lock()
	defer s.mu.Unlock()
	it, ok := s.entries[k]
	if !ok {
		return false
	}
	if it.expired(nowNano) {
		delete(s.entries, k)
		if len(s.entries) == 0 {
			s.entries = nil
			s.peak = 0
		}
		c.totalEntries.Add(-1)
		return false
	}
	it.expireAt = newExp
	s.entries[k] = it
	return true
}

func (c *MemCache[V]) Clear() {
	if c.totalEntries.Load() <= 0 {
		return
	}
	var cleared int64
	for i := range c.shards {
		s := &c.shards[i]
		s.mu.Lock()
		cleared += int64(len(s.entries))
		s.entries = nil
		s.peak = 0
		s.mu.Unlock()
	}
	if cleared > 0 {
		c.totalEntries.Add(-cleared)
	}
}

// GC evicts expired entries across all shards and compacts empty/shrunk maps.
func (c *MemCache[V]) GC() (live, evicted int) {
	if c.totalEntries.Load() <= 0 {
		return 0, 0
	}
	nowNano := time.Now().UnixNano()
	for i := range c.shards {
		s := &c.shards[i]
		s.mu.Lock()
		if len(s.entries) == 0 {
			s.entries = nil
			s.peak = 0
			s.mu.Unlock()
			continue
		}
		shardEvicted := 0
		for k, it := range s.entries {
			if it.expired(nowNano) {
				delete(s.entries, k)
				shardEvicted++
			}
		}
		s.entries, s.peak = compactStringMap(s.entries, s.peak)
		shardLive := len(s.entries)
		s.mu.Unlock()

		if shardEvicted > 0 {
			c.totalEntries.Add(-int64(shardEvicted))
			evicted += shardEvicted
		}
		live += shardLive
	}
	return live, evicted
}
