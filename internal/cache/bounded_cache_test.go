package cache

import (
	"fmt"
	"sync"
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

	// Post-burst idle GC releases empty shard maps.
	now = now.Add(5 * time.Minute)
	c.GC()
	if got := c.Len(); got != 0 {
		t.Fatalf("entries after full expiry GC = %d, want 0", got)
	}
	for i := range c.shards {
		if c.shards[i].entries != nil {
			t.Fatalf("shard %d retained non-nil map after emptying", i)
		}
	}
}

func TestKeyedCacheMaxEntriesAndGC(t *testing.T) {
	c := NewKeyedCache[int](time.Minute)
	c.SetMaxEntries(3)

	for i := range 6 {
		c.Set(fmt.Sprintf("k%d", i), i)
	}
	if n := c.Len(); n != 3 {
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

	if total := c.Len(); total != 3 {
		t.Fatalf("totalEntries = %d, want 3", total)
	}

	c.SetMaxEntries(1)
	if total := c.Len(); total != 1 {
		t.Fatalf("totalEntries after shrink = %d, want 1", total)
	}

	c.Clear()
	c.SetTypeWithTTL("x", "t1", 1, -time.Second)
	c.GC()
	if total, outer := c.Len(), c.OuterLen(); total != 0 || outer != 0 {
		t.Fatalf("after GC: totalEntries=%d outer=%d, want 0/0", total, outer)
	}
}

func TestMemCacheNonPow2ShardsLazyMapsAndConcurrency(t *testing.T) {
	// Non-power-of-two input (e.g. 6, 12, 24 on 3/6/12-core CPUs) must normalize
	// to a power of two so every key hashes cleanly into a valid shard.
	mc := NewMemCache[int](WithShards[int](6), WithMaxEntries[int](64))
	if got := len(mc.shards); got != 8 {
		t.Fatalf("normalized shard count = %d, want 8", got)
	}
	for i := range mc.shards {
		if mc.shards[i].entries != nil {
			t.Fatalf("expected nil lazy map at cold init on shard %d", i)
		}
	}

	var wg sync.WaitGroup
	for w := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := range 200 {
				k := fmt.Sprintf("w%d-k%d", id, j)
				mc.Set(k, j, WithEx[int](50*time.Millisecond))
				_, _ = mc.Get(k)
				if j%7 == 0 {
					mc.Del(k)
				}
			}
		}(w)
	}
	wg.Wait()
	if got := mc.Len(); got > 64 {
		t.Fatalf("MemCache exceeded MaxEntries: got %d > 64", got)
	}

	time.Sleep(70 * time.Millisecond)
	live, _ := mc.GC()
	if live != 0 || mc.Len() != 0 {
		t.Fatalf("expected all entries expired after GC, got live=%d len=%d", live, mc.Len())
	}
	for i := range mc.shards {
		if mc.shards[i].entries != nil {
			t.Fatalf("expected shard %d map compacted to nil after full expiry", i)
		}
	}
}
