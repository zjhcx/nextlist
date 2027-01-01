package bootstrap

import (
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
)

func TestApplyAutoGoMemLimitRespectsEnv(t *testing.T) {
	t.Setenv("GOMEMLIMIT", "500MiB")
	p := conf.ComputeRuntimeProfile(256<<20, 256<<20, 192<<20, 1, 4096, 64)
	if got := applyAutoGoMemLimit(p); got != 0 {
		t.Fatalf("applyAutoGoMemLimit with GOMEMLIMIT set = %d, want 0", got)
	}
}

func TestApplyAutoGoMemLimitUsesProfile(t *testing.T) {
	t.Setenv("GOMEMLIMIT", "")
	p := conf.ComputeRuntimeProfile(512<<20, 512<<20, 384<<20, 2, 4096, 64)
	prev := applyAutoGoMemLimit(p)
	if prev != p.GoMemLimit {
		t.Fatalf("applyAutoGoMemLimit = %d, want %d", prev, p.GoMemLimit)
	}
	// Restore live host memory limit for subsequent tests in this process.
	applyAutoGoMemLimit(conf.RefreshRuntimeProfile())
}
