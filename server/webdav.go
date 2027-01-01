package server

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"path"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/internal/setting"
	"github.com/OpenListTeam/OpenList/v4/internal/stream"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/OpenListTeam/OpenList/v4/server/middlewares"
	"github.com/OpenListTeam/OpenList/v4/server/webdav"
	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/route"
	log "github.com/sirupsen/logrus"
)

var handler *webdav.Handler

func WebDav(dav *route.RouterGroup) {
	handler = &webdav.Handler{
		Prefix:     path.Join(conf.URL.Path, "/dav"),
		LockSystem: webdav.NewMemLS(),
		Logger: func(request *http.Request, err error) {
			log.Errorf("%s %s %+v", request.Method, request.URL.Path, err)
		},
	}
	dav.Use(WebDAVAuth)
	uploadLimiter := middlewares.UploadRateLimiter(stream.ClientUploadLimit)
	downloadLimiter := middlewares.DownloadRateLimiter(stream.ClientDownloadLimit)
	dav.Any("/*path", uploadLimiter, downloadLimiter, ServeWebDAV)
	dav.Any("", uploadLimiter, downloadLimiter, ServeWebDAV)
	dav.Handle("PROPFIND", "/*path", ServeWebDAV)
	dav.Handle("PROPFIND", "", ServeWebDAV)
	dav.Handle("MKCOL", "/*path", ServeWebDAV)
	dav.Handle("LOCK", "/*path", ServeWebDAV)
	dav.Handle("UNLOCK", "/*path", ServeWebDAV)
	dav.Handle("PROPPATCH", "/*path", ServeWebDAV)
	dav.Handle("COPY", "/*path", ServeWebDAV)
	dav.Handle("MOVE", "/*path", ServeWebDAV)
}

func ServeWebDAV(ctx context.Context, c *app.RequestContext) {
	if handler != nil && handler.ServeHertzPropfind(ctx, c) {
		return
	}
	common.HertzServeHTTP(ctx, c, handler)
}

func parseBasicAuth(auth string) (username, password string, ok bool) {
	const prefix = "Basic "
	if len(auth) < len(prefix) || !strings.EqualFold(auth[:len(prefix)], prefix) {
		return "", "", false
	}
	decoded, err := base64.StdEncoding.DecodeString(auth[len(prefix):])
	if err != nil {
		return "", "", false
	}
	cs := string(decoded)
	username, password, ok = strings.Cut(cs, ":")
	if !ok {
		return "", "", false
	}
	return username, password, true
}

func WebDAVAuth(ctx context.Context, c *app.RequestContext) {
	ip := c.ClientIP()
	method := string(c.Request.Method())
	count, cok := model.LoginCache.Get(ip)
	if cok && count >= model.DefaultMaxAuthRetries {
		if method == "OPTIONS" {
			guest, _ := op.GetGuest()
			ctx = context.WithValue(ctx, conf.UserKey, guest)
			c.Next(ctx)
			return
		}
		c.Status(http.StatusTooManyRequests)
		c.Abort()
		model.LoginCache.Expire(ip, model.DefaultLockDuration)
		return
	}
	authHeader := string(c.GetHeader("Authorization"))
	username, password, ok := parseBasicAuth(authHeader)
	if !ok {
		if log.IsLevelEnabled(log.DebugLevel) {
			log.Debugf("[webdav auth] token: %s", authHeader)
		}
		if strings.HasPrefix(authHeader, "Bearer") {
			bt := strings.TrimPrefix(authHeader, "Bearer ")
			token := setting.GetStr(conf.Token)
			if token != "" && subtle.ConstantTimeCompare([]byte(bt), []byte(token)) == 1 {
				admin, err := op.GetAdmin()
				if err != nil {
					log.Errorf("[webdav auth] failed get admin user: %+v", err)
					status := http.StatusInternalServerError
					if errs.IsDatabaseBusy(err) {
						status = http.StatusServiceUnavailable
					}
					c.Status(status)
					c.Abort()
					return
				}
				ctx = context.WithValue(ctx, conf.UserKey, admin)
				c.Next(ctx)
				return
			}
		}
		if method == "OPTIONS" {
			guest, _ := op.GetGuest()
			ctx = context.WithValue(ctx, conf.UserKey, guest)
			c.Next(ctx)
			return
		}
		c.Header("WWW-Authenticate", `Basic realm="openlist"`)
		c.Status(http.StatusUnauthorized)
		c.Abort()
		return
	}
	user, err := tryLogin(username, password)
	if err != nil {
		if method == "OPTIONS" {
			guest, _ := op.GetGuest()
			ctx = context.WithValue(ctx, conf.UserKey, guest)
			c.Next(ctx)
			return
		}
		failure := common.ClassifyAuthError(err)
		if failure.CountAsAuthFailure {
			model.LoginCache.Set(ip, count+1)
		}
		status := http.StatusUnauthorized
		switch failure.Code {
		case 503:
			status = http.StatusServiceUnavailable
		case 500:
			status = http.StatusInternalServerError
		}
		if errs.IsDatabaseBusy(err) {
			log.Errorf("[webdav auth] database busy during login: %+v", err)
		} else if failure.Code == 500 {
			log.Errorf("[webdav auth] login failed: %+v", err)
		}
		c.Status(status)
		c.Abort()
		return
	}
	if cok {
		model.LoginCache.Del(ip)
	}
	if user.Disabled || !user.CanWebdavRead() {
		if method == "OPTIONS" {
			guest, _ := op.GetGuest()
			ctx = context.WithValue(ctx, conf.UserKey, guest)
			c.Next(ctx)
			return
		}
		c.Status(http.StatusForbidden)
		c.Abort()
		return
	}
	if (method == "PUT" || method == "MKCOL" || method == "MOVE" || method == "COPY" || method == "DELETE" || method == "PROPPATCH") && !user.CanWebdavManage() {
		c.Status(http.StatusForbidden)
		c.Abort()
		return
	}
	ctx = context.WithValue(ctx, conf.UserKey, user)
	if user.IsGuest() && password != "" {
		ctx = context.WithValue(ctx, conf.MetaPassKey, password)
	}
	c.Next(ctx)
}

func tryLogin(username, password string) (*model.User, error) {
	user, err := op.GetUserByName(username)
	if err == nil {
		err = user.ValidateRawPassword(password)
		if err != nil && setting.GetBool(conf.LdapLoginEnabled) && user.AllowLdap {
			err = common.HandleLdapLogin(username, password)
		}
	} else if canLdapAutoRegister(err) && setting.GetBool(conf.LdapLoginEnabled) && model.CanWebdavRead(int32(setting.GetInt(conf.LdapDefaultPermission, 0))) {
		user, err = tryLdapLoginAndRegister(username, password)
	}
	return user, err
}
