package middlewares

import (
	"context"
	"fmt"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/cloudwego/hertz/pkg/app"
)

func ForceHttps(ctx context.Context, c *app.RequestContext) {
	if !common.IsTLS(c) {
		host := string(c.Host())
		host = strings.Replace(host, fmt.Sprintf(":%d", conf.Conf.Scheme.HttpPort), fmt.Sprintf(":%d", conf.Conf.Scheme.HttpsPort), 1)
		c.Redirect(302, []byte("https://"+host+string(c.Request.RequestURI())))
		c.Abort()
		return
	}
	c.Next(ctx)
}
