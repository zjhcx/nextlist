package middlewares

import (
	"context"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/cloudwego/hertz/pkg/app"
)

func SharingIdParse(ctx context.Context, c *app.RequestContext) {
	sid := c.Param("sid")
	ctx = common.ContentWithValues(ctx, conf.SharingIDKey, sid)
	c.Next(ctx)
}

func EmptyPathParse(ctx context.Context, c *app.RequestContext) {
	ctx = common.ContentWithValues(ctx, conf.PathKey, "/")
	c.Next(ctx)
}
