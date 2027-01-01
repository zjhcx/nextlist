package conf

import (
	"math"
	"math/bits"
	"os"
	"path/filepath"
	"runtime"
	"runtime/metrics"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/shirou/gopsutil/v4/mem"
)

// cgroupUnlimitedThreshold filters out kernel sentinel values (such as
// PAGE_COUNTER_MAX / math.MaxInt64 rounded to page size) reported when no
// cgroup memory limit is configured.
const cgroupUnlimitedThreshold uint64 = 1 << 60

// RuntimeProfile holds resource budgets derived continuously from the active
// host/container memory, live available memory, CPU parallelism, OS page size,
// and architecture word size rather than fixed tier thresholds.
type RuntimeProfile struct {
	HostMemory      uint64
	EffectiveMemory uint64
	AvailableMemory uint64
	CPUCores        int
	PageSize        int
	PointerBits     int

	GoMemLimit int64

	DirCacheEntries     int
	ObjMetaCacheEntries int
	LinkCacheEntries    int
	DeleteCacheEntries  int
	UserCacheEntries    int
	SettingCacheEntries int
	DetailCacheEntries  int
	SessionCacheEntries int
	CacheShards         int
	CacheConcurrency    int
	CacheGCInterval     time.Duration

	HTTPBufferSize          int
	HTTPMaxIdleConns        int
	HTTPMaxIdleConnsPerHost int
	IdleResourceTTL         time.Duration
	MaxErrorBodyBytes       int64

	HertzMaxKeepBodySize int
	HertzReadBufferSize  int

	DBMaxOpenConns int
	DBMaxIdleConns int

	StreamWindowSize     int
	StreamCopyBufferSize int
}

var activeProfile atomic.Pointer[RuntimeProfile]

// ParseCgroupMemoryLimit parses a cgroup v1/v2 byte limit file, returning false
// for "max", empty/invalid values, or unconstrained kernel sentinel values.
func ParseCgroupMemoryLimit(data string) (uint64, bool) {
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

func cgroupCandidateFiles(relPath, fileName string) []string {
	var out []string
	if relPath != "" && relPath != "/" {
		clean := filepath.Clean("/" + relPath)
		out = append(out, filepath.Join("/sys/fs/cgroup", clean, fileName))
		out = append(out, filepath.Join("/sys/fs/cgroup/memory", clean, fileName))
	}
	out = append(out, filepath.Join("/sys/fs/cgroup", fileName))
	out = append(out, filepath.Join("/sys/fs/cgroup/memory", fileName))
	return out
}

func selfCgroupRelPaths() []string {
	data, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return nil
	}
	var paths []string
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// Format: hierarchy-ID:controller-list:cgroup-path
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 {
			continue
		}
		controllers, cgPath := parts[1], parts[2]
		if controllers == "" || strings.Contains(controllers, "memory") {
			paths = append(paths, cgPath)
		}
	}
	return paths
}

// ReadCgroupMemoryState inspects cgroup v2 and v1 hierarchies (including process
// sub-cgroups from /proc/self/cgroup) and returns the tightest active limit and
// current usage if available.
func ReadCgroupMemoryState() (limit uint64, usage uint64, hasLimit bool) {
	relPaths := append(selfCgroupRelPaths(), "")
	for _, rel := range relPaths {
		for _, p := range cgroupCandidateFiles(rel, "memory.max") {
			if b, err := os.ReadFile(p); err == nil {
				if v, ok := ParseCgroupMemoryLimit(string(b)); ok && (!hasLimit || v < limit) {
					limit = v
					hasLimit = true
				}
			}
		}
		for _, p := range cgroupCandidateFiles(rel, "memory.limit_in_bytes") {
			if b, err := os.ReadFile(p); err == nil {
				if v, ok := ParseCgroupMemoryLimit(string(b)); ok && (!hasLimit || v < limit) {
					limit = v
					hasLimit = true
				}
			}
		}
		if usage == 0 {
			for _, f := range []string{"memory.current", "memory.usage_in_bytes"} {
				for _, p := range cgroupCandidateFiles(rel, f) {
					if b, err := os.ReadFile(p); err == nil {
						if v, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64); err == nil && v > 0 {
							usage = v
							break
						}
					}
				}
				if usage > 0 {
					break
				}
			}
		}
	}
	return limit, usage, hasLimit
}

func roundDownPow2(n int) int {
	if n <= 1 {
		return 1
	}
	return 1 << (bits.Len(uint(n)) - 1)
}

func roundDownPow2Pages(n, pageSize int) int {
	if pageSize <= 0 {
		pageSize = 4096
	}
	if n <= pageSize {
		return pageSize
	}
	pages := uint(n / pageSize)
	pow2Pages := 1 << (bits.Len(pages) - 1)
	return pow2Pages * pageSize
}

// ComputeRuntimeProfile derives all runtime budgets continuously from memory,
// CPU parallelism, OS page size, and pointer width without hardcoded tiers.
func ComputeRuntimeProfile(hostMem, effectiveMem, availableMem uint64, cpuCores, pageSize, ptrBits int) RuntimeProfile {
	if cpuCores <= 0 {
		cpuCores = max(1, runtime.GOMAXPROCS(0))
	}
	if pageSize <= 0 {
		pageSize = max(4096, os.Getpagesize())
	}
	if ptrBits != 32 && ptrBits != 64 {
		ptrBits = strconv.IntSize
	}
	// Cap addressable budget on 32-bit architectures to user virtual address space.
	if ptrBits == 32 && effectiveMem > uint64(math.MaxInt32) {
		effectiveMem = uint64(math.MaxInt32)
	}
	if availableMem == 0 || (effectiveMem > 0 && availableMem > effectiveMem) {
		availableMem = effectiveMem
	}

	p := RuntimeProfile{
		HostMemory:      hostMem,
		EffectiveMemory: effectiveMem,
		AvailableMemory: availableMem,
		CPUCores:        cpuCores,
		PageSize:        pageSize,
		PointerBits:     ptrBits,
	}

	if effectiveMem == 0 {
		// Fallback when OS memory stats are unavailable: derive purely from pageSize and cpuCores.
		p.CacheShards = roundDownPow2(min(64, max(1, cpuCores*4)))
		p.SessionCacheEntries = max(64, cpuCores*256)
		p.CacheConcurrency = max(2, cpuCores*4)
		p.CacheGCInterval = 3 * time.Minute
		p.HTTPBufferSize = pageSize * 8
		p.HTTPMaxIdleConns = cpuCores * 32
		p.HTTPMaxIdleConnsPerHost = max(2, cpuCores*8)
		p.IdleResourceTTL = 60 * time.Second
		p.MaxErrorBodyBytes = int64(pageSize * 16)
		p.HertzMaxKeepBodySize = pageSize * 32
		p.HertzReadBufferSize = pageSize * 2
		p.DBMaxOpenConns = max(4, cpuCores*8)
		p.DBMaxIdleConns = max(2, min(p.DBMaxOpenConns, cpuCores*4))
		p.StreamWindowSize = pageSize * 64
		p.StreamCopyBufferSize = pageSize * 16
		return p
	}

	// 1. Go soft memory limit: reserve proportional OS/non-heap margin (12.5%) plus
	// per-core native/stack working set (4096 pages per core, capped at another 12.5%).
	baseReserve := effectiveMem / 8
	coreReserve := min(effectiveMem/8, uint64(cpuCores)*uint64(pageSize)*4096)
	goLimit := effectiveMem - baseReserve - coreReserve
	if ptrBits == 32 {
		maxAddr := uint64(math.MaxInt32) - uint64(pageSize)*16384
		if goLimit > maxAddr {
			goLimit = maxAddr
		}
	}
	p.GoMemLimit = int64(goLimit)

	// 2. Live free-memory ratio in [0.05, 1.0] modulates cache pressure and idle TTLs.
	freeRatio := float64(availableMem) / float64(effectiveMem)
	if freeRatio < 0.05 {
		freeRatio = 0.05
	} else if freeRatio > 1.0 {
		freeRatio = 1.0
	}

	// 3. In-memory cache entry caps: 1/16th of effective RAM (scaled down smoothly
	// when live available RAM is below 50%), partitioned by structural entry size.
	cacheBudget := effectiveMem / 16
	if freeRatio < 0.5 {
		cacheBudget = uint64(float64(cacheBudget) * (0.4 + 1.2*freeRatio))
	}
	ptrBytes := uint64(ptrBits / 8)
	p.DirCacheEntries = max(16, int((cacheBudget*45/100)/(1024*ptrBytes)))
	p.ObjMetaCacheEntries = max(64, int((cacheBudget*25/100)/(128*ptrBytes)))
	p.LinkCacheEntries = max(32, int((cacheBudget*15/100)/(128*ptrBytes)))
	p.DeleteCacheEntries = max(32, int((cacheBudget*5/100)/(32*ptrBytes)))
	p.UserCacheEntries = max(16, int((cacheBudget*4/100)/(128*ptrBytes)))
	p.SettingCacheEntries = max(32, int((cacheBudget*3/100)/(64*ptrBytes)))
	p.DetailCacheEntries = max(16, int((cacheBudget*3/100)/(64*ptrBytes)))
	p.SessionCacheEntries = max(32, min(32768, p.UserCacheEntries*4))

	// Power-of-two cache shard count: 1 shard on single-core / low-RAM devices to
	// avoid per-shard header overhead, scaling up to 64 shards on multi-core hosts.
	memShardCap := max(1, int(effectiveMem/(uint64(pageSize)*32768)))
	cpuShardTarget := max(1, cpuCores*4)
	if cpuCores <= 1 {
		cpuShardTarget = 1
	}
	p.CacheShards = roundDownPow2(min(64, min(cpuShardTarget, memShardCap)))

	memConcurrency := int(effectiveMem / (uint64(pageSize) * 8192))
	p.CacheConcurrency = max(2, min(cpuCores*8, memConcurrency+cpuCores*2))

	gcSec := max(15, int(600*freeRatio*freeRatio))
	p.CacheGCInterval = time.Duration(gcSec) * time.Second

	// 4. HTTP transport pool & socket buffers derived from 1% RAM idle budget + cores.
	maxSocketBuf := pageSize * 32
	p.HTTPBufferSize = min(maxSocketBuf, roundDownPow2Pages(int(effectiveMem>>15), pageSize))
	idleBudget := effectiveMem / 100
	perIdleConn := uint64(2*p.HTTPBufferSize + pageSize*8)
	budgetConns := int(idleBudget / perIdleConn)
	p.HTTPMaxIdleConns = max(cpuCores*4, min(budgetConns, cpuCores*64))
	perHostDiv := max(4, min(8, cpuCores*2))
	p.HTTPMaxIdleConnsPerHost = max(2, p.HTTPMaxIdleConns/perHostDiv)
	p.IdleResourceTTL = time.Duration(max(15, int(120*freeRatio))) * time.Second

	errCap := min(effectiveMem>>12, max(uint64(pageSize), availableMem>>8))
	p.MaxErrorBodyBytes = int64(max(uint64(pageSize), min(errCap, uint64(pageSize)*256)))

	// 5. Hertz pooled RequestContext body retention & read buffer size:
	// Shrinks to 16 KiB on constrained hosts so multi-hundred-KiB JSON/WebDAV buffers
	// are released immediately on request recycle, while scaling up to 1 MiB on
	// high-RAM servers so large directory listings and PROPFIND payloads reuse pooled slices.
	weightedMem := uint64(float64(effectiveMem) * (0.5 + 0.5*freeRatio))
	rawKeepBody := int(weightedMem / uint64(max(4, cpuCores)*2048))
	p.HertzMaxKeepBodySize = min(pageSize*256, max(pageSize*4, roundDownPow2Pages(rawKeepBody, pageSize)))

	rawReadBuf := int(effectiveMem / (uint64(max(4, cpuCores)) * 32768))
	p.HertzReadBufferSize = min(pageSize*4, max(pageSize, roundDownPow2Pages(rawReadBuf, pageSize)))

	// 6. External SQL (MySQL/Postgres) connection pool bounds scaled by RAM & cores.
	sqlMemCap := max(4, int(effectiveMem/(uint64(pageSize)*4096)))
	p.DBMaxOpenConns = max(4, min(cpuCores*16, sqlMemCap))
	p.DBMaxIdleConns = max(2, min(p.DBMaxOpenConns, cpuCores*4))

	// 7. Streaming prefetch window & copy buffers scaled per core and page size.
	maxStreamWin := pageSize * 256
	rawWin := int(effectiveMem / uint64(max(1, cpuCores)*512))
	p.StreamWindowSize = min(maxStreamWin, roundDownPow2Pages(rawWin, pageSize))

	rawCopy := int(effectiveMem / uint64(max(1, cpuCores)*4096))
	p.StreamCopyBufferSize = min(maxSocketBuf, roundDownPow2Pages(rawCopy, pageSize))

	return p
}

// ParseGoMemLimit parses a Go GOMEMLIMIT environment string (bytes or B, KiB,
// MiB, GiB, TiB suffixes), returning false for empty, "off", or invalid inputs.
func ParseGoMemLimit(raw string) (uint64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || s == "off" {
		return 0, false
	}
	mult := uint64(1)
	for _, suf := range []struct {
		suffix string
		scale  uint64
	}{
		{"TiB", 1 << 40},
		{"GiB", 1 << 30},
		{"MiB", 1 << 20},
		{"KiB", 1 << 10},
		{"B", 1},
	} {
		if strings.HasSuffix(s, suf.suffix) {
			s = strings.TrimSuffix(s, suf.suffix)
			mult = suf.scale
			break
		}
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil || v == 0 || v > uint64(math.MaxInt64)/mult {
		return 0, false
	}
	limit := v * mult
	if limit >= cgroupUnlimitedThreshold {
		return 0, false
	}
	return limit, true
}

func readGoLiveRuntimeBytes() uint64 {
	var samples [2]metrics.Sample
	samples[0].Name = "/memory/classes/total:bytes"
	samples[1].Name = "/memory/classes/heap/released:bytes"
	metrics.Read(samples[:])
	if samples[0].Value.Kind() != metrics.KindUint64 {
		return 0
	}
	total := samples[0].Value.Uint64()
	var released uint64
	if samples[1].Value.Kind() == metrics.KindUint64 {
		released = samples[1].Value.Uint64()
	}
	if total > released {
		return total - released
	}
	return 0
}

// DetectRuntimeProfile probes live host/cgroup/GOMEMLIMIT memory and CPU state
// and computes a fresh RuntimeProfile without mutating global state.
func DetectRuntimeProfile() RuntimeProfile {
	var hostTotal, hostAvail uint64
	if vm, err := mem.VirtualMemory(); err == nil && vm != nil {
		hostTotal = vm.Total
		hostAvail = vm.Available
	}
	effectiveTotal := hostTotal
	effectiveAvail := hostAvail
	if cgLimit, cgUsage, ok := ReadCgroupMemoryState(); ok {
		if effectiveTotal == 0 || cgLimit < effectiveTotal {
			effectiveTotal = cgLimit
		}
		if cgUsage < cgLimit {
			cgAvail := cgLimit - cgUsage
			if effectiveAvail == 0 || cgAvail < effectiveAvail {
				effectiveAvail = cgAvail
			}
		} else if cgUsage >= cgLimit && cgLimit > 0 {
			effectiveAvail = 0
		}
	}
	if goLimit, ok := ParseGoMemLimit(os.Getenv("GOMEMLIMIT")); ok {
		if effectiveTotal == 0 || goLimit < effectiveTotal {
			effectiveTotal = goLimit
		}
		liveBytes := readGoLiveRuntimeBytes()
		var goAvail uint64
		if goLimit > liveBytes {
			goAvail = goLimit - liveBytes
		}
		if effectiveAvail == 0 || goAvail < effectiveAvail {
			effectiveAvail = goAvail
		}
	}
	// Honor explicit test/caller override if SetEffectiveMemoryTotal was called.
	if override := effectiveMemoryTotal.Load(); override > 0 {
		effectiveTotal = override
		if effectiveAvail == 0 || effectiveAvail > override {
			effectiveAvail = override
		}
	}
	return ComputeRuntimeProfile(
		hostTotal,
		effectiveTotal,
		effectiveAvail,
		runtime.GOMAXPROCS(0),
		os.Getpagesize(),
		strconv.IntSize,
	)
}

// RefreshRuntimeProfile re-probes the environment, publishes the new profile, and returns it.
func RefreshRuntimeProfile() RuntimeProfile {
	p := DetectRuntimeProfile()
	activeProfile.Store(&p)
	return p
}

// ActiveRuntimeProfile returns the most recently published RuntimeProfile,
// probing the environment lazily on first access.
func ActiveRuntimeProfile() RuntimeProfile {
	if p := activeProfile.Load(); p != nil {
		return *p
	}
	return RefreshRuntimeProfile()
}
