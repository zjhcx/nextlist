package handles

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/internal/cache"
	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/db"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/setting"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils/random"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/protocol"
	"github.com/coreos/go-oidc"
	"github.com/go-resty/resty/v2"
	"github.com/golang-jwt/jwt/v4"
	"golang.org/x/oauth2"
	"gorm.io/gorm"
)

const stateLength = 16
const stateExpire = time.Minute * 5
const ssoBindingExpire = time.Minute * 5
const ssoBindingCookie = "openlist_sso_binding"
const ssoBindingStatePurpose = "sso_binding_state"
const ssoBindingProofPurpose = "sso_binding_proof"

type ssoBindingClaims struct {
	Purpose       string `json:"purpose"`
	Method        string `json:"method"`
	SessionDigest string `json:"session_digest"`
	SsoID         string `json:"sso_id,omitempty"`
	jwt.RegisteredClaims
}

var stateCache = cache.NewMemCache[string](
	cache.WithShards[string](4),
	cache.WithMaxEntries[string](2048),
)

func _keyState(clientID, state string) string {
	return fmt.Sprintf("%s_%s", clientID, state)
}

func generateState(clientID, ip string) string {
	state := random.String(stateLength)
	stateCache.Set(_keyState(clientID, state), ip, cache.WithEx[string](stateExpire))
	return state
}

func verifyState(clientID, ip, state string) bool {
	value, ok := stateCache.Get(_keyState(clientID, state))
	return ok && value == ip
}

func ssoBindingSessionDigest(session string) string {
	digest := sha256.Sum256([]byte(session))
	return base64.RawURLEncoding.EncodeToString(digest[:])
}

func parseSSOBindingToken(ctx context.Context, c *app.RequestContext, rawToken, purpose string) (*ssoBindingClaims, error) {
	claims := &ssoBindingClaims{}
	token, err := jwt.ParseWithClaims(rawToken, claims, func(token *jwt.Token) (interface{}, error) {
		if token.Method != jwt.SigningMethodHS256 {
			return nil, errors.New("invalid SSO binding token algorithm")
		}
		return common.SecretKey, nil
	})
	if err != nil || !token.Valid || claims.ExpiresAt == nil || claims.Purpose != purpose ||
		claims.Method != "get_sso_id" || len(claims.SessionDigest) != 43 {
		return nil, errors.New("invalid or expired SSO binding token")
	}
	if (purpose == ssoBindingStatePurpose && claims.SsoID != "") ||
		(purpose == ssoBindingProofPurpose && claims.SsoID == "") {
		return nil, errors.New("invalid SSO binding token payload")
	}
	session := string(c.Cookie(ssoBindingCookie))
	if session == "" || ssoBindingSessionDigest(session) != claims.SessionDigest {
		return nil, errors.New("invalid SSO binding session")
	}
	return claims, nil
}

func generateSSOBindingToken(ctx context.Context, c *app.RequestContext, purpose, ssoID string) (string, error) {
	session := string(c.Cookie(ssoBindingCookie))
	expire := ssoBindingExpire
	if purpose == ssoBindingStatePurpose {
		session = random.String(32)
		expire = stateExpire
		c.SetCookie(
			ssoBindingCookie,
			session,
			int((stateExpire + ssoBindingExpire).Seconds()),
			path.Join(conf.URL.Path, "/api"),
			"",
			protocol.CookieSameSiteLaxMode,
			strings.HasPrefix(common.GetApiUrl(ctx), "https://"),
			true,
		)
	} else if session == "" {
		return "", errors.New("missing SSO binding session")
	}
	now := time.Now()
	claims := ssoBindingClaims{
		Purpose:       purpose,
		Method:        "get_sso_id",
		SessionDigest: ssoBindingSessionDigest(session),
		SsoID:         ssoID,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(now.Add(expire)),
			IssuedAt:  jwt.NewNumericDate(now),
			NotBefore: jwt.NewNumericDate(now),
		},
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(common.SecretKey)
}

// ssoTargetOrigin returns the origin that is allowed to receive the SSO result
// via postMessage. It honours the operator-configured sso_postmessage_origin so
// a frontend served from a different origin than the API can still receive the
// result; otherwise it falls back to the API origin, or "/" to restrict
// delivery to same-origin openers when that cannot be resolved.
func ssoTargetOrigin(ctx context.Context, c *app.RequestContext) string {
	if configured := setting.GetStr(conf.SSOPostMessageOrigin); configured != "" {
		if u, err := url.Parse(configured); err == nil &&
			(u.Scheme == "http" || u.Scheme == "https") &&
			u.Host != "" && u.User == nil &&
			(u.Path == "" || u.Path == "/") &&
			u.RawQuery == "" && u.Fragment == "" {
			return u.Scheme + "://" + u.Host
		}
	}
	u, err := url.Parse(common.GetApiUrl(ctx))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "/"
	}
	return u.Scheme + "://" + u.Host
}

// ssoPostMessage hands the SSO result back to the window that started the login.
// The target origin is pinned so that an arbitrary page cannot open the SSO
// endpoint in a popup and read the payload out of the message event.
func ssoPostMessage(ctx context.Context, c *app.RequestContext, payload map[string]string) {
	data, err := utils.Json.MarshalToString(payload)
	if err != nil {
		common.ErrorResp(c, err, 500)
		return
	}
	origin, err := utils.Json.MarshalToString(ssoTargetOrigin(ctx, c))
	if err != nil {
		common.ErrorResp(c, err, 500)
		return
	}
	html := fmt.Sprintf(`<!DOCTYPE html>
			<head></head>
			<body>
			<script>
			if (window.opener) { window.opener.postMessage(%s, %s) }
			window.close()
			</script>
			</body>`, data, origin)
	c.Data(200, "text/html; charset=utf-8", []byte(html))
}

func ssoRedirectUri(ctx context.Context, c *app.RequestContext, useCompatibility bool, method string) string {
	if useCompatibility {
		return common.GetApiUrl(ctx) + "/api/auth/" + method
	} else {
		return common.GetApiUrl(ctx) + "/api/auth/sso_callback" + "?method=" + method
	}
}

func SSOLoginRedirect(ctx context.Context, c *app.RequestContext) {
	method := c.Query("method")
	useCompatibility := setting.GetBool(conf.SSOCompatibilityMode)
	enabled := setting.GetBool(conf.SSOLoginEnabled)
	clientId := setting.GetStr(conf.SSOClientId)
	platform := setting.GetStr(conf.SSOLoginPlatform)
	var rUrl string
	if !enabled {
		common.ErrorStrResp(c, "Single sign-on is not enabled", 403)
		return
	}
	urlValues := url.Values{}
	if method == "" {
		common.ErrorStrResp(c, "no method provided", 400)
		return
	}
	redirectUri := ssoRedirectUri(ctx, c, useCompatibility, method)
	urlValues.Add("response_type", "code")
	urlValues.Add("redirect_uri", redirectUri)
	urlValues.Add("client_id", clientId)
	bindingState := ""
	var err error
	if method == "get_sso_id" {
		bindingState, err = generateSSOBindingToken(ctx, c, ssoBindingStatePurpose, "")
		if err != nil {
			common.ErrorResp(c, err, 500)
			return
		}
		urlValues.Add("state", bindingState)
	}
	switch platform {
	case "Github":
		rUrl = "https://github.com/login/oauth/authorize?"
		urlValues.Add("scope", "read:user")
	case "Microsoft":
		rUrl = "https://login.microsoftonline.com/common/oauth2/v2.0/authorize?"
		urlValues.Add("scope", "user.read")
		urlValues.Add("response_mode", "query")
	case "Google":
		rUrl = "https://accounts.google.com/o/oauth2/v2/auth?"
		urlValues.Add("scope", "https://www.googleapis.com/auth/userinfo.profile")
	case "Dingtalk":
		rUrl = "https://login.dingtalk.com/oauth2/auth?"
		urlValues.Add("scope", "openid")
		urlValues.Add("prompt", "consent")
		urlValues.Add("response_type", "code")
	case "Feishu":
		rUrl = "https://accounts.feishu.cn/open-apis/authen/v1/authorize?"
	case "Casdoor":
		endpoint := strings.TrimSuffix(setting.GetStr(conf.SSOEndpointName), "/")
		rUrl = endpoint + "/login/oauth/authorize?"
		urlValues.Add("scope", "profile")
		if bindingState == "" {
			urlValues.Add("state", endpoint)
		}
	case "OIDC":
		oauth2Config, err := GetOIDCClient(ctx, c, useCompatibility, redirectUri, method)
		if err != nil {
			common.ErrorStrResp(c, err.Error(), 400)
			return
		}
		if bindingState == "" {
			bindingState = generateState(clientId, c.ClientIP())
		}
		c.Redirect(http.StatusFound, []byte(oauth2Config.AuthCodeURL(bindingState)))
		return
	default:
		common.ErrorStrResp(c, "invalid platform", 400)
		return
	}
	c.Redirect(302, []byte(rUrl+urlValues.Encode()))
}

var (
	ssoClient     *resty.Client
	defaultSSOOne = sync.OnceValue(func() *resty.Client {
		return base.NewRestyClient()
	})
)

func getSSOClient() *resty.Client {
	if ssoClient != nil {
		return ssoClient
	}
	return defaultSSOOne()
}

func GetOIDCClient(ctx context.Context, c *app.RequestContext, useCompatibility bool, redirectUri, method string) (*oauth2.Config, error) {
	if redirectUri == "" {
		redirectUri = ssoRedirectUri(ctx, c, useCompatibility, method)
	}
	endpoint := setting.GetStr(conf.SSOEndpointName)
	provider, err := oidc.NewProvider(ctx, endpoint)
	if err != nil {
		return nil, err
	}
	clientId := setting.GetStr(conf.SSOClientId)
	clientSecret := setting.GetStr(conf.SSOClientSecret)
	extraScopes := []string{}
	if setting.GetStr(conf.SSOExtraScopes) != "" {
		extraScopes = strings.Split(setting.GetStr(conf.SSOExtraScopes), " ")
	}
	return &oauth2.Config{
		ClientID:     clientId,
		ClientSecret: clientSecret,
		RedirectURL:  redirectUri,

		// Discovery returns the OAuth2 endpoints.
		Endpoint: provider.Endpoint(),

		// "openid" is a required scope for OpenID Connect flows.
		Scopes: append([]string{oidc.ScopeOpenID, "profile"}, extraScopes...),
	}, nil
}

func autoRegister(username, userID string, err error) (*model.User, error) {
	if !errors.Is(err, gorm.ErrRecordNotFound) || !setting.GetBool(conf.SSOAutoRegister) {
		return nil, err
	}
	if username == "" {
		return nil, errors.New("cannot get username from SSO provider")
	}
	user := &model.User{
		ID:         0,
		Username:   username,
		Password:   random.String(16),
		Permission: int32(setting.GetInt(conf.SSODefaultPermission, 0)),
		BasePath:   setting.GetStr(conf.SSODefaultDir),
		Role:       0,
		Disabled:   false,
		SsoID:      userID,
	}
	if err = db.CreateUser(user); err != nil {
		if strings.Contains(err.Error(), "UNIQUE constraint failed") && strings.Contains(err.Error(), "username") {
			user.Username = user.Username + "_" + userID
			if err = db.CreateUser(user); err != nil {
				return nil, err
			}
		} else {
			return nil, err
		}
	}
	return user, nil
}

func parseJWT(p string) ([]byte, error) {
	parts := strings.Split(p, ".")
	if len(parts) < 2 {
		return nil, fmt.Errorf("oidc: malformed jwt, expected 3 parts got %d", len(parts))
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("oidc: malformed jwt payload: %v", err)
	}
	return payload, nil
}

func OIDCLoginCallback(ctx context.Context, c *app.RequestContext) {
	useCompatibility := setting.GetBool(conf.SSOCompatibilityMode)
	method := c.Query("method")
	if useCompatibility {
		method = path.Base(string(c.URI().Path()))
	}
	clientId := setting.GetStr(conf.SSOClientId)
	endpoint := setting.GetStr(conf.SSOEndpointName)
	provider, err := oidc.NewProvider(ctx, endpoint)
	if err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	oauth2Config, err := GetOIDCClient(ctx, c, useCompatibility, "", method)
	if err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	if method == "get_sso_id" {
		if _, err := parseSSOBindingToken(ctx, c, c.Query("state"), ssoBindingStatePurpose); err != nil {
			common.ErrorStrResp(c, "incorrect or expired state parameter", 400)
			return
		}
	} else if !verifyState(clientId, c.ClientIP(), c.Query("state")) {
		common.ErrorStrResp(c, "incorrect or expired state parameter", 400)
		return
	}
	oauth2Token, err := oauth2Config.Exchange(ctx, c.Query("code"))
	if err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	rawIDToken, ok := oauth2Token.Extra("id_token").(string)
	if !ok {
		common.ErrorStrResp(c, "no id_token found in oauth2 token", 400)
		return
	}
	verifier := provider.Verifier(&oidc.Config{
		ClientID: clientId,
	})
	_, err = verifier.Verify(ctx, rawIDToken)
	if err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	payload, err := parseJWT(rawIDToken)
	if err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	userID := utils.Json.Get(payload, setting.GetStr(conf.SSOOIDCUsernameKey, "name")).ToString()
	if userID == "" {
		common.ErrorStrResp(c, "cannot get username from OIDC provider", 400)
		return
	}
	if method == "get_sso_id" {
		bindingProof, err := generateSSOBindingToken(ctx, c, ssoBindingProofPurpose, userID)
		if err != nil {
			common.ErrorResp(c, err, 500)
			return
		}
		if useCompatibility {
			c.Redirect(302, []byte(common.GetApiUrl(ctx)+"/@manage?sso_id="+bindingProof))
			return
		}
		ssoPostMessage(ctx, c, map[string]string{"sso_id": bindingProof})
		return
	}
	if method == "sso_get_token" {
		user, err := db.GetUserBySSOID(userID)
		if err != nil {
			user, err = autoRegister(userID, userID, err)
			if err != nil {
				common.ErrorResp(c, err, 400)
				return
			}
		}
		token, err := common.GenerateToken(user, c)
		if err != nil {
			common.ErrorResp(c, err, 400)
			return
		}
		if useCompatibility {
			c.Redirect(302, []byte(common.GetApiUrl(ctx)+"/@login?token="+token))
			return
		}
		ssoPostMessage(ctx, c, map[string]string{"token": token})
		return
	}
}

func SSOLoginCallback(ctx context.Context, c *app.RequestContext) {
	enabled := setting.GetBool(conf.SSOLoginEnabled)
	usecompatibility := setting.GetBool(conf.SSOCompatibilityMode)
	if !enabled {
		common.ErrorResp(c, errors.New("sso login is disabled"), 500)
		return
	}
	argument := c.Query("method")
	if usecompatibility {
		argument = path.Base(string(c.URI().Path()))
	}
	if !slices.Contains([]string{"get_sso_id", "sso_get_token"}, argument) {
		common.ErrorResp(c, errors.New("invalid request"), 500)
		return
	}
	clientId := setting.GetStr(conf.SSOClientId)
	platform := setting.GetStr(conf.SSOLoginPlatform)
	clientSecret := setting.GetStr(conf.SSOClientSecret)
	var tokenUrl, userUrl, scope, authField string
	var idField, usernameField []interface{}
	additionalForm := make(map[string]string)
	switch platform {
	case "Github":
		tokenUrl = "https://github.com/login/oauth/access_token"
		userUrl = "https://api.github.com/user"
		authField = "code"
		scope = "read:user"
		idField = []interface{}{"id"}
		usernameField = []interface{}{"login"}
	case "Microsoft":
		tokenUrl = "https://login.microsoftonline.com/common/oauth2/v2.0/token"
		userUrl = "https://graph.microsoft.com/v1.0/me"
		additionalForm["grant_type"] = "authorization_code"
		scope = "user.read"
		authField = "code"
		idField = []interface{}{"id"}
		usernameField = []interface{}{"displayName"}
	case "Google":
		tokenUrl = "https://oauth2.googleapis.com/token"
		userUrl = "https://www.googleapis.com/oauth2/v1/userinfo"
		additionalForm["grant_type"] = "authorization_code"
		scope = "https://www.googleapis.com/auth/userinfo.profile"
		authField = "code"
		idField = []interface{}{"id"}
		usernameField = []interface{}{"name"}
	case "Dingtalk":
		tokenUrl = "https://api.dingtalk.com/v1.0/oauth2/userAccessToken"
		userUrl = "https://api.dingtalk.com/v1.0/contact/users/me"
		authField = "authCode"
		idField = []interface{}{"unionId"}
		usernameField = []interface{}{"nick"}
	case "Feishu":
		tokenUrl = "https://accounts.feishu.cn/oauth/v3/token"
		userUrl = "https://open.feishu.cn/open-apis/authen/v1/user_info"
		additionalForm["grant_type"] = "authorization_code"
		authField = "code"
		idField = []interface{}{"data", "open_id"}
		usernameField = []interface{}{"data", "name"}
	case "Casdoor":
		endpoint := strings.TrimSuffix(setting.GetStr(conf.SSOEndpointName), "/")
		tokenUrl = endpoint + "/api/login/oauth/access_token"
		userUrl = endpoint + "/api/userinfo"
		additionalForm["grant_type"] = "authorization_code"
		scope = "profile"
		authField = "code"
		idField = []interface{}{"sub"}
		usernameField = []interface{}{"preferred_username"}
	case "OIDC":
		OIDCLoginCallback(ctx, c)
		return
	default:
		common.ErrorStrResp(c, "invalid platform", 400)
		return
	}
	callbackCode := c.Query(authField)
	if callbackCode == "" {
		common.ErrorStrResp(c, "No code provided", 400)
		return
	}
	if argument == "get_sso_id" {
		if _, err := parseSSOBindingToken(ctx, c, c.Query("state"), ssoBindingStatePurpose); err != nil {
			common.ErrorStrResp(c, "incorrect or expired state parameter", 400)
			return
		}
	}
	var resp *resty.Response
	var err error
	client := getSSOClient()
	if platform == "Dingtalk" {
		resp, err = client.R().SetHeader("content-type", "application/json").SetHeader("Accept", "application/json").
			SetBody(map[string]string{
				"clientId":     clientId,
				"clientSecret": clientSecret,
				"code":         callbackCode,
				"grantType":    "authorization_code",
			}).
			Post(tokenUrl)
	} else {
		var redirect_uri string
		if usecompatibility {
			redirect_uri = common.GetApiUrl(ctx) + "/api/auth/" + argument
		} else {
			redirect_uri = common.GetApiUrl(ctx) + "/api/auth/sso_callback" + "?method=" + argument
		}
		formData := map[string]string{
			"client_id":     clientId,
			"client_secret": clientSecret,
			"code":          callbackCode,
			"redirect_uri":  redirect_uri,
		}
		if scope != "" {
			formData["scope"] = scope
		}
		resp, err = client.R().SetHeader("Accept", "application/json").
			SetFormData(formData).SetFormData(additionalForm).Post(tokenUrl)
	}
	if err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	if platform == "Dingtalk" {
		accessToken := utils.Json.Get(resp.Body(), "accessToken").ToString()
		resp, err = client.R().SetHeader("x-acs-dingtalk-access-token", accessToken).
			Get(userUrl)
	} else {
		accessToken := utils.Json.Get(resp.Body(), "access_token").ToString()
		resp, err = client.R().SetHeader("Authorization", "Bearer "+accessToken).
			Get(userUrl)
	}
	if err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	userID := utils.Json.Get(resp.Body(), idField...).ToString()
	if slices.Contains([]string{"", "0"}, userID) {
		common.ErrorResp(c, errors.New("error occurred"), 400)
		return
	}
	if argument == "get_sso_id" {
		bindingProof, err := generateSSOBindingToken(ctx, c, ssoBindingProofPurpose, userID)
		if err != nil {
			common.ErrorResp(c, err, 500)
			return
		}
		if usecompatibility {
			c.Redirect(302, []byte(common.GetApiUrl(ctx)+"/@manage?sso_id="+bindingProof))
			return
		}
		ssoPostMessage(ctx, c, map[string]string{"sso_id": bindingProof})
		return
	}
	username := utils.Json.Get(resp.Body(), usernameField...).ToString()
	user, err := db.GetUserBySSOID(userID)
	if err != nil {
		user, err = autoRegister(username, userID, err)
		if err != nil {
			common.ErrorResp(c, err, 400)
			return
		}
	}
	token, err := common.GenerateToken(user, c)
	if err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	if usecompatibility {
		c.Redirect(302, []byte(common.GetApiUrl(ctx)+"/@login?token="+token))
		return
	}
	ssoPostMessage(ctx, c, map[string]string{"token": token})
}
