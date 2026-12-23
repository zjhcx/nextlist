package handles

import (
	"context"
	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/db"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/cloudwego/hertz/pkg/app"
	hutils "github.com/cloudwego/hertz/pkg/common/utils"
)

func ListMySessions(ctx context.Context, c *app.RequestContext) {
	user := ctx.Value(conf.UserKey).(*model.User)
	sessions, err := db.ListUserSessions(user)
	if err != nil {
		common.ErrorResp(c, err, 500)
		return
	}
	currentID := ""
	if claims, err := common.ParseToken(string(c.GetHeader("Authorization"))); err == nil {
		currentID = claims.ID
	}
	common.SuccessResp(c, hutils.H{"sessions": sessions, "current_id": currentID})
}

func DeleteMySession(ctx context.Context, c *app.RequestContext) {
	var req struct {
		ID string `json:"id" binding:"required"`
	}
	if err := c.BindJSON(&req); err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	user := ctx.Value(conf.UserKey).(*model.User)
	if err := db.DeleteUserSession(user.ID, req.ID); err != nil {
		common.ErrorResp(c, err, 500)
		return
	}
	common.SuccessResp(c)
}

func DeleteOtherSessions(ctx context.Context, c *app.RequestContext) {
	claims, err := common.ParseToken(string(c.GetHeader("Authorization")))
	if err != nil {
		common.ErrorStrResp(c, "A login session is required", 403)
		return
	}
	user := ctx.Value(conf.UserKey).(*model.User)
	if err := db.DeleteOtherUserSessions(user.ID, claims.ID); err != nil {
		common.ErrorResp(c, err, 500)
		return
	}
	common.SuccessResp(c)
}
