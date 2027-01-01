package cache

import (
	"sync"
	"time"
)

type TypedCache[T any] struct {
	entries      map[string]map[string]*CacheEntry[T]
	mu           sync.RWMutex
	ttl          time.Duration
	maxEntries   int
	totalEntries int
}

func NewTypedCache[T any](ttl time.Duration) *TypedCache[T] {
	c := &TypedCache[T]{
		entries: make(map[string]map[string]*CacheEntry[T]),
		ttl:     ttl,
	}
	registerGC(c.GC)
	return c
}

// SetMaxEntries sets an upper bound on total cached sub-entries and trims excess immediately.
// Zero or negative disables the limit.
func (c *TypedCache[T]) SetMaxEntries(maxEntries int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.maxEntries = maxEntries
	if maxEntries > 0 && c.totalEntries > maxEntries {
		c.evictExpiredLocked()
		for tk, entries := range c.entries {
			if c.totalEntries <= maxEntries {
				break
			}
			c.totalEntries -= len(entries)
			delete(c.entries, tk)
		}
	}
}

func (c *TypedCache[T]) evictExpiredLocked() {
	for tk, entries := range c.entries {
		for key, entry := range entries {
			if entry.Expired() {
				delete(entries, key)
				c.totalEntries--
			}
		}
		if len(entries) == 0 {
			delete(c.entries, tk)
		}
	}
}

func (c *TypedCache[T]) ensureCapacityLocked(key, typeKey string) {
	if c.maxEntries <= 0 {
		return
	}
	if entries, ok := c.entries[key]; ok {
		if _, exists := entries[typeKey]; exists {
			return
		}
	}
	if c.totalEntries < c.maxEntries {
		return
	}
	c.evictExpiredLocked()
	for c.totalEntries >= c.maxEntries {
		evicted := false
		for tk, entries := range c.entries {
			for k := range entries {
				delete(entries, k)
				c.totalEntries--
				evicted = true
				break
			}
			if len(entries) == 0 {
				delete(c.entries, tk)
			}
			if evicted {
				break
			}
		}
		if !evicted {
			break
		}
	}
}

func (c *TypedCache[T]) SetType(key, typeKey string, value T) {
	c.SetTypeWithExpirable(key, typeKey, value, ExpirationTime(time.Now().Add(c.ttl)))
}

func (c *TypedCache[T]) SetTypeWithTTL(key, typeKey string, value T, ttl time.Duration) {
	c.SetTypeWithExpirable(key, typeKey, value, ExpirationTime(time.Now().Add(ttl)))
}

func (c *TypedCache[T]) SetTypeWithExpirable(key, typeKey string, value T, exp Expirable) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ensureCapacityLocked(key, typeKey)
	cache, exists := c.entries[key]
	if !exists {
		cache = make(map[string]*CacheEntry[T])
		c.entries[key] = cache
	}
	if _, existed := cache[typeKey]; !existed {
		c.totalEntries++
	}
	cache[typeKey] = &CacheEntry[T]{
		data:      value,
		Expirable: exp,
	}
}

func (c *TypedCache[T]) GetType(key, typeKey string) (T, bool) {
	c.mu.RLock()
	cache, exists := c.entries[key]
	if !exists {
		c.mu.RUnlock()
		return *new(T), false
	}
	entry, exists := cache[typeKey]
	if !exists {
		c.mu.RUnlock()
		return *new(T), false
	}
	expired := entry.Expired()
	c.mu.RUnlock()

	if !expired {
		return entry.data, true
	}

	c.mu.Lock()
	if cur, ok := c.entries[key]; ok && cur[typeKey] == entry {
		delete(cur, typeKey)
		c.totalEntries--
		if len(cur) == 0 {
			delete(c.entries, key)
		}
		c.mu.Unlock()
		return *new(T), false
	}
	c.mu.Unlock()
	return *new(T), false
}

func (c *TypedCache[T]) DeleteKey(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entries, ok := c.entries[key]; ok {
		c.totalEntries -= len(entries)
		delete(c.entries, key)
	}
}

func (c *TypedCache[T]) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = make(map[string]map[string]*CacheEntry[T])
	c.totalEntries = 0
}

func (c *TypedCache[T]) GC() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.evictExpiredLocked()
}
