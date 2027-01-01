package bootstrap

import (
	"context"
	"errors"
	"testing"
	"time"

	"golang.org/x/time/rate"
)

func TestBlockBurstLimiterUnlimitedAndToggle(t *testing.T) {
	l := newBlockBurstLimiter(rate.Inf, 0)
	if !l.unlimited.Load() {
		t.Fatal("expected unlimited=true for rate.Inf")
	}
	if err := l.WaitN(context.Background(), 64*1024); err != nil {
		t.Fatalf("WaitN unlimited error: %v", err)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := l.WaitN(canceled, 16); !errors.Is(err, context.Canceled) {
		t.Fatalf("WaitN canceled = %v, want context.Canceled", err)
	}

	l.SetLimit(rate.Limit(1024))
	l.SetBurst(1024)
	if l.unlimited.Load() {
		t.Fatal("expected unlimited=false after SetLimit(1024)")
	}
	shortCtx, shortCancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
	defer shortCancel()
	if err := l.WaitN(shortCtx, 1024*1024); err == nil {
		t.Fatal("expected WaitN to enforce limit after SetLimit")
	}

	l.SetLimitAt(time.Now(), rate.Inf)
	if !l.unlimited.Load() {
		t.Fatal("expected unlimited=true after SetLimitAt(rate.Inf)")
	}
	if err := l.WaitN(context.Background(), 64*1024); err != nil {
		t.Fatalf("WaitN after restore error: %v", err)
	}
}

func BenchmarkBlockBurstLimiterUnlimited(b *testing.B) {
	l := newBlockBurstLimiter(rate.Inf, 0)
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		if err := l.WaitN(ctx, 32*1024); err != nil {
			b.Fatal(err)
		}
	}
}
