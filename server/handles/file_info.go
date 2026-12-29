package handles

import (
	"context"
	"errors"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/fileinfo"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/cloudwego/hertz/pkg/app"
)

type FsInfoReq struct {
	Path     string `json:"path" form:"path"`
	Password string `json:"password" form:"password"`
	Refresh  bool   `json:"refresh" form:"refresh"`
}

func FsInfoSplit(ctx context.Context, c *app.RequestContext) {
	var req FsInfoReq
	if err := c.BindAndValidate(&req); err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	if strings.HasPrefix(req.Path, "/@s") {
		common.ErrorStrResp(c, "file info is not supported for shared links yet", 400)
		return
	}
	user := ctx.Value(conf.UserKey).(*model.User)
	if user.IsGuest() && user.Disabled {
		common.ErrorStrResp(c, "Guest user is disabled, login please", 401)
		return
	}
	FsInfo(ctx, c, &req, user)
}

func FsInfo(ctx context.Context, c *app.RequestContext, req *FsInfoReq, user *model.User) {
	reqPath, err := user.JoinPath(req.Path)
	if err != nil {
		common.ErrorResp(c, err, 403)
		return
	}
	meta, err := op.GetNearestMeta(reqPath)
	if err != nil && !errors.Is(err, errs.MetaNotFound) {
		common.ErrorResp(c, err, 500, true)
		return
	}
	ctx = common.ContentWithValues(ctx, conf.MetaKey, meta)
	if !common.CanAccess(user, meta, reqPath, req.Password) {
		common.ErrorStrResp(c, "password is incorrect or you have no permission", 403)
		return
	}
	if req.Refresh {
		canRefresh := user.IsAdmin() || (common.CanWrite(user, meta, reqPath) && (user.CanWriteContent() || common.CanWriteContentBypassUserPerms(meta, reqPath)))
		if !canRefresh {
			common.ErrorStrResp(c, "Refresh without permission", 403)
			return
		}
	}

	res, err := fileinfo.Get(ctx, fileinfo.Request{
		Path:    reqPath,
		Refresh: req.Refresh,
		LinkArgs: model.LinkArgs{
			IP:     c.ClientIP(),
			Header: common.CompatHeader(c),
		},
	})
	if err != nil {
		common.ErrorResp(c, err, 500)
		return
	}
	common.SuccessResp(c, res)
}
