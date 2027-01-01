package cache

import (
	"math/bits"
	"runtime"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
)

const (
	fnvOffset64      uint64 = 14695981039346656037
	fnvPrime64       uint64 = 1099511628211
	compactThreshold int    = 64
)

func hashKey(key string) uint64 {
	h := fnvOffset64
	for i := 0; i < len(key); i++ {
		h ^= uint64(key[i])
		h *= fnvPrime64
	}
	return h
}

func normalizeShards(n int) int {
	if n <= 1 {
		return 1
	}
	if n > 256 {
		n = 256
	}
	// If already a power of two, keep it; otherwise round up to the next power of two
	// so hashedKey & (shards-1) covers every shard evenly.
	if n&(n-1) == 0 {
		return n
	}
	return 1 << bits.Len(uint(n-1))
}

func defaultCacheShards() int {
	if s := conf.ActiveRuntimeProfile().CacheShards; s > 0 {
		return normalizeShards(s)
	}
	procs := max(1, runtime.GOMAXPROCS(0))
	if procs <= 1 {
		return 1
	}
	return normalizeShards(min(64, procs*4))
}

// HashKey computes an inline 64-bit FNV-1a hash with zero heap allocations.
func HashKey(key string) uint64 {
	return hashKey(key)
}

// DefaultCacheShards returns a power-of-two shard count derived from ActiveRuntimeProfile.
func DefaultCacheShards() int {
	return defaultCacheShards()
}

// CompactStringMap releases underlying Go map bucket memory when a map empties
// or shrinks below 25% of a previously significant peak after traffic subsides.
func CompactStringMap[V any](m map[string]V, peak int) (map[string]V, int) {
	return compactStringMap(m, peak)
}

// compactStringMap releases underlying Go map bucket memory when a map empties
// or shrinks below 25% of a previously significant peak after traffic subsides.
func compactStringMap[V any](m map[string]V, peak int) (map[string]V, int) {
	n := len(m)
	if n == 0 {
		return nil, 0
	}
	if peak >= compactThreshold && n*4 <= peak {
		shrunk := make(map[string]V, n)
		for k, v := range m {
			shrunk[k] = v
		}
		return shrunk, n
	}
	return m, max(peak, n)
}
