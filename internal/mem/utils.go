package mem

import (
	"errors"
	"fmt"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/pkg/singleflight"
)

var ErrNotEnoughMemory = errors.New("not enough memory")

const (
	memWindowTTL        = 250 * time.Millisecond
	memExhaustedRetryNS = int64(25 * time.Millisecond)
)

type memBudgetWindow struct {
	avail          atomic.Uint64
	effectiveTotal uint64
	probedAtNano   int64
	expiresAtNano  int64
}

var (
	activeMemWindow atomic.Pointer[memBudgetWindow]
	memProbeGroup   singleflight.Group[*memBudgetWindow]
)

func tryReserveFromWindow(w *memBudgetWindow, growSize, minFree, curEffective uint64, nowNano int64) (reserved bool, windowValid bool) {
	if w == nil || w.effectiveTotal != curEffective || nowNano >= w.expiresAtNano {
		return false, false
	}
	for {
		available := w.avail.Load()
		if available < growSize || available-growSize < minFree {
			if nowNano-w.probedAtNano >= memExhaustedRetryNS {
				return false, false
			}
			return false, true
		}
		if w.avail.CompareAndSwap(available, available-growSize) {
			return true, true
		}
	}
}

func MemoryGrowCheck(growSize uint64) error {
	minFree := conf.MinFreeMemory
	if minFree == 0 {
		return ErrNotEnoughMemory
	}
	curEffective := conf.GetEffectiveMemoryTotal()
	nowNano := time.Now().UnixNano()

	if ok, valid := tryReserveFromWindow(activeMemWindow.Load(), growSize, minFree, curEffective, nowNano); valid {
		if ok {
			return nil
		}
		return ErrNotEnoughMemory
	}

	prev := activeMemWindow.Load()
	w, err, _ := memProbeGroup.Do("probe", func() (*memBudgetWindow, error) {
		now := time.Now().UnixNano()
		if cur := activeMemWindow.Load(); cur != nil && cur != prev && cur.effectiveTotal == curEffective && now < cur.expiresAtNano {
			if cur.avail.Load() >= minFree {
				return cur, nil
			}
		}
		p := conf.DetectRuntimeProfile()
		if p.AvailableMemory < minFree {
			return nil, ErrNotEnoughMemory
		}
		win := &memBudgetWindow{
			effectiveTotal: p.EffectiveMemory,
			probedAtNano:   now,
			expiresAtNano:  now + int64(memWindowTTL),
		}
		win.avail.Store(p.AvailableMemory)
		activeMemWindow.Store(win)
		return win, nil
	})
	if err != nil {
		return err
	}
	nowNano = time.Now().UnixNano()
	if ok, _ := tryReserveFromWindow(w, growSize, minFree, w.effectiveTotal, nowNano); ok {
		return nil
	}
	return ErrNotEnoughMemory
}

func NewGuardedMemory(cap, max uint64) (m LinearMemory, err error) {
	if err := MemoryGrowCheck(cap); err != nil {
		return nil, err
	}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: %v", ErrNotEnoughMemory, r)
		}
	}()
	m, err = NewMemory(cap, max)
	if err != nil {
		return nil, err
	}
	if s, ok := m.(interface{ SetGrowCheck(GrowCheck) }); ok {
		s.SetGrowCheck(MemoryGrowCheck)
	}
	gm := &guardedMemory{LinearMemory: m}
	gm.cleanup = runtime.AddCleanup(gm, func(m LinearMemory) {
		m.Free()
	}, m)
	return gm, nil
}

type guardedMemory struct {
	LinearMemory
	cleanup runtime.Cleanup
}

func (s *guardedMemory) Reallocate(size uint64) (all []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: %v", ErrNotEnoughMemory, r)
		}
	}()
	return s.LinearMemory.Reallocate(size)
}

func (s *guardedMemory) Free() error {
	s.cleanup.Stop()
	return s.LinearMemory.Free()
}
