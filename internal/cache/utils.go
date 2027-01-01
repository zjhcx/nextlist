package cache

import (
	"runtime"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	log "github.com/sirupsen/logrus"
)

type managedSweepFunc func() (liveEntries, evictedEntries int)

var (
	gcMu           sync.Mutex
	gcFuncs        []func()
	managedSweeps  []managedSweepFunc
	liveCounters   []func() int
	rebalanceFuncs []func(conf.RuntimeProfile)

	gcSleeping atomic.Bool
	gcWakeCh   = make(chan struct{}, 1)
)

func registerGC(fn func()) {
	gcMu.Lock()
	gcFuncs = append(gcFuncs, fn)
	gcMu.Unlock()
	NotifyActivity()
}

func registerManagedGC(sweep managedSweepFunc, liveCount func() int) {
	gcMu.Lock()
	managedSweeps = append(managedSweeps, sweep)
	if liveCount != nil {
		liveCounters = append(liveCounters, liveCount)
	}
	gcMu.Unlock()
}

// RegisterManagedGC registers a bounded cache sweep and live entry counter with
// the demand-driven background GC loop.
func RegisterManagedGC(sweep func() (liveEntries, evictedEntries int), liveCount func() int) {
	registerManagedGC(sweep, liveCount)
}

// NotifyActivity wakes the background cache GC timer if it parked during an
// idle period. When the loop is already active, this is a single shared-line
// atomic read with zero lock or bus-write contention.
func NotifyActivity() {
	if !gcSleeping.Load() {
		return
	}
	gcSleeping.Store(false)
	select {
	case gcWakeCh <- struct{}{}:
	default:
	}
}

// RegisterRebalance registers a callback invoked whenever the background loop
// refreshes the live RuntimeProfile so cache capacities adapt to memory pressure.
func RegisterRebalance(fn func(conf.RuntimeProfile)) {
	gcMu.Lock()
	rebalanceFuncs = append(rebalanceFuncs, fn)
	gcMu.Unlock()
}

func nextCacheGCInterval() time.Duration {
	d := conf.ActiveRuntimeProfile().CacheGCInterval
	if d <= 0 {
		return time.Minute
	}
	return d
}

func countAllLiveEntries() int {
	gcMu.Lock()
	counters := liveCounters
	legacyCount := len(gcFuncs)
	gcMu.Unlock()
	if legacyCount > 0 {
		return legacyCount
	}
	total := 0
	for _, fn := range counters {
		total += fn()
	}
	return total
}

func runCacheGCSweep() (profile conf.RuntimeProfile, totalLive int, totalEvicted int) {
	profile = conf.RefreshRuntimeProfile()
	gcMu.Lock()
	rebalancers := append([]func(conf.RuntimeProfile){}, rebalanceFuncs...)
	sweeps := append([]managedSweepFunc{}, managedSweeps...)
	funcs := append([]func(){}, gcFuncs...)
	gcMu.Unlock()

	for _, rb := range rebalancers {
		rb(profile)
	}
	for _, s := range sweeps {
		live, evicted := s()
		totalLive += live
		totalEvicted += evicted
	}
	for _, f := range funcs {
		f()
	}
	if len(funcs) > 0 && totalLive == 0 {
		totalLive = len(funcs)
	}

	// Return compacted map buckets and transient buffers promptly to the OS when
	// transitioning back to idle or when memory headroom is tight.
	if totalEvicted > 0 {
		tightRAM := profile.EffectiveMemory > 0 && profile.AvailableMemory*4 < profile.EffectiveMemory
		if (totalLive == 0 && totalEvicted >= 64) || totalEvicted >= 1024 || tightRAM {
			runtime.GC()
			if (totalLive == 0 && totalEvicted >= 256) || tightRAM {
				debug.FreeOSMemory()
			}
		}
	}
	return profile, totalLive, totalEvicted
}

func init() {
	// Start parked until at least one cache receives entries, avoiding idle
	// timer wakeups and /proc or cgroup probes on completely idle instances.
	gcSleeping.Store(true)
	go func() {
		var timer *time.Timer
		for {
			if gcSleeping.Load() {
				if countAllLiveEntries() == 0 {
					<-gcWakeCh
				}
				gcSleeping.Store(false)
			}

			interval := nextCacheGCInterval()
			if timer == nil {
				timer = time.NewTimer(interval)
			} else {
				timer.Reset(interval)
			}

			<-timer.C
			profile, totalLive, totalEvicted := runCacheGCSweep()
			log.Debugf("Adaptive cache GC done (live=%d, evicted=%d, next=%s)",
				totalLive, totalEvicted, profile.CacheGCInterval)

			if totalLive == 0 {
				gcSleeping.Store(true)
				if countAllLiveEntries() > 0 {
					gcSleeping.Store(false)
				}
			}
		}
	}()
}
