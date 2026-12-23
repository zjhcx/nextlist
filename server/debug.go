package server

import (
	"context"
	"net/http"
	_ "net/http/pprof"
	"runtime"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/sign"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/OpenListTeam/OpenList/v4/server/middlewares"
	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/common/adaptor"
	"github.com/cloudwego/hertz/pkg/common/utils"
	"github.com/cloudwego/hertz/pkg/route"
)

func _pprof(g *route.RouterGroup) {
	g.Any("/*name", adaptor.HertzHandler(http.DefaultServeMux))
}

func debug(g *route.RouterGroup) {
	g.GET("/path/*path", middlewares.Down(sign.Verify), func(ctx context.Context, c *app.RequestContext) {
		rawPath := ctx.Value(conf.PathKey).(string)
		c.JSON(200, utils.H{
			"path": rawPath,
		})
	})
	g.GET("/hide_privacy", func(ctx context.Context, c *app.RequestContext) {
		common.ErrorStrResp(c, "This is ip: 1.1.1.1", 400)
	})
	g.GET("/gc", func(ctx context.Context, c *app.RequestContext) {
		runtime.GC()
		c.String(http.StatusOK, "ok")
	})
	_pprof(g.Group("/pprof"))
}
