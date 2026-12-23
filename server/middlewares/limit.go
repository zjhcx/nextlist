package middlewares

import (
	"context"

	"github.com/OpenListTeam/OpenList/v4/internal/stream"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/cloudwego/hertz/pkg/app"
)

func MaxAllowed(n int) app.HandlerFunc {
	sem := make(chan struct{}, n)
	acquire := func() { sem <- struct{}{} }
	release := func() { <-sem }
	return func(ctx context.Context, c *app.RequestContext) {
		acquire()
		defer release()
		c.Next(ctx)
	}
}

func UploadRateLimiter(limiter stream.Limiter) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		if limiter != nil {
			ctx = common.WithUploadLimiter(ctx, limiter)
		}
		c.Next(ctx)
	}
}

func DownloadRateLimiter(limiter stream.Limiter) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		if limiter != nil {
			ctx = common.WithDownloadLimiter(ctx, limiter)
		}
		c.Next(ctx)
	}
}
