package conf

import "testing"

func TestParseCgroupMemoryLimit(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  uint64
		ok    bool
	}{
		{name: "cgroup v2 max", input: "max\n", want: 0, ok: false},
		{name: "empty", input: " \n", want: 0, ok: false},
		{name: "invalid", input: "abc", want: 0, ok: false},
		{name: "zero", input: "0", want: 0, ok: false},
		{name: "cgroup v1 sentinel", input: "9223372036854771712\n", want: 0, ok: false},
		{name: "256 MiB", input: "268435456\n", want: 256 << 20, ok: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := ParseCgroupMemoryLimit(tt.input)
			if ok != tt.ok || got != tt.want {
				t.Fatalf("ParseCgroupMemoryLimit(%q) = (%d, %v), want (%d, %v)", tt.input, got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestComputeRuntimeProfileScalesContinuously(t *testing.T) {
	tiny := ComputeRuntimeProfile(128<<20, 128<<20, 64<<20, 1, 4096, 32)
	low := ComputeRuntimeProfile(256<<20, 256<<20, 160<<20, 1, 4096, 64)
	mid := ComputeRuntimeProfile(1024<<20, 1024<<20, 768<<20, 2, 4096, 64)
	high := ComputeRuntimeProfile(16384<<20, 16384<<20, 12288<<20, 8, 4096, 64)

	if !(tiny.GoMemLimit < low.GoMemLimit && low.GoMemLimit < mid.GoMemLimit && mid.GoMemLimit < high.GoMemLimit) {
		t.Fatalf("GoMemLimit did not scale monotonically: tiny=%d low=%d mid=%d high=%d",
			tiny.GoMemLimit, low.GoMemLimit, mid.GoMemLimit, high.GoMemLimit)
	}
	if !(low.DirCacheEntries < mid.DirCacheEntries && mid.DirCacheEntries < high.DirCacheEntries) {
		t.Fatalf("DirCacheEntries did not scale monotonically: low=%d mid=%d high=%d",
			low.DirCacheEntries, mid.DirCacheEntries, high.DirCacheEntries)
	}
	if !(low.HTTPBufferSize < mid.HTTPBufferSize && mid.HTTPBufferSize <= high.HTTPBufferSize) {
		t.Fatalf("HTTPBufferSize did not scale with RAM: low=%d mid=%d high=%d",
			low.HTTPBufferSize, mid.HTTPBufferSize, high.HTTPBufferSize)
	}
	if !(low.HTTPMaxIdleConns < mid.HTTPMaxIdleConns && mid.HTTPMaxIdleConns < high.HTTPMaxIdleConns) {
		t.Fatalf("HTTPMaxIdleConns did not scale with RAM/cores: low=%d mid=%d high=%d",
			low.HTTPMaxIdleConns, mid.HTTPMaxIdleConns, high.HTTPMaxIdleConns)
	}
	if !(low.StreamWindowSize <= mid.StreamWindowSize && mid.StreamWindowSize <= high.StreamWindowSize) {
		t.Fatalf("StreamWindowSize did not scale with RAM/cores: low=%d mid=%d high=%d",
			low.StreamWindowSize, mid.StreamWindowSize, high.StreamWindowSize)
	}

	// Tighter live available memory reduces cache budget and shortens GC interval on identical total RAM.
	ample := ComputeRuntimeProfile(1024<<20, 1024<<20, 900<<20, 2, 4096, 64)
	tight := ComputeRuntimeProfile(1024<<20, 1024<<20, 100<<20, 2, 4096, 64)
	if !(tight.DirCacheEntries < ample.DirCacheEntries) {
		t.Fatalf("expected tight free RAM to shrink cache entries: tight=%d ample=%d",
			tight.DirCacheEntries, ample.DirCacheEntries)
	}
	if !(tight.CacheGCInterval < ample.CacheGCInterval) {
		t.Fatalf("expected tight free RAM to sweep GC more frequently: tight=%v ample=%v",
			tight.CacheGCInterval, ample.CacheGCInterval)
	}

	for _, p := range []RuntimeProfile{tiny, low, mid, high} {
		if p.CacheShards < 1 || p.CacheShards&(p.CacheShards-1) != 0 {
			t.Fatalf("CacheShards must be a positive power of two, got %d", p.CacheShards)
		}
	}
	if !(tiny.CacheShards == 1 && high.CacheShards > mid.CacheShards) {
		t.Fatalf("CacheShards did not scale from 1 on 1-core low-RAM to multi-shard on high-end: tiny=%d mid=%d high=%d",
			tiny.CacheShards, mid.CacheShards, high.CacheShards)
	}
	if !(tiny.HertzMaxKeepBodySize < high.HertzMaxKeepBodySize) {
		t.Fatalf("HertzMaxKeepBodySize did not scale with RAM: tiny=%d high=%d",
			tiny.HertzMaxKeepBodySize, high.HertzMaxKeepBodySize)
	}
	if !(low.DBMaxOpenConns < high.DBMaxOpenConns && low.DBMaxIdleConns < high.DBMaxIdleConns) {
		t.Fatalf("DB pool bounds did not scale with RAM/cores: low=(%d,%d) high=(%d,%d)",
			low.DBMaxOpenConns, low.DBMaxIdleConns, high.DBMaxOpenConns, high.DBMaxIdleConns)
	}
}

func TestParseGoMemLimitAndDetectCeiling(t *testing.T) {
	if got, ok := ParseGoMemLimit("96MiB"); !ok || got != 96<<20 {
		t.Fatalf("ParseGoMemLimit(96MiB) = (%d, %v), want (%d, true)", got, ok, 96<<20)
	}
	if _, ok := ParseGoMemLimit("off"); ok {
		t.Fatal("ParseGoMemLimit(off) should return false")
	}
	if _, ok := ParseGoMemLimit(""); ok {
		t.Fatal("ParseGoMemLimit(\"\") should return false")
	}

	t.Setenv("GOMEMLIMIT", "96MiB")
	p := DetectRuntimeProfile()
	if p.EffectiveMemory > 96<<20 {
		t.Fatalf("expected DetectRuntimeProfile EffectiveMemory <= 96MiB under GOMEMLIMIT=96MiB, got %d", p.EffectiveMemory)
	}
	if p.AvailableMemory > p.EffectiveMemory {
		t.Fatalf("expected AvailableMemory (%d) <= EffectiveMemory (%d)", p.AvailableMemory, p.EffectiveMemory)
	}
}
