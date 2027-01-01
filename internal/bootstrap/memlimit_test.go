package bootstrap

import "testing"

func TestParseCgroupMemoryLimit(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  uint64
		ok    bool
	}{
		{name: "cgroup v2 max", input: "max\n", want: 0, ok: false},
		{name: "empty", input: "  \n", want: 0, ok: false},
		{name: "invalid", input: "abc", want: 0, ok: false},
		{name: "zero", input: "0", want: 0, ok: false},
		{name: "cgroup v1 sentinel", input: "9223372036854771712\n", want: 0, ok: false},
		{name: "512 MiB", input: "536870912\n", want: 512 << 20, ok: true},
		{name: "256 MiB", input: "268435456", want: 256 << 20, ok: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parseCgroupMemoryLimit(tt.input)
			if ok != tt.ok || got != tt.want {
				t.Fatalf("parseCgroupMemoryLimit(%q) = (%d, %v), want (%d, %v)", tt.input, got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestComputeGoMemLimit(t *testing.T) {
	tests := []struct {
		name      string
		effective uint64
		want      int64
	}{
		{name: "zero", effective: 0, want: 0},
		{name: "tiny 32 MiB", effective: 32 << 20, want: 24 << 20},
		{name: "floor at 64 MiB", effective: 72 << 20, want: 64 << 20},
		{name: "256 MiB uses 75%", effective: 256 << 20, want: 192 << 20},
		{name: "512 MiB uses 75%", effective: 512 << 20, want: 384 << 20},
		{name: "1 GiB uses 80%", effective: 1024 << 20, want: (1024 << 20) * 80 / 100},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := computeGoMemLimit(tt.effective); got != tt.want {
				t.Fatalf("computeGoMemLimit(%d) = %d, want %d", tt.effective, got, tt.want)
			}
		})
	}
}

func TestApplyAutoGoMemLimitRespectsEnv(t *testing.T) {
	t.Setenv("GOMEMLIMIT", "500MiB")
	if got := applyAutoGoMemLimit(256 << 20); got != 0 {
		t.Fatalf("applyAutoGoMemLimit with GOMEMLIMIT set = %d, want 0", got)
	}
}
