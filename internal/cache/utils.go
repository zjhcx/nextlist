package cache

import (
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/pkg/cron"
	log "github.com/sirupsen/logrus"
)

var (
	cacheGcCron *cron.Cron
	gcMu        sync.Mutex
	gcFuncs     []func()
)

func registerGC(fn func()) {
	gcMu.Lock()
	gcFuncs = append(gcFuncs, fn)
	gcMu.Unlock()
}

func init() {
	// TODO Move to bootstrap
	cacheGcCron = cron.NewCron(5 * time.Minute)
	cacheGcCron.Do(func() {
		log.Debugf("Start cache GC")
		gcMu.Lock()
		funcs := append([]func(){}, gcFuncs...)
		gcMu.Unlock()
		for _, f := range funcs {
			f()
		}
	})
}
