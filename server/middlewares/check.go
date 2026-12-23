package middlewares

import (
	"context"
	"slices"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/cloudwego/hertz/pkg/app"
)

func StoragesLoaded(ctx context.Context, c *app.RequestContext) {
	if !conf.StoragesLoaded {
		reqPath := string(c.URI().Path())
		if slices.Contains([]string{"", "/", "/favicon.ico"}, reqPath) {
			c.Next(ctx)
			return
		}
		paths := []string{"/assets", "/images", "/streamer", "/static"}
		for _, p := range paths {
			if strings.HasPrefix(reqPath, p) {
				c.Next(ctx)
				return
			}
		}
		select {
		case <-conf.StoragesLoadSignal():
		case <-ctx.Done():
			c.Abort()
			return
		}
	}
	ctx = common.ContentWithValues(ctx,
		conf.ApiUrlKey, common.GetApiUrlFromHertz(c),
	)
	c.Next(ctx)
}
