package cache

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDefaultTTLPolicyDistinctTTLs(t *testing.T) {
	p := DefaultTTLPolicy()
	if p.ListTTL <= 0 || p.MetaTTL <= 0 || p.LinkTTL <= 0 || p.DeleteTTL <= 0 {
		t.Fatalf("all default TTLs must be positive: %+v", p)
	}
	if p.ListTTL == p.MetaTTL || p.MetaTTL == p.LinkTTL || p.DeleteTTL == p.ListTTL {
		t.Fatalf("expected distinct TTLs per operation type: %+v", p)
	}
	if p.ListStaleTTL <= 0 || p.MetaStaleTTL <= 0 || p.LinkStaleTTL <= 0 {
		t.Fatalf("expected positive SWR stale TTLs: %+v", p)
	}
	if p.MaxConcurrency <= 0 {
		t.Fatalf("expected positive MaxConcurrency: %+v", p)
	}
}

func TestSWRCacheFreshStaleAndMiss(t *testing.T) {
	now := time.Now()
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	c := NewSWRCache[string](SWROptions{
		TTL:            10 * time.Second,
		StaleTTL:       20 * time.Second,
		MaxConcurrency: 4,
	})
	c.now = clock

	var calls atomic.Int32
	refreshed := make(chan struct{}, 2)
	loader := func(ctx context.Context) (string, time.Duration, time.Duration, error) {
		n := calls.Add(1)
		if n >= 2 {
			select {
			case refreshed <- struct{}{}:
			default:
			}
		}
		return fmt.Sprintf("v%d", n), 0, 0, nil
	}

	// 1. Miss -> synchronous load
	v, err := c.GetOrLoad(context.Background(), "k", loader)
	if err != nil || v != "v1" || calls.Load() != 1 {
		t.Fatalf("miss: v=%q err=%v calls=%d", v, err, calls.Load())
	}

	// 2. Fresh hit -> no loader call
	advance(5 * time.Second)
	v, err = c.GetOrLoad(context.Background(), "k", loader)
	if err != nil || v != "v1" || calls.Load() != 1 {
		t.Fatalf("fresh hit: v=%q err=%v calls=%d", v, err, calls.Load())
	}

	// 3. Stale hit (15s > 10s TTL, < 30s staleUntil) -> returns v1 immediately, triggers async refresh
	advance(10 * time.Second)
	v, err = c.GetOrLoad(context.Background(), "k", loader)
	if err != nil || v != "v1" {
		t.Fatalf("stale hit: want immediate v1, got v=%q err=%v", v, err)
	}
	select {
	case <-refreshed:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for async background refresh")
	}

	// Wait briefly for cache write after loader returns
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got, ok := c.Get("k"); ok && got == "v2" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got, ok := c.Get("k"); !ok || got != "v2" {
		t.Fatalf("after bg refresh: got=%q ok=%v, want v2", got, ok)
	}

	// 4. Past staleUntil -> hard miss, synchronous load
	advance(60 * time.Second)
	v, err = c.GetOrLoad(context.Background(), "k", loader)
	if err != nil || v != "v3" || calls.Load() != 3 {
		t.Fatalf("expired miss: v=%q err=%v calls=%d", v, err, calls.Load())
	}
}

func TestSWRCacheSingleflightDeduplicatesMisses(t *testing.T) {
	c := NewSWRCache[string](SWROptions{
		TTL:            time.Minute,
		StaleTTL:       time.Minute,
		MaxConcurrency: 8,
	})

	var calls atomic.Int32
	start := make(chan struct{})
	const callers = 16
	results := make([]string, callers)
	errs := make([]error, callers)

	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			results[idx], errs[idx] = c.GetOrLoad(context.Background(), "same", func(ctx context.Context) (string, time.Duration, time.Duration, error) {
				calls.Add(1)
				time.Sleep(30 * time.Millisecond)
				return "shared-value", 0, 0, nil
			})
		}(i)
	}
	close(start)
	wg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("expected 1 loader call, got %d", calls.Load())
	}
	for i := 0; i < callers; i++ {
		if errs[i] != nil || results[i] != "shared-value" {
			t.Fatalf("caller %d: val=%q err=%v", i, results[i], errs[i])
		}
	}
	stats := c.Stats()
	if stats.SingleflightShared == 0 {
		t.Fatalf("expected SingleflightShared > 0, got %+v", stats)
	}
}

func TestSWRCacheConcurrencyLimitAndBgSkip(t *testing.T) {
	c := NewSWRCache[string](SWROptions{
		TTL:            5 * time.Millisecond,
		StaleTTL:       time.Second,
		MaxConcurrency: 2,
	})

	var active atomic.Int32
	var maxActive atomic.Int32
	release := make(chan struct{})

	// Fill both concurrency slots with foreground misses
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, _ = c.GetOrLoad(context.Background(), fmt.Sprintf("fg-%d", idx), func(ctx context.Context) (string, time.Duration, time.Duration, error) {
				cur := active.Add(1)
				for {
					prev := maxActive.Load()
					if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
						break
					}
				}
				<-release
				active.Add(-1)
				return "ok", 0, 0, nil
			})
		}(i)
	}

	// Wait until both slots are occupied
	deadline := time.Now().Add(2 * time.Second)
	for active.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if active.Load() != 2 {
		close(release)
		wg.Wait()
		t.Fatalf("expected 2 active foreground loads, got %d", active.Load())
	}

	// Seed a stale entry and confirm background refresh skips without blocking
	c.SetWithTTL("stale-key", "old", 1*time.Millisecond, time.Second)
	time.Sleep(5 * time.Millisecond)
	val, err := c.GetOrLoad(context.Background(), "stale-key", func(ctx context.Context) (string, time.Duration, time.Duration, error) {
		t.Error("background refresh should have been skipped while concurrency limit is saturated")
		return "new", 0, 0, nil
	})
	if err != nil || val != "old" {
		close(release)
		wg.Wait()
		t.Fatalf("stale read: val=%q err=%v", val, err)
	}

	close(release)
	wg.Wait()

	if maxActive.Load() > 2 {
		t.Fatalf("max concurrent loads = %d, exceeds limit 2", maxActive.Load())
	}
	if stats := c.Stats(); stats.BgSkipped != 1 {
		t.Fatalf("expected BgSkipped=1, got %+v", stats)
	}
}

func TestSWRCacheDeletePreventsInFlightResurrection(t *testing.T) {
	c := NewSWRCache[string](SWROptions{
		TTL:            1 * time.Millisecond,
		StaleTTL:       time.Second,
		MaxConcurrency: 4,
	})
	c.SetWithTTL("item", "old", 1*time.Millisecond, time.Second)
	time.Sleep(5 * time.Millisecond)

	started := make(chan struct{})
	release := make(chan struct{})
	_, err := c.GetOrLoad(context.Background(), "item", func(ctx context.Context) (string, time.Duration, time.Duration, error) {
		close(started)
		<-release
		return "stale-reload", time.Minute, time.Minute, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	c.Delete("item")
	close(release)

	// Give background goroutine time to complete
	time.Sleep(30 * time.Millisecond)
	if _, state := c.GetState("item"); state != CacheMiss {
		t.Fatalf("deleted key was resurrected by in-flight refresh (state=%v)", state)
	}
}

func TestSWRCacheBgRefreshErrorDoesNotBreakStaleServe(t *testing.T) {
	errCh := make(chan error, 1)
	c := NewSWRCache[string](SWROptions{
		TTL:            1 * time.Millisecond,
		StaleTTL:       time.Second,
		MaxConcurrency: 2,
		OnRefreshError: func(key string, err error) {
			errCh <- err
		},
	})
	c.SetWithTTL("k", "stale-ok", 1*time.Millisecond, time.Second)
	time.Sleep(5 * time.Millisecond)

	val, err := c.GetOrLoad(context.Background(), "k", func(ctx context.Context) (string, time.Duration, time.Duration, error) {
		return "", 0, 0, errors.New("upstream timeout")
	})
	if err != nil || val != "stale-ok" {
		t.Fatalf("expected stale-ok on stale hit, got val=%q err=%v", val, err)
	}
	select {
	case <-errCh:
	case <-time.After(2 * time.Second):
		t.Fatal("expected OnRefreshError callback")
	}
	if _, state := c.GetState("k"); state != CacheStale {
		t.Fatalf("expected stale entry to remain after failed bg refresh, got state=%v", state)
	}
}
