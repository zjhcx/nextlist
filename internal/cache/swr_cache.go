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
	data           T
	etag           string
	freshUntilNano int64
	staleUntilNano int64
	gen            uint64
	seq            uint64
}

type swrShard[T any] struct {
	mu       sync.RWMutex
	entries  map[string]swrEntry[T]
	keyGen   map[string]uint64
	baseGen  uint64
	writeSeq uint64
	peak     int
	genPeak  int

	// Pad/keep hot per-shard counters local to avoid cross-core cache-line ping-pong.
	hits      atomic.Int64
	staleHits atomic.Int64
	misses    atomic.Int64
	_         [32]byte
}

func (s *swrShard[T]) currentGenLocked(key string) uint64 {
	if s.keyGen != nil {
		if g, ok := s.keyGen[key]; ok {
			return g
		}
	}
	return s.baseGen
}

func (s *swrShard[T]) bumpGenLocked(key string) {
	s.baseGen++
	if s.keyGen == nil {
		s.keyGen = make(map[string]uint64)
	}
	s.keyGen[key] = s.baseGen
	if len(s.keyGen) > s.genPeak {
		s.genPeak = len(s.keyGen)
	}
}

// SWRCache is a sharded generic in-memory cache implementing:
//   - Fresh TTL + Stale-While-Revalidate (SWR) with async background refresh
//   - Singleflight deduplication for both foreground misses and background refreshes
//   - Bounded concurrency semaphore (non-blocking for background refreshes)
//   - Generation tracking to prevent in-flight refreshes from resurrecting deleted keys
//   - Lazy map allocation and post-burst idle map compaction
type SWRCache[T any] struct {
	shards    []swrShard[T]
	shardMask uint64

	ttl            time.Duration
	staleTTL       time.Duration
	refreshTimeout time.Duration
	maxEntries     atomic.Int64
	totalEntries   atomic.Int64
	evictCursor    atomic.Uint64
	sem            chan struct{}
	onRefreshError func(key string, err error)

	group      singleflight.Group[T]
	refreshing sync.Map // map[string]struct{}

	notModifiedHits    atomic.Int64
	singleflightShared atomic.Int64
	bgRefreshes        atomic.Int64
	bgRefreshErrors    atomic.Int64
	bgSkipped          atomic.Int64

	now func() time.Time
}

// NewSWRCache constructs a new sharded SWRCache and registers it with the
// idle-aware adaptive GC loop.
func NewSWRCache[T any](opts SWROptions) *SWRCache[T] {
	refreshTimeout := opts.RefreshTimeout
	if refreshTimeout <= 0 {
		refreshTimeout = 30 * time.Second
	}
	var sem chan struct{}
	if opts.MaxConcurrency > 0 {
		sem = make(chan struct{}, opts.MaxConcurrency)
	}
	n := defaultCacheShards()
	c := &SWRCache[T]{
		shards:         make([]swrShard[T], n),
		shardMask:      uint64(n - 1),
		ttl:            opts.TTL,
		staleTTL:       opts.StaleTTL,
		refreshTimeout: refreshTimeout,
		sem:            sem,
		onRefreshError: opts.OnRefreshError,
		now:            time.Now,
	}
	if opts.MaxEntries > 0 {
		c.maxEntries.Store(int64(opts.MaxEntries))
	}
	registerManagedGC(c.gcManaged, c.Len)
	return c
}

func (c *SWRCache[T]) shardFor(key string) *swrShard[T] {
	return &c.shards[hashKey(key)&c.shardMask]
}

// Len returns the approximate live entry count in O(1) without locking.
func (c *SWRCache[T]) Len() int {
	n := int(c.totalEntries.Load())
	if n < 0 {
		return 0
	}
	return n
}

// IsEmpty reports whether the cache currently contains zero entries in O(1).
func (c *SWRCache[T]) IsEmpty() bool {
	return c.totalEntries.Load() <= 0
}

// SetMaxEntries sets an upper bound on cached entries and trims excess immediately.
// Zero or negative disables the limit.
func (c *SWRCache[T]) SetMaxEntries(maxEntries int) {
	c.maxEntries.Store(int64(maxEntries))
	if maxEntries > 0 && c.totalEntries.Load() > int64(maxEntries) {
		c.enforceLimit(int64(maxEntries), c.now().UnixNano())
	}
}

func (c *SWRCache[T]) evictOneSampledLocked(s *swrShard[T]) bool {
	if len(s.entries) == 0 {
		return false
	}
	var (
		victimKey   string
		victimStale int64
		sampled     int
		sampleLimit = max(4, bits.Len(uint(len(s.entries)))*2)
	)
	for k, entry := range s.entries {
		if sampled == 0 || entry.staleUntilNano < victimStale {
			victimKey = k
			victimStale = entry.staleUntilNano
		}
		sampled++
		if sampled >= sampleLimit {
			break
		}
	}
	if sampled == 0 {
		return false
	}
	delete(s.entries, victimKey)
	if _, active := c.refreshing.Load(victimKey); active {
		s.bumpGenLocked(victimKey)
	} else if s.keyGen != nil {
		delete(s.keyGen, victimKey)
	}
	if len(s.entries) == 0 {
		s.entries = nil
		s.peak = 0
	}
	c.totalEntries.Add(-1)
	return true
}

func (c *SWRCache[T]) enforceLimit(limit int64, nowNano int64) {
	if limit <= 0 || c.totalEntries.Load() <= limit {
		return
	}
	nShards := uint64(len(c.shards))
	start := c.evictCursor.Add(1)
	// Pass 1: evict expired entries first across shards before evicting live entries.
	for i := range nShards {
		s := &c.shards[(start+i)&c.shardMask]
		s.mu.Lock()
		removed := 0
		for k, entry := range s.entries {
			if nowNano >= entry.staleUntilNano {
				delete(s.entries, k)
				removed++
				if _, active := c.refreshing.Load(k); !active && s.keyGen != nil {
					delete(s.keyGen, k)
				}
			}
		}
		if removed > 0 {
			s.entries, s.peak = compactStringMap(s.entries, s.peak)
			c.totalEntries.Add(-int64(removed))
		}
		s.mu.Unlock()
	}

	// Pass 2: sampled earliest-stale eviction round-robin across shards.
	for c.totalEntries.Load() > limit {
		evictedAny := false
		for i := range nShards {
			if c.totalEntries.Load() <= limit {
				return
			}
			s := &c.shards[(start+i)&c.shardMask]
			s.mu.Lock()
			if c.evictOneSampledLocked(s) {
				evictedAny = true
			}
			s.mu.Unlock()
		}
		if !evictedAny {
			break
		}
	}
}

// Set stores value using the cache's default TTL and StaleTTL.
func (c *SWRCache[T]) Set(key string, value T) {
	c.SetWithTTL(key, value, c.ttl, c.staleTTL)
}

// SetWithTTL stores value with explicit fresh and stale durations.
// If ttl <= 0, the entry is not cached (and any existing entry is deleted).
func (c *SWRCache[T]) SetWithTTL(key string, value T, ttl, staleTTL time.Duration) {
	c.SetWithETag(key, value, "", ttl, staleTTL)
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
	nowNano := now.UnixNano()
	s := c.shardFor(key)
	s.mu.Lock()
	if s.entries == nil {
		s.entries = make(map[string]swrEntry[T])
	}
	s.writeSeq++
	_, existed := s.entries[key]
	gen := s.currentGenLocked(key)
	s.entries[key] = swrEntry[T]{
		data:           value,
		etag:           etag,
		freshUntilNano: now.Add(ttl).UnixNano(),
		staleUntilNano: now.Add(ttl + staleTTL).UnixNano(),
		gen:            gen,
		seq:            s.writeSeq,
	}
	if len(s.entries) > s.peak {
		s.peak = len(s.entries)
	}
	if !existed {
		c.totalEntries.Add(1)
	}
	s.mu.Unlock()

	if limit := c.maxEntries.Load(); limit > 0 && c.totalEntries.Load() > limit {
		c.enforceLimit(limit, nowNano)
	}
	NotifyActivity()
}

func (c *SWRCache[T]) setIfGen(key string, value T, ttl, staleTTL time.Duration, expectedGen uint64) bool {
	if ttl <= 0 {
		return false
	}
	if staleTTL < 0 {
		staleTTL = 0
	}
	now := c.now()
	nowNano := now.UnixNano()
	s := c.shardFor(key)
	s.mu.Lock()
	if s.currentGenLocked(key) != expectedGen {
		s.mu.Unlock()
		return false
	}
	if s.entries == nil {
		s.entries = make(map[string]swrEntry[T])
	}
	s.writeSeq++
	_, existed := s.entries[key]
	s.entries[key] = swrEntry[T]{
		data:           value,
		freshUntilNano: now.Add(ttl).UnixNano(),
		staleUntilNano: now.Add(ttl + staleTTL).UnixNano(),
		gen:            expectedGen,
		seq:            s.writeSeq,
	}
	if len(s.entries) > s.peak {
		s.peak = len(s.entries)
	}
	if !existed {
		c.totalEntries.Add(1)
	}
	s.mu.Unlock()

	if limit := c.maxEntries.Load(); limit > 0 && c.totalEntries.Load() > limit {
		c.enforceLimit(limit, nowNano)
	}
	NotifyActivity()
	return true
}

// LookupState describes the freshness state of a cache entry.
type LookupState uint8

const (
	CacheMiss LookupState = iota
	CacheFresh
	CacheStale
)

func (c *SWRCache[T]) getStateInternal(s *swrShard[T], key string) (T, string, LookupState) {
	var zero T
	if c.totalEntries.Load() <= 0 {
		return zero, "", CacheMiss
	}
	nowNano := c.now().UnixNano()
	s.mu.RLock()
	entry, exists := s.entries[key]
	s.mu.RUnlock()
	if !exists {
		return zero, "", CacheMiss
	}
	if nowNano < entry.freshUntilNano {
		return entry.data, entry.etag, CacheFresh
	}
	if nowNano < entry.staleUntilNano {
		return entry.data, entry.etag, CacheStale
	}
	s.mu.Lock()
	if cur, ok := s.entries[key]; ok && cur.seq == entry.seq {
		delete(s.entries, key)
		if len(s.entries) == 0 {
			s.entries = nil
			s.peak = 0
		}
		c.totalEntries.Add(-1)
	}
	s.mu.Unlock()
	return zero, "", CacheMiss
}

// GetState inspects the cache for key and returns its value and freshness state.
// Entries past staleUntil are lazily evicted.
func (c *SWRCache[T]) GetState(key string) (T, LookupState) {
	val, _, state := c.getStateInternal(c.shardFor(key), key)
	return val, state
}

// GetStateWithETag inspects the cache for key and returns its value, ETag, and freshness state.
func (c *SWRCache[T]) GetStateWithETag(key string) (T, string, LookupState) {
	return c.getStateInternal(c.shardFor(key), key)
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
	var zero T
	if c.totalEntries.Load() <= 0 {
		return zero, false
	}
	s := c.shardFor(key)
	val, _, state := c.getStateInternal(s, key)
	if state == CacheFresh {
		s.hits.Add(1)
		return val, true
	}
	return zero, false
}

// GetWithETag returns a fresh entry and its ETag.
func (c *SWRCache[T]) GetWithETag(key string) (T, string, bool) {
	var zero T
	if c.totalEntries.Load() <= 0 {
		return zero, "", false
	}
	s := c.shardFor(key)
	val, etag, state := c.getStateInternal(s, key)
	if state == CacheFresh {
		s.hits.Add(1)
		return val, etag, true
	}
	return zero, "", false
}

// GetOrLoad implements Singleflight + SWR + bounded concurrency.
func (c *SWRCache[T]) GetOrLoad(
	ctx context.Context,
	key string,
	loader func(ctx context.Context) (val T, ttl time.Duration, staleTTL time.Duration, err error),
) (T, error) {
	s := c.shardFor(key)
	val, _, state := c.getStateInternal(s, key)
	switch state {
	case CacheFresh:
		s.hits.Add(1)
		return val, nil
	case CacheStale:
		s.staleHits.Add(1)
		c.triggerBackgroundRefresh(ctx, s, key, loader)
		return val, nil
	}

	s.misses.Add(1)
	s.mu.RLock()
	gen := s.currentGenLocked(key)
	s.mu.RUnlock()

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
	s *swrShard[T],
	key string,
	loader func(ctx context.Context) (val T, ttl time.Duration, staleTTL time.Duration, err error),
) {
	if _, loaded := c.refreshing.LoadOrStore(key, struct{}{}); loaded {
		return
	}
	if !c.tryAcquire() {
		c.refreshing.Delete(key)
		c.bgSkipped.Add(1)
		return
	}
	s.mu.RLock()
	gen := s.currentGenLocked(key)
	s.mu.RUnlock()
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
	s := c.shardFor(key)
	s.mu.Lock()
	if _, ok := s.entries[key]; ok {
		delete(s.entries, key)
		if len(s.entries) == 0 {
			s.entries = nil
			s.peak = 0
		}
		c.totalEntries.Add(-1)
	}
	s.bumpGenLocked(key)
	s.mu.Unlock()
	NotifyActivity()
}

// DeletePrefix removes all keys matching prefix (exact match or prefix + "/").
func (c *SWRCache[T]) DeletePrefix(prefix string) {
	// Always invalidate exact key's shard generation even if not currently cached,
	// so any in-flight load for exact prefix cannot resurrect it.
	exactShard := c.shardFor(prefix)
	exactShard.mu.Lock()
	if _, ok := exactShard.entries[prefix]; ok {
		delete(exactShard.entries, prefix)
		if len(exactShard.entries) == 0 {
			exactShard.entries = nil
			exactShard.peak = 0
		}
		c.totalEntries.Add(-1)
	}
	exactShard.bumpGenLocked(prefix)
	exactShard.mu.Unlock()

	if c.totalEntries.Load() <= 0 {
		NotifyActivity()
		return
	}
	prefixSlash := strings.TrimSuffix(prefix, "/") + "/"
	for i := range c.shards {
		s := &c.shards[i]
		s.mu.Lock()
		if len(s.entries) == 0 {
			s.mu.Unlock()
			continue
		}
		removed := 0
		for k := range s.entries {
			if k == prefix || strings.HasPrefix(k, prefixSlash) {
				delete(s.entries, k)
				s.bumpGenLocked(k)
				removed++
			}
		}
		if removed > 0 {
			if len(s.entries) == 0 {
				s.entries = nil
				s.peak = 0
			}
			c.totalEntries.Add(-int64(removed))
		}
		s.mu.Unlock()
	}
	NotifyActivity()
}

// Pop removes and returns a fresh or stale entry for key.
func (c *SWRCache[T]) Pop(key string) (T, bool) {
	var zero T
	if c.totalEntries.Load() <= 0 {
		return zero, false
	}
	s := c.shardFor(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, exists := s.entries[key]
	if !exists {
		return zero, false
	}
	delete(s.entries, key)
	if len(s.entries) == 0 {
		s.entries = nil
		s.peak = 0
	}
	c.totalEntries.Add(-1)
	s.bumpGenLocked(key)
	return entry.data, true
}

// Clear removes all entries and bumps generation to invalidate in-flight refreshes.
func (c *SWRCache[T]) Clear() {
	for i := range c.shards {
		s := &c.shards[i]
		s.mu.Lock()
		s.entries = nil
		s.keyGen = nil
		s.peak = 0
		s.genPeak = 0
		s.baseGen++
		s.mu.Unlock()
	}
	c.totalEntries.Store(0)
}

// GC removes all entries past their staleUntil timestamp and compacts maps.
func (c *SWRCache[T]) GC() {
	c.gcManaged()
}

func (c *SWRCache[T]) gcManaged() (live, evicted int) {
	nowNano := c.now().UnixNano()
	for i := range c.shards {
		s := &c.shards[i]
		s.mu.Lock()
		removed := 0
		for k, entry := range s.entries {
			if nowNano >= entry.staleUntilNano {
				delete(s.entries, k)
				removed++
			}
		}
		for k := range s.keyGen {
			if _, exists := s.entries[k]; exists {
				continue
			}
			if _, active := c.refreshing.Load(k); active {
				continue
			}
			delete(s.keyGen, k)
		}
		s.entries, s.peak = compactStringMap(s.entries, s.peak)
		s.keyGen, s.genPeak = compactStringMap(s.keyGen, s.genPeak)
		shardLive := len(s.entries)
		s.mu.Unlock()

		if removed > 0 {
			c.totalEntries.Add(-int64(removed))
			evicted += removed
		}
		live += shardLive
	}
	return live, evicted
}

// Stats returns a snapshot of cache counters.
func (c *SWRCache[T]) Stats() SWRCacheStats {
	var hits, staleHits, misses int64
	entries := 0
	for i := range c.shards {
		s := &c.shards[i]
		hits += s.hits.Load()
		staleHits += s.staleHits.Load()
		misses += s.misses.Load()
		s.mu.RLock()
		entries += len(s.entries)
		s.mu.RUnlock()
	}
	return SWRCacheStats{
		Hits:               hits,
		StaleHits:          staleHits,
		Misses:             misses,
		NotModifiedHits:    c.notModifiedHits.Load(),
		SingleflightShared: c.singleflightShared.Load(),
		BgRefreshes:        c.bgRefreshes.Load(),
		BgRefreshErrors:    c.bgRefreshErrors.Load(),
		BgSkipped:          c.bgSkipped.Load(),
		Entries:            entries,
	}
}
