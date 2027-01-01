package cache

import (
	"fmt"
	"testing"
	"time"
)

func TestSWRCacheMaxEntriesAndEviction(t *testing.T) {
	now := time.Now()
	c := NewSWRCache[int](SWROptions{
		TTL:        10 * time.Second,
		StaleTTL:   10 * time.Second,
		MaxEntries: 4,
	})
	c.now = func() time.Time { return now }

	for i := range 10 {
		c.Set(fmt.Sprintf("k%d", i), i)
	}
	if got := c.Stats().Entries; got != 4 {
		t.Fatalf("entries = %d, want 4", got)
	}

	c.SetMaxEntries(2)
	if got := c.Stats().Entries; got != 2 {
		t.Fatalf("entries after SetMaxEntries(2) = %d, want 2", got)
	}

	// Expired entries are evicted first before live entries.
	c.SetWithTTL("short", 99, time.Second, 0)
	c.SetWithTTL("long", 100, time.Minute, 0)
	now = now.Add(2 * time.Second)
	c.SetWithTTL("fresh", 101, time.Minute, 0)
	if _, ok := c.Get("short"); ok {
		t.Fatal("expected expired entry to be evicted first")
	}
	if got := c.Stats().Entries; got > 2 {
		t.Fatalf("entries = %d, want <= 2", got)
	}
}

func TestKeyedCacheMaxEntriesAndGC(t *testing.T) {
	c := NewKeyedCache[int](time.Minute)
	c.SetMaxEntries(3)

	for i := range 6 {
		c.Set(fmt.Sprintf("k%d", i), i)
	}
	c.mu.RLock()
	n := len(c.entries)
	c.mu.RUnlock()
	if n != 3 {
		t.Fatalf("entries = %d, want 3", n)
	}

	c.SetWithTTL("expired", 1, -time.Second)
	c.GC()
	if _, ok := c.Get("expired"); ok {
		t.Fatal("expected expired entry removed by GC")
	}
}

func TestTypedCacheMaxEntriesAndGC(t *testing.T) {
	c := NewTypedCache[int](time.Minute)
	c.SetMaxEntries(3)

	c.SetType("a", "t1", 1)
	c.SetType("a", "t2", 2)
	c.SetType("b", "t1", 3)
	c.SetType("c", "t1", 4)

	c.mu.RLock()
	total := c.totalEntries
	c.mu.RUnlock()
	if total != 3 {
		t.Fatalf("totalEntries = %d, want 3", total)
	}

	c.SetMaxEntries(1)
	c.mu.RLock()
	total = c.totalEntries
	c.mu.RUnlock()
	if total != 1 {
		t.Fatalf("totalEntries after shrink = %d, want 1", total)
	}

	c.Clear()
	c.SetTypeWithTTL("x", "t1", 1, -time.Second)
	c.GC()
	c.mu.RLock()
	total = c.totalEntries
	outer := len(c.entries)
	c.mu.RUnlock()
	if total != 0 || outer != 0 {
		t.Fatalf("after GC: totalEntries=%d outer=%d, want 0/0", total, outer)
	}
}
