package bootstrap

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/internal/setting"
	"github.com/OpenListTeam/OpenList/v4/internal/stream"
	"golang.org/x/time/rate"
)

type blockBurstLimiter struct {
	*rate.Limiter
	unlimited atomic.Bool
}

func newBlockBurstLimiter(limit rate.Limit, burst int) *blockBurstLimiter {
	l := &blockBurstLimiter{
		Limiter: rate.NewLimiter(limit, burst),
	}
	l.unlimited.Store(limit == rate.Inf)
	return l
}

func (l *blockBurstLimiter) SetLimit(newLimit rate.Limit) {
	l.unlimited.Store(newLimit == rate.Inf)
	l.Limiter.SetLimit(newLimit)
}

func (l *blockBurstLimiter) SetLimitAt(t time.Time, newLimit rate.Limit) {
	l.unlimited.Store(newLimit == rate.Inf)
	l.Limiter.SetLimitAt(t, newLimit)
}

func (l *blockBurstLimiter) WaitN(ctx context.Context, total int) error {
	if l.unlimited.Load() {
		return ctx.Err()
	}
	for total > 0 {
		n := l.Burst()
		if l.Limiter.Limit() == rate.Inf || n > total {
			n = total
		}
		err := l.Limiter.WaitN(ctx, n)
		if err != nil {
			return err
		}
		total -= n
	}
	return nil
}

func streamFilterNegative(limit int) (rate.Limit, int) {
	if limit < 0 {
		return rate.Inf, 0
	}
	return rate.Limit(limit) * 1024.0, limit * 1024
}

func initLimiter(limiter *stream.Limiter, s string) {
	clientDownLimit, burst := streamFilterNegative(setting.GetInt(s, -1))
	*limiter = newBlockBurstLimiter(clientDownLimit, burst)
	op.RegisterSettingChangingCallback(func() {
		newLimit, newBurst := streamFilterNegative(setting.GetInt(s, -1))
		(*limiter).SetLimit(newLimit)
		(*limiter).SetBurst(newBurst)
	})
}

func InitStreamLimit() {
	initLimiter(&stream.ClientDownloadLimit, conf.StreamMaxClientDownloadSpeed)
	initLimiter(&stream.ClientUploadLimit, conf.StreamMaxClientUploadSpeed)
	initLimiter(&stream.ServerDownloadLimit, conf.StreamMaxServerDownloadSpeed)
	initLimiter(&stream.ServerUploadLimit, conf.StreamMaxServerUploadSpeed)
}
