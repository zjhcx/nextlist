package server

import (
	"context"
	"path"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/OpenListTeam/OpenList/v4/server/s3"
	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/common/adaptor"
	"github.com/cloudwego/hertz/pkg/route"
)

func S3(g *route.RouterGroup) {
	if !conf.Conf.S3.Enable {
		g.Any("/*path", func(ctx context.Context, c *app.RequestContext) {
			common.ErrorStrResp(c, "S3 server is not enabled", 403)
		})
		return
	}
	if conf.Conf.S3.Port != -1 {
		g.Any("/*path", func(ctx context.Context, c *app.RequestContext) {
			common.ErrorStrResp(c, "S3 server bound to single port", 403)
		})
		return
	}
	h, _ := s3.NewServer(context.Background())

	prefix := path.Join(conf.URL.Path, "/s3")
	g.Any("/*path", func(ctx context.Context, c *app.RequestContext) {
		adjustedPath := strings.TrimPrefix(string(c.URI().Path()), prefix)
		c.URI().SetPath(adjustedPath)
		adaptor.HertzHandler(h)(ctx, c)
	})
}

func S3Server(g *route.RouterGroup) {
	h, _ := s3.NewServer(context.Background())
	g.Any("/*path", adaptor.HertzHandler(h))
}
