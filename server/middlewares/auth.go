package middlewares

import (
	"context"
	"crypto/subtle"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/internal/setting"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/cloudwego/hertz/pkg/app"
	log "github.com/sirupsen/logrus"
)

// Auth is a middleware that checks if the user is logged in.
// if token is empty, set user to guest
func Auth(allowDisabledGuest bool) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		rawToken := c.Request.Header.Peek("Authorization")
		if len(rawToken) == 0 {
			guest, err := op.GetGuest()
			if err != nil {
				common.ErrorDatabaseOrInternal(c, err)
				return
			}
			if !allowDisabledGuest && guest.Disabled {
				common.ErrorStrResp(c, "Guest user is disabled, login please", 401)
				c.Abort()
				return
			}
			ctx = context.WithValue(ctx, conf.UserKey, guest)
			if log.IsLevelEnabled(log.DebugLevel) {
				log.Debugf("use empty token: id=%d username=%s", guest.ID, guest.Username)
			}
			c.Next(ctx)
			return
		}
		adminToken := setting.GetStr(conf.Token)
		if adminToken != "" && len(rawToken) == len(adminToken) && subtle.ConstantTimeCompare(rawToken, []byte(adminToken)) == 1 {
			admin, err := op.GetAdmin()
			if err != nil {
				common.ErrorDatabaseOrInternal(c, err)
				return
			}
			ctx = context.WithValue(ctx, conf.UserKey, admin)
			if log.IsLevelEnabled(log.DebugLevel) {
				log.Debugf("use admin token: id=%d username=%s", admin.ID, admin.Username)
			}
			c.Next(ctx)
			return
		}
		token := string(rawToken)
		userClaims, err := common.ParseToken(token)
		if err != nil {
			common.ErrorResp(c, err, 401)
			c.Abort()
			return
		}
		user, err := op.GetUserByName(userClaims.Username)
		if err != nil {
			common.ErrorUserLookupResp(c, err)
			return
		}
		// validate password timestamp
		if userClaims.PwdTS != user.PwdTS {
			common.ErrorStrResp(c, "Password has been changed, login please", 401)
			c.Abort()
			return
		}
		if user.Disabled {
			common.ErrorStrResp(c, "Current user is disabled, replace please", 401)
			c.Abort()
			return
		}
		ctx = context.WithValue(ctx, conf.UserKey, user)
		if log.IsLevelEnabled(log.DebugLevel) {
			log.Debugf("use login token: id=%d username=%s", user.ID, user.Username)
		}
		c.Next(ctx)
	}
}

// Authn is Auth that also allows a disabled guest user.
var Authn = Auth(true)

func AuthNotGuest(ctx context.Context, c *app.RequestContext) {
	user := ctx.Value(conf.UserKey).(*model.User)
	if user.IsGuest() {
		common.ErrorStrResp(c, "You are a guest", 403)
		c.Abort()
	} else {
		c.Next(ctx)
	}
}

func AuthAdmin(ctx context.Context, c *app.RequestContext) {
	user := ctx.Value(conf.UserKey).(*model.User)
	if !user.IsAdmin() {
		common.ErrorStrResp(c, "You are not an admin", 403)
		c.Abort()
	} else {
		c.Next(ctx)
	}
}
