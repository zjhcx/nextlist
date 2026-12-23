package middlewares

import (
	"context"
	"errors"
	"net/url"
	stdpath "path"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/cloudwego/hertz/pkg/app"
)

func FsUp(ctx context.Context, c *app.RequestContext) {
	path := string(c.GetHeader("File-Path"))
	path, err := url.PathUnescape(path)
	if err != nil {
		common.ErrorResp(c, err, 400)
		c.Abort()
		return
	}
	user := ctx.Value(conf.UserKey).(*model.User)
	path, err = user.JoinPath(path)
	if err != nil {
		common.ErrorResp(c, err, 403)
		return
	}
	parentPath := stdpath.Dir(path)
	parentMeta, err := op.GetNearestMeta(parentPath)
	if err != nil && !errors.Is(err, errs.MetaNotFound) {
		common.ErrorResp(c, err, 500, true)
		c.Abort()
		return
	}
	if !user.CanWriteContent() && !common.CanWriteContentBypassUserPerms(parentMeta, parentPath) {
		common.ErrorResp(c, errs.PermissionDenied, 403)
		c.Abort()
		return
	}
	if !common.CanWrite(user, parentMeta, parentPath) {
		common.ErrorResp(c, errs.PermissionDenied, 403)
		c.Abort()
		return
	}
	c.Next(ctx)
}
