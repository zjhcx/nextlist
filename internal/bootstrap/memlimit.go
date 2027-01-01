package bootstrap

import (
	"os"
	"runtime/debug"
	"strconv"
	"strings"

	log "github.com/sirupsen/logrus"
)

const (
	// cgroupUnlimitedThreshold filters out kernel sentinel values (e.g.
	// 9223372036854771712 / PAGE_COUNTER_MAX) reported on unconstrained cgroup v1 hosts.
	cgroupUnlimitedThreshold uint64 = 1 << 60
	lowMemoryThreshold       uint64 = 512 << 20
	minAutoGoMemLimit        uint64 = 64 << 20
)

var cgroupMemoryLimitPaths = []string{
	"/sys/fs/cgroup/memory.max",
	"/sys/fs/cgroup/memory/memory.limit_in_bytes",
}

func parseCgroupMemoryLimit(data string) (uint64, bool) {
	s := strings.TrimSpace(data)
	if s == "" || s == "max" {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil || v == 0 || v >= cgroupUnlimitedThreshold {
		return 0, false
	}
	return v, true
}

func readCgroupMemoryLimit() (uint64, bool) {
	for _, p := range cgroupMemoryLimitPaths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if limit, ok := parseCgroupMemoryLimit(string(data)); ok {
			return limit, true
		}
	}
	return 0, false
}

// detectEffectiveMemoryLimit returns the tighter of host RAM and container cgroup
// memory limit so auto-tuned limits behave safely inside memory-constrained environments.
func detectEffectiveMemoryLimit(hostTotal uint64) uint64 {
	cgLimit, ok := readCgroupMemoryLimit()
	if !ok {
		return hostTotal
	}
	if hostTotal == 0 || cgLimit < hostTotal {
		return cgLimit
	}
	return hostTotal
}

func computeGoMemLimit(effectiveBytes uint64) int64 {
	if effectiveBytes == 0 {
		return 0
	}
	var limit uint64
	if effectiveBytes <= lowMemoryThreshold {
		limit = effectiveBytes * 75 / 100
	} else {
		limit = effectiveBytes * 80 / 100
	}
	if effectiveBytes >= minAutoGoMemLimit && limit < minAutoGoMemLimit {
		limit = minAutoGoMemLimit
	}
	return int64(limit)
}

func applyAutoGoMemLimit(effectiveBytes uint64) int64 {
	if os.Getenv("GOMEMLIMIT") != "" || effectiveBytes == 0 {
		return 0
	}
	limit := computeGoMemLimit(effectiveBytes)
	if limit <= 0 {
		return 0
	}
	debug.SetMemoryLimit(limit)
	log.Infof("auto GOMEMLIMIT: %dMB (effective memory: %dMB)", limit>>20, effectiveBytes>>20)
	return limit
}
