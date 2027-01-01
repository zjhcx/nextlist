package handles

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image/png"

	"github.com/OpenListTeam/OpenList/v4/internal/cache"
	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/db"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/cloudwego/hertz/pkg/app"
	hutils "github.com/cloudwego/hertz/pkg/common/utils"
	"github.com/pquerna/otp/totp"
	"gorm.io/gorm"
)

type LoginReq struct {
	Username string `json:"username" binding:"required"`
	Password string `json:"password"`
	OtpCode  string `json:"otp_code"`
}

// Login Deprecated
func Login(ctx context.Context, c *app.RequestContext) {
	var req LoginReq
	if err := c.BindAndValidate(&req); err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	req.Password = model.StaticHash(req.Password)
	loginHash(ctx, c, &req)
}

// LoginHash login with password hashed by sha256
func LoginHash(ctx context.Context, c *app.RequestContext) {
	var req LoginReq
	if err := c.BindAndValidate(&req); err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	loginHash(ctx, c, &req)
}

func loginHash(ctx context.Context, c *app.RequestContext, req *LoginReq) {
	// check count of login
	ip := c.ClientIP()
	count, ok := model.LoginCache.Get(ip)
	if ok && count >= model.DefaultMaxAuthRetries {
		// 被拒时不能再续期：自动重试的客户端（如凭据失效的 Web 轮询）
		// 会每来一次就刷新锁定窗口，把自己永久锁死。锁定窗口只在计数时设定。
		common.ErrorStrResp(c, model.TooManyAttempts, 429)
		return
	}
	// check username
	user, err := op.GetUserByName(req.Username)
	if err != nil {
		failure := common.ErrorUserLookupResp(c, err)
		if failure.CountAsAuthFailure {
			model.LoginCache.Set(ip, count+1, cache.WithEx[int](model.DefaultLockDuration))
		}
		return
	}
	// validate password hash
	if err := user.ValidatePwdStaticHash(req.Password); err != nil {
		common.ErrorStrResp(c, model.InvalidUsernameOrPassword, 401)
		model.LoginCache.Set(ip, count+1, cache.WithEx[int](model.DefaultLockDuration))
		return
	}
	// check 2FA
	if user.OtpSecret != "" {
		if !totp.Validate(req.OtpCode, user.OtpSecret) {
			// 402 - need opt
			common.ErrorStrResp(c, model.Invalid2FACode, 402)
			model.LoginCache.Set(ip, count+1, cache.WithEx[int](model.DefaultLockDuration))
			return
		}
	}
	// generate token
	token, err := common.GenerateToken(user, c)
	if err != nil {
		common.ErrorResp(c, err, 500, true)
		return
	}
	common.SuccessResp(c, hutils.H{"token": token})
	model.LoginCache.Del(ip)
}

type UserResp struct {
	model.User
	Otp bool `json:"otp"`
}

// CurrentUser get current user by token
// if token is empty, return guest user
func CurrentUser(ctx context.Context, c *app.RequestContext) {
	user := ctx.Value(conf.UserKey).(*model.User)
	userResp := UserResp{
		User: *user,
	}
	userResp.Password = ""
	if userResp.OtpSecret != "" {
		userResp.Otp = true
	}
	common.SuccessResp(c, userResp)
}

func UpdateCurrent(ctx context.Context, c *app.RequestContext) {
	var req model.User
	if err := c.BindAndValidate(&req); err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	user := ctx.Value(conf.UserKey).(*model.User)
	if user.IsGuest() {
		common.ErrorStrResp(c, model.GuestCannotUpdateProfile, 403)
		return
	}
	ssoID := req.SsoID
	if req.SsoID != "" && req.SsoID != user.SsoID {
		claims, err := parseSSOBindingToken(ctx, c, req.SsoID, ssoBindingProofPurpose)
		if err != nil {
			common.ErrorStrResp(c, "invalid or expired SSO binding proof", 400)
			return
		}
		boundUser, err := db.GetUserBySSOID(claims.SsoID)
		if err == nil && boundUser.ID != user.ID {
			common.ErrorStrResp(c, "SSO account is already bound to another user", 409)
			return
		}
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			common.ErrorResp(c, err, 500)
			return
		}
		ssoID = claims.SsoID
	}
	user.Username = req.Username
	if req.Password != "" {
		user.SetPassword(req.Password)
	}
	user.SsoID = ssoID
	if err := op.UpdateUser(user); err != nil {
		common.ErrorResp(c, err, 500)
	} else {
		common.SuccessResp(c)
	}
}

func Generate2FA(ctx context.Context, c *app.RequestContext) {
	user := ctx.Value(conf.UserKey).(*model.User)
	if user.IsGuest() {
		common.ErrorStrResp(c, model.GuestCannotGenerate2FA, 403)
		return
	}
	key, err := totp.Generate(totp.GenerateOpts{
		Issuer:      "OpenList",
		AccountName: user.Username,
	})
	if err != nil {
		common.ErrorResp(c, err, 500)
		return
	}
	img, err := key.Image(400, 400)
	if err != nil {
		common.ErrorResp(c, err, 500)
		return
	}
	// to base64
	var buf bytes.Buffer
	png.Encode(&buf, img)
	b64 := base64.StdEncoding.EncodeToString(buf.Bytes())
	common.SuccessResp(c, hutils.H{
		"qr":     "data:image/png;base64," + b64,
		"secret": key.Secret(),
	})
}

type Verify2FAReq struct {
	Code   string `json:"code" binding:"required"`
	Secret string `json:"secret" binding:"required"`
}

func Verify2FA(ctx context.Context, c *app.RequestContext) {
	var req Verify2FAReq
	if err := c.BindAndValidate(&req); err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	user := ctx.Value(conf.UserKey).(*model.User)
	if user.IsGuest() {
		common.ErrorStrResp(c, model.GuestCannotGenerate2FA, 403)
		return
	}
	if !totp.Validate(req.Code, req.Secret) {
		common.ErrorStrResp(c, model.Invalid2FACode, 400)
		return
	}
	user.OtpSecret = req.Secret
	if err := op.UpdateUser(user); err != nil {
		common.ErrorResp(c, err, 500)
	} else {
		common.SuccessResp(c)
	}
}

func LogOut(ctx context.Context, c *app.RequestContext) {
	err := common.InvalidateToken(string(c.GetHeader("Authorization")))
	if err != nil {
		common.ErrorResp(c, err, 500)
	} else {
		common.SuccessResp(c)
	}
}
