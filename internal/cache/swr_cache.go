package cache

import (
	"context"
	"math/bits"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/pkg/singleflight"
)

// TTLPolicy configures distinct fresh and stale-while-revalidate (SWR) TTLs
// for operations that hit external storage backends.
type TTLPolicy struct {
	// ListTTL is the fresh duration for directory listings.
	ListTTL time.Duration
	// ListStaleTTL is the additional SWR window after ListTTL expires.
	ListStaleTTL time.Duration

	// MetaTTL is the fresh duration for object metadata (op.Get / driver.Getter).
	MetaTTL time.Duration
	// MetaStaleTTL is the additional SWR window after MetaTTL expires.
	MetaStaleTTL time.Duration

	// LinkTTL is the default/cap fresh duration for download links.
	LinkTTL time.Duration
	// LinkStaleTTL is the additional SWR window after LinkTTL expires.
	LinkStaleTTL time.Duration

	// DeleteTTL is the tombstone duration for recently deleted paths so stale
	// SWR reads do not resurrect deleted objects or re-query upstream.
	DeleteTTL time.Duration

	// MaxConcurrency caps concurrent external loader calls per cache category.
	// Zero or negative means unlimited.
	MaxConcurrency int

	// RefreshTimeout bounds each background async refresh.
	// Zero defaults to 30 seconds.
	RefreshTimeout time.Duration
}

// DefaultTTLPolicy returns conservative defaults tailored per operation type,
// scaling loader concurrency from the active runtime profile.
func DefaultTTLPolicy() TTLPolicy {
	return TTLPolicy{
		ListTTL:        5 * time.Minute,
		ListStaleTTL:   10 * time.Minute,
		MetaTTL:        2 * time.Minute,
		MetaStaleTTL:   5 * time.Minute,
		LinkTTL:        30 * time.Minute,
		LinkStaleTTL:   5 * time.Minute,
		DeleteTTL:      60 * time.Second,
		MaxConcurrency: conf.ActiveRuntimeProfile().CacheConcurrency,
		RefreshTimeout: 30 * time.Second,
	}
}

// SWROptions configures a single SWRCache instance.
type SWROptions struct {
	// TTL is the default fresh duration of an entry.
	TTL time.Duration
	// StaleTTL is the extra duration after TTL during which stale values may be
	// served while a deduplicated background refresh runs.
	StaleTTL time.Duration
	// MaxConcurrency caps concurrent loader calls (foreground + background).
	// Zero or negative disables limiting.
	MaxConcurrency int
	// RefreshTimeout bounds each background refresh context. Zero defaults to 30s.
	RefreshTimeout time.Duration
	// MaxEntries caps the number of cached entries. Zero or negative means unlimited.
	MaxEntries int
	// OnRefreshError is called when a background async refresh fails.
	OnRefreshError func(key string, err error)
}

// SWRCacheStats holds snapshot counters for an SWRCache.
type SWRCacheStats struct {
	Hits               int64
	StaleHits          int64
	Misses             int64
	NotModifiedHits    int64
	SingleflightShared int64
	BgRefreshes        int64
	BgRefreshErrors    int64
	BgSkipped          int64
	Entries            int
}

type swrEntry[T any] struct {
	data       T
	etag       string
	freshUntil time.Time
	staleUntil time.Time
	gen        uint64
}

// SWRCache is a generic in-memory cache implementing:
//   - Fresh TTL + Stale-While-Revalidate (SWR) with async background refresh
//   - Singleflight deduplication for both foreground misses and background refreshes
//   - Bounded concurrency semaphore (non-blocking for background refreshes)
//   - Generation tracking to prevent in-flight refreshes from resurrecting deleted keys
type SWRCache[T any] struct {
	mu      sync.RWMutex
	entries map[string]*swrEntry[T]
	keyGen  map[string]uint64
	baseGen uint64

	ttl            time.Duration
	staleTTL       time.Duration
	refreshTimeout time.Duration
	maxEntries     int
	sem            chan struct{}
	onRefreshError func(key string, err error)

	group      singleflight.Group[T]
	refreshing sync.Map // map[string]struct{}

	hits               atomic.Int64
	staleHits          atomic.Int64
	misses             atomic.Int64
	notModifiedHits    atomic.Int64
	singleflightShared atomic.Int64
	bgRefreshes        atomic.Int64
	bgRefreshErrors    atomic.Int64
	bgSkipped          atomic.Int64

	now func() time.Time
}

// NewSWRCache constructs a new SWRCache and registers its GC function with the
// package-level GC loop.
func NewSWRCache[T any](opts SWROptions) *SWRCache[T] {
	refreshTimeout := opts.RefreshTimeout
	if refreshTimeout <= 0 {
		refreshTimeout = 30 * time.Second
	}
	var sem chan struct{}
	if opts.MaxConcurrency > 0 {
		sem = make(chan struct{}, opts.MaxConcurrency)
	}
	c := &SWRCache[T]{
		entries:        make(map[string]*swrEntry[T]),
		keyGen:         make(map[string]uint64),
		ttl:            opts.TTL,
		staleTTL:       opts.StaleTTL,
		refreshTimeout: refreshTimeout,
		maxEntries:     opts.MaxEntries,
		sem:            sem,
		onRefreshError: opts.OnRefreshError,
		now:            time.Now,
	}
	registerGC(c.GC)
	return c
}

// SetMaxEntries sets an upper bound on cached entries and trims excess immediately.
// Zero or negative disables the limit.
func (c *SWRCache[T]) SetMaxEntries(maxEntries int) {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.maxEntries = maxEntries
	if maxEntries <= 0 || len(c.entries) <= maxEntries {
		return
	}
	c.evictExpiredLocked(now)
	for len(c.entries) > maxEntries {
		c.evictOneSampledLocked()
	}
}

func (c *SWRCache[T]) evictExpiredLocked(now time.Time) {
	for k, entry := range c.entries {
		if !now.Before(entry.staleUntil) {
			delete(c.entries, k)
			if _, active := c.refreshing.Load(k); !active {
				delete(c.keyGen, k)
			}
		}
	}
}

func (c *SWRCache[T]) evictOneSampledLocked() {
	var (
		victimKey   string
		victimStale time.Time
		sampled     int
		sampleLimit = max(4, bits.Len(uint(len(c.entries)))*2)
	)
	for k, entry := range c.entries {
		if sampled == 0 || entry.staleUntil.Before(victimStale) {
			victimKey = k
			victimStale = entry.staleUntil
		}
		sampled++
		if sampled >= sampleLimit {
			break
		}
	}
	if sampled == 0 {
		return
	}
	delete(c.entries, victimKey)
	if _, active := c.refreshing.Load(victimKey); active {
		c.bumpGenLocked(victimKey)
	} else {
		delete(c.keyGen, victimKey)
	}
}

func (c *SWRCache[T]) evictLocked(key string, now time.Time) {
	if c.maxEntries <= 0 {
		return
	}
	if _, exists := c.entries[key]; exists {
		return
	}
	if len(c.entries) < c.maxEntries {
		return
	}
	c.evictExpiredLocked(now)
	for len(c.entries) >= c.maxEntries {
		c.evictOneSampledLocked()
	}
}

// Set stores value using the cache's default TTL and StaleTTL.
func (c *SWRCache[T]) Set(key string, value T) {
	c.SetWithTTL(key, value, c.ttl, c.staleTTL)
}

// SetWithTTL stores value with explicit fresh and stale durations.
// If ttl <= 0, the entry is not cached (and any existing entry is deleted).
func (c *SWRCache[T]) SetWithTTL(key string, value T, ttl, staleTTL time.Duration) {
	if ttl <= 0 {
		c.Delete(key)
		return
	}
	if staleTTL < 0 {
		staleTTL = 0
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.evictLocked(key, now)
	gen := c.currentGenLocked(key)
	c.entries[key] = &swrEntry[T]{
		data:       value,
		freshUntil: now.Add(ttl),
		staleUntil: now.Add(ttl + staleTTL),
		gen:        gen,
	}
}

func (c *SWRCache[T]) setIfGen(key string, value T, ttl, staleTTL time.Duration, expectedGen uint64) bool {
	if ttl <= 0 {
		return false
	}
	if staleTTL < 0 {
		staleTTL = 0
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.currentGenLocked(key) != expectedGen {
		// Key was invalidated or cleared while the load was in flight.
		return false
	}
	c.evictLocked(key, now)
	c.entries[key] = &swrEntry[T]{
		data:       value,
		freshUntil: now.Add(ttl),
		staleUntil: now.Add(ttl + staleTTL),
		gen:        expectedGen,
	}
	return true
}

func (c *SWRCache[T]) currentGenLocked(key string) uint64 {
	if g, ok := c.keyGen[key]; ok {
		return g
	}
	return c.baseGen
}

func (c *SWRCache[T]) bumpGenLocked(key string) {
	c.baseGen++
	c.keyGen[key] = c.baseGen
}

// LookupState describes the freshness state of a cache entry.
type LookupState uint8

const (
	CacheMiss LookupState = iota
	CacheFresh
	CacheStale
)

// GetState inspects the cache for key and returns its value and freshness state.
// Entries past staleUntil are lazily evicted.
func (c *SWRCache[T]) GetState(key string) (T, LookupState) {
	now := c.now()
	c.mu.RLock()
	entry, exists := c.entries[key]
	c.mu.RUnlock()
	if !exists {
		return *new(T), CacheMiss
	}
	if now.Before(entry.freshUntil) {
		return entry.data, CacheFresh
	}
	if now.Before(entry.staleUntil) {
		return entry.data, CacheStale
	}
	c.mu.Lock()
	if c.entries[key] == entry {
		delete(c.entries, key)
	}
	c.mu.Unlock()
	return *new(T), CacheMiss
}

// SetWithETag stores value and its ETag with explicit fresh and stale durations.
// If ttl <= 0, the entry is not cached (and any existing entry is deleted).
func (c *SWRCache[T]) SetWithETag(key string, value T, etag string, ttl, staleTTL time.Duration) {
	if ttl <= 0 {
		c.Delete(key)
		return
	}
	if staleTTL < 0 {
		staleTTL = 0
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	gen := c.currentGenLocked(key)
	c.entries[key] = &swrEntry[T]{
		data:       value,
		etag:       etag,
		freshUntil: now.Add(ttl),
		staleUntil: now.Add(ttl + staleTTL),
		gen:        gen,
	}
}

// GetStateWithETag inspects the cache for key and returns its value, ETag, and freshness state.
func (c *SWRCache[T]) GetStateWithETag(key string) (T, string, LookupState) {
	now := c.now()
	c.mu.RLock()
	entry, exists := c.entries[key]
	c.mu.RUnlock()
	if !exists {
		return *new(T), "", CacheMiss
	}
	if now.Before(entry.freshUntil) {
		return entry.data, entry.etag, CacheFresh
	}
	if now.Before(entry.staleUntil) {
		return entry.data, entry.etag, CacheStale
	}
	c.mu.Lock()
	if c.entries[key] == entry {
		delete(c.entries, key)
	}
	c.mu.Unlock()
	return *new(T), "", CacheMiss
}

// GetETag returns the cached ETag and freshness state for key.
func (c *SWRCache[T]) GetETag(key string) (string, LookupState) {
	_, etag, state := c.GetStateWithETag(key)
	return etag, state
}

// RecordNotModified increments the 304 Not Modified hit counter.
func (c *SWRCache[T]) RecordNotModified() {
	c.notModifiedHits.Add(1)
}

// Get returns a fresh entry only.
func (c *SWRCache[T]) Get(key string) (T, bool) {
	val, state := c.GetState(key)
	if state == CacheFresh {
		c.hits.Add(1)
		return val, true
	}
	return *new(T), false
}

// GetWithETag returns a fresh entry and its ETag.
func (c *SWRCache[T]) GetWithETag(key string) (T, string, bool) {
	val, etag, state := c.GetStateWithETag(key)
	if state == CacheFresh {
		c.hits.Add(1)
		return val, etag, true
	}
	return *new(T), "", false
}

// GetOrLoad implements Singleflight + SWR + bounded concurrency:
//   - Fresh hit: returns immediately.
//   - Stale hit: returns stale value immediately and schedules at most one
//     background async refresh (skipped if concurrency limit is saturated).
//   - Miss: acquires a concurrency slot (respecting ctx) and runs a singleflight
//     loader shared across concurrent callers for the same key.
func (c *SWRCache[T]) GetOrLoad(
	ctx context.Context,
	key string,
	loader func(ctx context.Context) (val T, ttl time.Duration, staleTTL time.Duration, err error),
) (T, error) {
	val, state := c.GetState(key)
	switch state {
	case CacheFresh:
		c.hits.Add(1)
		return val, nil
	case CacheStale:
		c.staleHits.Add(1)
		c.triggerBackgroundRefresh(ctx, key, loader)
		return val, nil
	}

	c.misses.Add(1)
	c.mu.RLock()
	gen := c.currentGenLocked(key)
	c.mu.RUnlock()

	res, err, shared := c.group.Do(key, func() (T, error) {
		if err := c.acquire(ctx); err != nil {
			return *new(T), err
		}
		defer c.release()
		loaded, ttl, staleTTL, err := loader(ctx)
		if err != nil {
			return *new(T), err
		}
		if ttl == 0 {
			ttl = c.ttl
		}
		if staleTTL == 0 && c.staleTTL > 0 {
			staleTTL = c.staleTTL
		}
		c.setIfGen(key, loaded, ttl, staleTTL, gen)
		return loaded, nil
	})
	if shared {
		c.singleflightShared.Add(1)
	}
	return res, err
}

func (c *SWRCache[T]) triggerBackgroundRefresh(
	parentCtx context.Context,
	key string,
	loader func(ctx context.Context) (val T, ttl time.Duration, staleTTL time.Duration, err error),
) {
	if _, loaded := c.refreshing.LoadOrStore(key, struct{}{}); loaded {
		// Another background refresh for this key is already in progress.
		return
	}
	if !c.tryAcquire() {
		c.refreshing.Delete(key)
		c.bgSkipped.Add(1)
		return
	}
	c.mu.RLock()
	gen := c.currentGenLocked(key)
	c.mu.RUnlock()
	c.bgRefreshes.Add(1)

	bgCtx := context.WithoutCancel(parentCtx)
	go func() {
		defer c.refreshing.Delete(key)
		defer c.release()

		ctx, cancel := context.WithTimeout(bgCtx, c.refreshTimeout)
		defer cancel()

		_, err, _ := c.group.Do(key, func() (T, error) {
			loaded, ttl, staleTTL, err := loader(ctx)
			if err != nil {
				return *new(T), err
			}
			if ttl == 0 {
				ttl = c.ttl
			}
			if staleTTL == 0 && c.staleTTL > 0 {
				staleTTL = c.staleTTL
			}
			c.setIfGen(key, loaded, ttl, staleTTL, gen)
			return loaded, nil
		})
		if err != nil {
			c.bgRefreshErrors.Add(1)
			if c.onRefreshError != nil {
				c.onRefreshError(key, err)
			}
		}
	}()
}

// Acquire acquires a concurrency slot, waiting until available or ctx is done.
func (c *SWRCache[T]) acquire(ctx context.Context) error {
	if c.sem == nil {
		return nil
	}
	select {
	case c.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// TryAcquire attempts to acquire a concurrency slot without blocking.
func (c *SWRCache[T]) tryAcquire() bool {
	if c.sem == nil {
		return true
	}
	select {
	case c.sem <- struct{}{}:
		return true
	default:
		return false
	}
}

func (c *SWRCache[T]) release() {
	if c.sem != nil {
		<-c.sem
	}
}

// Delete removes key and invalidates any in-flight refresh for it.
func (c *SWRCache[T]) Delete(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, key)
	c.bumpGenLocked(key)
}

// DeletePrefix removes all keys matching prefix (exact match or prefix + "/").
func (c *SWRCache[T]) DeletePrefix(prefix string) {
	prefixSlash := strings.TrimSuffix(prefix, "/") + "/"
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.entries {
		if k == prefix || strings.HasPrefix(k, prefixSlash) {
			delete(c.entries, k)
			c.bumpGenLocked(k)
		}
	}
}

// Pop removes and returns a fresh or stale entry for key.
func (c *SWRCache[T]) Pop(key string) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, exists := c.entries[key]
	if !exists {
		return *new(T), false
	}
	delete(c.entries, key)
	c.bumpGenLocked(key)
	return entry.data, true
}

// Clear removes all entries and bumps generation to invalidate in-flight refreshes.
func (c *SWRCache[T]) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = make(map[string]*swrEntry[T])
	c.keyGen = make(map[string]uint64)
	c.baseGen++
}

// GC removes all entries past their staleUntil timestamp and trims stale keyGen
// entries that have no matching cached item.
func (c *SWRCache[T]) GC() {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, entry := range c.entries {
		if !now.Before(entry.staleUntil) {
			delete(c.entries, k)
		}
	}
	for k := range c.keyGen {
		if _, exists := c.entries[k]; exists {
			continue
		}
		if _, active := c.refreshing.Load(k); active {
			continue
		}
		delete(c.keyGen, k)
	}
}

// Stats returns a snapshot of cache counters.
func (c *SWRCache[T]) Stats() SWRCacheStats {
	c.mu.RLock()
	entries := len(c.entries)
	c.mu.RUnlock()
	return SWRCacheStats{
		Hits:               c.hits.Load(),
		StaleHits:          c.staleHits.Load(),
		Misses:             c.misses.Load(),
		NotModifiedHits:    c.notModifiedHits.Load(),
		SingleflightShared: c.singleflightShared.Load(),
		BgRefreshes:        c.bgRefreshes.Load(),
		BgRefreshErrors:    c.bgRefreshErrors.Load(),
		BgSkipped:          c.bgSkipped.Load(),
		Entries:            entries,
	}
}
