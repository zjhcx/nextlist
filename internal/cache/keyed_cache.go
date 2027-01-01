package cache

import (
	"sync"
	"sync/atomic"
	"time"
)

type keyedEntry[T any] struct {
	data          T
	expiresAtNano int64
	exp           Expirable
	seq           uint64
}

func (e *keyedEntry[T]) expired(nowNano int64) bool {
	if e.exp != nil {
		return e.exp.Expired()
	}
	return nowNano > e.expiresAtNano
}

type keyedShard[T any] struct {
	mu       sync.RWMutex
	entries  map[string]keyedEntry[T]
	peak     int
	writeSeq uint64
}

type KeyedCache[T any] struct {
	shards       []keyedShard[T]
	shardMask    uint64
	ttl          time.Duration
	maxEntries   atomic.Int64
	totalEntries atomic.Int64
	evictCursor  atomic.Uint64
	version      atomic.Uint64
}

func NewKeyedCache[T any](ttl time.Duration) *KeyedCache[T] {
	n := defaultCacheShards()
	c := &KeyedCache[T]{
		shards:    make([]keyedShard[T], n),
		shardMask: uint64(n - 1),
		ttl:       ttl,
	}
	registerManagedGC(c.gcManaged, c.Len)
	return c
}

func (c *KeyedCache[T]) shardFor(key string) *keyedShard[T] {
	return &c.shards[hashKey(key)&c.shardMask]
}

// Version returns a monotonically increasing counter bumped on every cache mutation.
func (c *KeyedCache[T]) Version() uint64 {
	return c.version.Load()
}

// Len returns the number of cached entries in O(1).
func (c *KeyedCache[T]) Len() int {
	n := int(c.totalEntries.Load())
	if n < 0 {
		return 0
	}
	return n
}

// SetMaxEntries sets an upper bound on cached entries and trims excess immediately.
// Zero or negative disables the limit.
func (c *KeyedCache[T]) SetMaxEntries(maxEntries int) {
	c.maxEntries.Store(int64(maxEntries))
	if maxEntries > 0 && c.totalEntries.Load() > int64(maxEntries) {
		c.enforceLimit(int64(maxEntries))
	}
}

func (c *KeyedCache[T]) enforceLimit(limit int64) {
	if limit <= 0 || c.totalEntries.Load() <= limit {
		return
	}
	nowNano := time.Now().UnixNano()
	nShards := uint64(len(c.shards))
	start := c.evictCursor.Add(1)
	mutated := false
	for i := range nShards {
		if c.totalEntries.Load() <= limit {
			break
		}
		s := &c.shards[(start+i)&c.shardMask]
		s.mu.Lock()
		removed := 0
		for k, entry := range s.entries {
			if entry.expired(nowNano) {
				delete(s.entries, k)
				removed++
			}
		}
		if removed > 0 {
			s.entries, s.peak = compactStringMap(s.entries, s.peak)
			c.totalEntries.Add(-int64(removed))
			mutated = true
		}
		s.mu.Unlock()
	}

	for c.totalEntries.Load() > limit {
		evictedAny := false
		for i := range nShards {
			if c.totalEntries.Load() <= limit {
				break
			}
			s := &c.shards[(start+i)&c.shardMask]
			s.mu.Lock()
			for k := range s.entries {
				delete(s.entries, k)
				c.totalEntries.Add(-1)
				evictedAny = true
				mutated = true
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
	if mutated {
		c.version.Add(1)
	}
}

func (c *KeyedCache[T]) Set(key string, value T) {
	c.setInternal(key, value, time.Now().Add(c.ttl).UnixNano(), nil)
}

func (c *KeyedCache[T]) SetWithTTL(key string, value T, ttl time.Duration) {
	c.setInternal(key, value, time.Now().Add(ttl).UnixNano(), nil)
}

func (c *KeyedCache[T]) SetWithExpirable(key string, value T, exp Expirable) {
	if et, ok := exp.(ExpirationTime); ok {
		c.setInternal(key, value, time.Time(et).UnixNano(), nil)
		return
	}
	c.setInternal(key, value, 0, exp)
}

func (c *KeyedCache[T]) setInternal(key string, value T, expiresAtNano int64, exp Expirable) {
	s := c.shardFor(key)
	s.mu.Lock()
	if s.entries == nil {
		s.entries = make(map[string]keyedEntry[T])
	}
	s.writeSeq++
	_, existed := s.entries[key]
	s.entries[key] = keyedEntry[T]{
		data:          value,
		expiresAtNano: expiresAtNano,
		exp:           exp,
		seq:           s.writeSeq,
	}
	if len(s.entries) > s.peak {
		s.peak = len(s.entries)
	}
	if !existed {
		c.totalEntries.Add(1)
	}
	c.version.Add(1)
	s.mu.Unlock()

	if limit := c.maxEntries.Load(); limit > 0 && c.totalEntries.Load() > limit {
		c.enforceLimit(limit)
	}
	NotifyActivity()
}

func (c *KeyedCache[T]) Get(key string) (T, bool) {
	var zero T
	if c.totalEntries.Load() <= 0 {
		return zero, false
	}
	nowNano := time.Now().UnixNano()
	s := c.shardFor(key)
	s.mu.RLock()
	entry, exists := s.entries[key]
	if !exists {
		s.mu.RUnlock()
		return zero, false
	}
	expired := entry.expired(nowNano)
	s.mu.RUnlock()

	if !expired {
		return entry.data, true
	}

	s.mu.Lock()
	if cur, ok := s.entries[key]; ok && cur.seq == entry.seq {
		delete(s.entries, key)
		if len(s.entries) == 0 {
			s.entries = nil
			s.peak = 0
		}
		c.totalEntries.Add(-1)
		c.version.Add(1)
	}
	s.mu.Unlock()
	return zero, false
}

func (c *KeyedCache[T]) Delete(key string) {
	if c.totalEntries.Load() <= 0 {
		return
	}
	s := c.shardFor(key)
	s.mu.Lock()
	if _, ok := s.entries[key]; ok {
		delete(s.entries, key)
		if len(s.entries) == 0 {
			s.entries = nil
			s.peak = 0
		}
		c.totalEntries.Add(-1)
		c.version.Add(1)
	}
	s.mu.Unlock()
}

func (c *KeyedCache[T]) Pop(key string) (T, bool) {
	var zero T
	if c.totalEntries.Load() <= 0 {
		return zero, false
	}
	s := c.shardFor(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	if entry, exists := s.entries[key]; exists {
		delete(s.entries, key)
		if len(s.entries) == 0 {
			s.entries = nil
			s.peak = 0
		}
		c.totalEntries.Add(-1)
		c.version.Add(1)
		return entry.data, true
	}
	return zero, false
}

func (c *KeyedCache[T]) Clear() {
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
		c.version.Add(1)
	}
}

func (c *KeyedCache[T]) GC() {
	c.gcManaged()
}

func (c *KeyedCache[T]) gcManaged() (live, evicted int) {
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
		removed := 0
		for key, entry := range s.entries {
			if entry.expired(nowNano) {
				delete(s.entries, key)
				removed++
			}
		}
		s.entries, s.peak = compactStringMap(s.entries, s.peak)
		shardLive := len(s.entries)
		s.mu.Unlock()

		if removed > 0 {
			c.totalEntries.Add(-int64(removed))
			evicted += removed
		}
		live += shardLive
	}
	if evicted > 0 {
		c.version.Add(1)
	}
	return live, evicted
}
