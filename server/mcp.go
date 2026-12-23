package server

import (
	"context"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/OpenListTeam/OpenList/v4/server/mcp"
	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/route"
)

func MCP(g *route.RouterGroup) {
	if !conf.Conf.MCP.Enable {
		g.Any("/mcp", func(ctx context.Context, c *app.RequestContext) {
			common.ErrorStrResp(c, "MCP server is not enabled", 403)
		})
		return
	}
	mcp.Register(g)
}
