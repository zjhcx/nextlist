package cache

import (
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	log "github.com/sirupsen/logrus"
)

var (
	gcMu           sync.Mutex
	gcFuncs        []func()
	rebalanceFuncs []func(conf.RuntimeProfile)
)

func registerGC(fn func()) {
	gcMu.Lock()
	gcFuncs = append(gcFuncs, fn)
	gcMu.Unlock()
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

func init() {
	go func() {
		timer := time.NewTimer(nextCacheGCInterval())
		defer timer.Stop()
		for range timer.C {
			profile := conf.RefreshRuntimeProfile()
			log.Debugf("Start adaptive cache GC (next interval: %s)", profile.CacheGCInterval)
			gcMu.Lock()
			rebalancers := append([]func(conf.RuntimeProfile){}, rebalanceFuncs...)
			funcs := append([]func(){}, gcFuncs...)
			gcMu.Unlock()
			for _, rb := range rebalancers {
				rb(profile)
			}
			for _, f := range funcs {
				f()
			}
			next := profile.CacheGCInterval
			if next <= 0 {
				next = time.Minute
			}
			timer.Reset(next)
		}
	}()
}
