package mem

import (
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
)

func TestMemoryGrowCheckWindowAndOverride(t *testing.T) {
	prevMin := conf.MinFreeMemory
	t.Cleanup(func() {
		conf.MinFreeMemory = prevMin
		conf.SetEffectiveMemoryTotal(0)
		activeMemWindow.Store(nil)
	})

	conf.SetEffectiveMemoryTotal(256 << 20)
	conf.MinFreeMemory = 32 << 20
	activeMemWindow.Store(nil)

	if err := MemoryGrowCheck(4 << 20); err != nil {
		t.Fatalf("expected initial reservation to succeed: %v", err)
	}
	w1 := activeMemWindow.Load()
	if w1 == nil {
		t.Fatal("expected active memory budget window to be published")
	}

	// Subsequent sequential reservations within TTL must reuse the same window
	// without re-probing /proc or /sys/fs/cgroup.
	for range 16 {
		if err := MemoryGrowCheck(64 << 10); err != nil {
			t.Fatalf("expected sequential reservation to succeed: %v", err)
		}
	}
	if activeMemWindow.Load() != w1 {
		t.Fatal("expected sequential reservations to reuse the active budget window")
	}

	// Lowering effective memory below MinFreeMemory must invalidate the cached window immediately.
	conf.SetEffectiveMemoryTotal(16 << 20)
	if err := MemoryGrowCheck(1 << 20); err == nil {
		t.Fatal("expected reservation to fail when effective memory < MinFreeMemory")
	}
}

func BenchmarkMemoryGrowCheckParallel(b *testing.B) {
	prevMin := conf.MinFreeMemory
	b.Cleanup(func() {
		conf.MinFreeMemory = prevMin
		conf.SetEffectiveMemoryTotal(0)
		activeMemWindow.Store(nil)
	})
	conf.SetEffectiveMemoryTotal(4 << 30)
	conf.MinFreeMemory = 64 << 20
	activeMemWindow.Store(nil)

	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			_ = MemoryGrowCheck(4096)
		}
	})
}
