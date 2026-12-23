package middlewares

import (
	"context"
	"errors"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/internal/setting"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/cloudwego/hertz/pkg/app"
)

func PathParse(ctx context.Context, c *app.RequestContext) {
	rawPath := parsePath(c.Param("path"))
	ctx = common.ContentWithValues(ctx, conf.PathKey, rawPath)
	c.Next(ctx)
}

func Down(verifyFunc func(string, string) error) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		rawPath := ctx.Value(conf.PathKey).(string)
		meta, err := op.GetNearestMeta(rawPath)
		if err != nil && !errors.Is(err, errs.MetaNotFound) {
			common.ErrorPage(c, err, 500, true)
			return
		}
		ctx = common.ContentWithValues(ctx, conf.MetaKey, meta)
		// verify sign
		if needSign(meta, rawPath) {
			s := c.Query("sign")
			err = verifyFunc(rawPath, strings.TrimSuffix(s, "/"))
			if err != nil {
				common.ErrorPage(c, err, 401)
				c.Abort()
				return
			}
		}
		c.Next(ctx)
	}
}

// TODO: implement
// path maybe contains # ? etc.
func parsePath(path string) string {
	return utils.FixAndCleanPath(path)
}

func needSign(meta *model.Meta, path string) bool {
	if setting.GetBool(conf.SignAll) {
		return true
	}
	if common.IsStorageSignEnabled(path) {
		return true
	}
	if meta == nil || meta.Password == "" {
		return false
	}
	if !meta.PSub && !common.MetaCoversPath(meta.Path, path, false) {
		return false
	}
	return true
}
