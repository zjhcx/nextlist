package cache

import (
	"sync"
	"sync/atomic"
	"time"
)

type typedShard[T any] struct {
	mu       sync.RWMutex
	entries  map[string]map[string]keyedEntry[T]
	peak     int
	writeSeq uint64
}

type TypedCache[T any] struct {
	shards       []typedShard[T]
	shardMask    uint64
	ttl          time.Duration
	maxEntries   atomic.Int64
	totalEntries atomic.Int64
	evictCursor  atomic.Uint64
}

func NewTypedCache[T any](ttl time.Duration) *TypedCache[T] {
	n := defaultCacheShards()
	c := &TypedCache[T]{
		shards:    make([]typedShard[T], n),
		shardMask: uint64(n - 1),
		ttl:       ttl,
	}
	registerManagedGC(c.gcManaged, c.Len)
	return c
}

func (c *TypedCache[T]) shardFor(key string) *typedShard[T] {
	return &c.shards[hashKey(key)&c.shardMask]
}

// Len returns the total number of sub-entries in O(1).
func (c *TypedCache[T]) Len() int {
	n := int(c.totalEntries.Load())
	if n < 0 {
		return 0
	}
	return n
}

func (c *TypedCache[T]) OuterLen() int {
	total := 0
	for i := range c.shards {
		s := &c.shards[i]
		s.mu.RLock()
		total += len(s.entries)
		s.mu.RUnlock()
	}
	return total
}

// SetMaxEntries sets an upper bound on total cached sub-entries and trims excess immediately.
// Zero or negative disables the limit.
func (c *TypedCache[T]) SetMaxEntries(maxEntries int) {
	c.maxEntries.Store(int64(maxEntries))
	if maxEntries > 0 && c.totalEntries.Load() > int64(maxEntries) {
		c.enforceLimit(int64(maxEntries))
	}
}

func (c *TypedCache[T]) enforceLimit(limit int64) {
	if limit <= 0 || c.totalEntries.Load() <= limit {
		return
	}
	nowNano := time.Now().UnixNano()
	nShards := uint64(len(c.shards))
	start := c.evictCursor.Add(1)
	for i := range nShards {
		if c.totalEntries.Load() <= limit {
			return
		}
		s := &c.shards[(start+i)&c.shardMask]
		s.mu.Lock()
		removed := 0
		for tk, entries := range s.entries {
			for k, entry := range entries {
				if entry.expired(nowNano) {
					delete(entries, k)
					removed++
				}
			}
			if len(entries) == 0 {
				delete(s.entries, tk)
			}
		}
		if removed > 0 {
			s.entries, s.peak = compactStringMap(s.entries, s.peak)
			c.totalEntries.Add(-int64(removed))
		}
		s.mu.Unlock()
	}

	for c.totalEntries.Load() > limit {
		evictedAny := false
		for i := range nShards {
			if c.totalEntries.Load() <= limit {
				return
			}
			s := &c.shards[(start+i)&c.shardMask]
			s.mu.Lock()
			for tk, entries := range s.entries {
				for k := range entries {
					delete(entries, k)
					c.totalEntries.Add(-1)
					evictedAny = true
					break
				}
				if len(entries) == 0 {
					delete(s.entries, tk)
				}
				if evictedAny {
					break
				}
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

func (c *TypedCache[T]) SetType(key, typeKey string, value T) {
	c.setTypeInternal(key, typeKey, value, time.Now().Add(c.ttl).UnixNano(), nil)
}

func (c *TypedCache[T]) SetTypeWithTTL(key, typeKey string, value T, ttl time.Duration) {
	c.setTypeInternal(key, typeKey, value, time.Now().Add(ttl).UnixNano(), nil)
}

func (c *TypedCache[T]) SetTypeWithExpirable(key, typeKey string, value T, exp Expirable) {
	if et, ok := exp.(ExpirationTime); ok {
		c.setTypeInternal(key, typeKey, value, time.Time(et).UnixNano(), nil)
		return
	}
	c.setTypeInternal(key, typeKey, value, 0, exp)
}

func (c *TypedCache[T]) setTypeInternal(key, typeKey string, value T, expiresAtNano int64, exp Expirable) {
	s := c.shardFor(key)
	s.mu.Lock()
	if s.entries == nil {
		s.entries = make(map[string]map[string]keyedEntry[T])
	}
	sub, exists := s.entries[key]
	if !exists {
		sub = make(map[string]keyedEntry[T], 1)
		s.entries[key] = sub
		if len(s.entries) > s.peak {
			s.peak = len(s.entries)
		}
	}
	s.writeSeq++
	_, existed := sub[typeKey]
	sub[typeKey] = keyedEntry[T]{
		data:          value,
		expiresAtNano: expiresAtNano,
		exp:           exp,
		seq:           s.writeSeq,
	}
	if !existed {
		c.totalEntries.Add(1)
	}
	s.mu.Unlock()

	if limit := c.maxEntries.Load(); limit > 0 && c.totalEntries.Load() > limit {
		c.enforceLimit(limit)
	}
	NotifyActivity()
}

func (c *TypedCache[T]) GetType(key, typeKey string) (T, bool) {
	var zero T
	if c.totalEntries.Load() <= 0 {
		return zero, false
	}
	nowNano := time.Now().UnixNano()
	s := c.shardFor(key)
	s.mu.RLock()
	sub, exists := s.entries[key]
	if !exists {
		s.mu.RUnlock()
		return zero, false
	}
	entry, exists := sub[typeKey]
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
	if cur, ok := s.entries[key]; ok {
		if curEntry, has := cur[typeKey]; has && curEntry.seq == entry.seq {
			delete(cur, typeKey)
			if len(cur) == 0 {
				delete(s.entries, key)
				if len(s.entries) == 0 {
					s.entries = nil
					s.peak = 0
				}
			}
			c.totalEntries.Add(-1)
		}
	}
	s.mu.Unlock()
	return zero, false
}

func (c *TypedCache[T]) DeleteKey(key string) {
	if c.totalEntries.Load() <= 0 {
		return
	}
	s := c.shardFor(key)
	s.mu.Lock()
	if entries, ok := s.entries[key]; ok {
		removed := len(entries)
		delete(s.entries, key)
		if len(s.entries) == 0 {
			s.entries = nil
			s.peak = 0
		}
		c.totalEntries.Add(-int64(removed))
	}
	s.mu.Unlock()
}

func (c *TypedCache[T]) Clear() {
	if c.totalEntries.Load() <= 0 {
		return
	}
	for i := range c.shards {
		s := &c.shards[i]
		s.mu.Lock()
		s.entries = nil
		s.peak = 0
		s.mu.Unlock()
	}
	c.totalEntries.Store(0)
}

func (c *TypedCache[T]) GC() {
	c.gcManaged()
}

func (c *TypedCache[T]) gcManaged() (live, evicted int) {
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
		shardLive := 0
		for tk, entries := range s.entries {
			for k, entry := range entries {
				if entry.expired(nowNano) {
					delete(entries, k)
					removed++
				}
			}
			if len(entries) == 0 {
				delete(s.entries, tk)
			} else {
				shardLive += len(entries)
			}
		}
		s.entries, s.peak = compactStringMap(s.entries, s.peak)
		s.mu.Unlock()

		if removed > 0 {
			c.totalEntries.Add(-int64(removed))
			evicted += removed
		}
		live += shardLive
	}
	return live, evicted
}
