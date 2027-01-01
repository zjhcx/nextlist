package bootstrap

import (
	"os"
	"runtime/debug"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	log "github.com/sirupsen/logrus"
)

func applyAutoGoMemLimit(p conf.RuntimeProfile) int64 {
	if os.Getenv("GOMEMLIMIT") != "" || p.GoMemLimit <= 0 {
		return 0
	}
	debug.SetMemoryLimit(p.GoMemLimit)
	log.Infof("auto GOMEMLIMIT: %dMB (effective memory: %dMB, cores: %d)",
		p.GoMemLimit>>20, p.EffectiveMemory>>20, p.CPUCores)
	return p.GoMemLimit
}
