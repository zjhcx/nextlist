package handles

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/protocol"
	"github.com/go-resty/resty/v2"
)

const (
	feishuMockTokenResponse    = `{"code":0,"access_token":"u-test-token","expires_in":7200,"token_type":"Bearer"}`
	feishuMockUserInfoResponse = `{"code":0,"msg":"success","data":{"open_id":"ou_test_openid","name":"张三","en_name":"San Zhang"}}`
)

// setFeishuSSOSettings keeps the SSO settings in the setting cache so the
// handlers do not need an initialised database.
func setFeishuSSOSettings(t *testing.T) {
	t.Helper()
	oldSecretKey := common.SecretKey
	common.SecretKey = []byte("feishu-test-secret")
	oldURL := conf.URL
	conf.URL = &url.URL{Path: "/"}
	settings := map[string]string{
		conf.SSOLoginEnabled:      "true",
		conf.SSOLoginPlatform:     "Feishu",
		conf.SSOClientId:          "cli_test",
		conf.SSOClientSecret:      "secret_test",
		conf.SSOCompatibilityMode: "false",
		conf.SSOPostMessageOrigin: "",
	}
	for key, value := range settings {
		op.Cache.SetSetting(key, &model.SettingItem{Key: key, Value: value})
	}
	t.Cleanup(func() {
		common.SecretKey = oldSecretKey
		conf.URL = oldURL
		op.Cache.ClearAll()
	})
}

func feishuTestContext(apiUrl, rawURL string, cookies []*protocol.Cookie) (context.Context, *app.RequestContext) {
	ctx := context.Background()
	if apiUrl != "" {
		ctx = context.WithValue(ctx, conf.ApiUrlKey, apiUrl)
	}
	c := app.NewContext(0)
	c.Request.Header.SetMethod(http.MethodGet)
	c.Request.SetRequestURI(rawURL)
	for _, cookie := range cookies {
		c.Request.Header.SetCookie(string(cookie.Key()), string(cookie.Value()))
	}
	return ctx, c
}

type feishuRoundTripper struct {
	host string
}

func (rt feishuRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	cloned := req.Clone(req.Context())
	cloned.URL.Scheme = "http"
	cloned.URL.Host = rt.host
	return http.DefaultTransport.RoundTrip(cloned)
}

// installFeishuMockClient replaces the shared resty client so requests to
// accounts.feishu.cn and open.feishu.cn are served by the test server.
func installFeishuMockClient(t *testing.T, serverURL string) {
	t.Helper()
	u, err := url.Parse(serverURL)
	if err != nil {
		t.Fatalf("parse test server url: %v", err)
	}
	oldClient := ssoClient
	ssoClient = resty.New().SetRetryCount(0).SetTransport(feishuRoundTripper{host: u.Host})
	t.Cleanup(func() {
		ssoClient = oldClient
	})
}

func feishuTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/oauth/v3/token", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("token request method = %s, want POST", r.Method)
		}
		if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/x-www-form-urlencoded") {
			t.Errorf("token request content-type = %q, want form encoded", ct)
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse token request form: %v", err)
		}
		want := map[string]string{
			"grant_type":    "authorization_code",
			"client_id":     "cli_test",
			"client_secret": "secret_test",
			"code":          "feishu-code",
			"redirect_uri":  "https://openlist.example.com/api/auth/sso_callback?method=get_sso_id",
		}
		for key, value := range want {
			if got := r.PostForm.Get(key); got != value {
				t.Errorf("token form %s = %q, want %q", key, got, value)
			}
		}
		if _, ok := r.PostForm["scope"]; ok {
			t.Errorf("token form must not contain scope for Feishu")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, feishuMockTokenResponse)
	})
	mux.HandleFunc("/open-apis/authen/v1/user_info", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("user info request method = %s, want GET", r.Method)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer u-test-token" {
			t.Errorf("user info Authorization = %q, want bearer token", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, feishuMockUserInfoResponse)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

var ssoIDPattern = regexp.MustCompile(`"sso_id":"([^"]+)"`)

func ssoIDFromResponse(t *testing.T, body string) string {
	t.Helper()
	match := ssoIDPattern.FindStringSubmatch(body)
	if len(match) != 2 {
		t.Fatalf("no sso_id in response body: %s", body)
	}
	return match[1]
}

func TestFeishuAuthorizeRedirect(t *testing.T) {
	setFeishuSSOSettings(t)
	ctx, c := feishuTestContext("https://openlist.example.com", "/api/auth/sso?method=sso_get_token", nil)

	SSOLoginRedirect(ctx, c)

	if c.Response.StatusCode() != http.StatusFound {
		t.Fatalf("status = %d, want %d", c.Response.StatusCode(), http.StatusFound)
	}
	location, err := url.Parse(string(c.Response.Header.Peek("Location")))
	if err != nil {
		t.Fatalf("parse redirect location: %v", err)
	}
	if location.Scheme != "https" || location.Host != "accounts.feishu.cn" || location.Path != "/open-apis/authen/v1/authorize" {
		t.Errorf("redirect target = %s, want Feishu authorize endpoint", location)
	}
	query := location.Query()
	if got := query.Get("client_id"); got != "cli_test" {
		t.Errorf("client_id = %q, want %q", got, "cli_test")
	}
	if got := query.Get("response_type"); got != "code" {
		t.Errorf("response_type = %q, want %q", got, "code")
	}
	if got := query.Get("redirect_uri"); got != "https://openlist.example.com/api/auth/sso_callback?method=sso_get_token" {
		t.Errorf("redirect_uri = %q", got)
	}
	if got := query.Get("state"); got != "" {
		t.Errorf("state = %q, want no state for a login request", got)
	}
}

func TestFeishuBindingCallback(t *testing.T) {
	setFeishuSSOSettings(t)
	server := feishuTestServer(t)
	installFeishuMockClient(t, server.URL)

	ctx1, c1 := feishuTestContext("https://openlist.example.com", "/api/auth/sso?method=get_sso_id", nil)
	SSOLoginRedirect(ctx1, c1)
	if c1.Response.StatusCode() != http.StatusFound {
		t.Fatalf("redirect status = %d, want %d", c1.Response.StatusCode(), http.StatusFound)
	}
	location, err := url.Parse(string(c1.Response.Header.Peek("Location")))
	if err != nil {
		t.Fatalf("parse redirect location: %v", err)
	}
	state := location.Query().Get("state")
	if state == "" {
		t.Fatal("binding redirect must carry a state")
	}
	if got := location.Query().Get("redirect_uri"); got != "https://openlist.example.com/api/auth/sso_callback?method=get_sso_id" {
		t.Errorf("redirect_uri = %q", got)
	}
	var cookies []*protocol.Cookie
	c1.Response.Header.VisitAllCookie(func(key, value []byte) {
		ck := protocol.AcquireCookie()
		_ = ck.ParseBytes(value)
		cookies = append(cookies, ck)
	})
	if len(cookies) == 0 {
		t.Fatal("binding redirect must set the SSO binding cookie")
	}

	callbackURL := "/api/auth/sso_callback?method=get_sso_id&code=feishu-code&state=" + url.QueryEscape(state)
	ctx2, c2 := feishuTestContext("https://openlist.example.com", callbackURL, cookies)
	SSOLoginCallback(ctx2, c2)

	if c2.Response.StatusCode() != http.StatusOK {
		t.Fatalf("callback status = %d, body = %s", c2.Response.StatusCode(), string(c2.Response.Body()))
	}
	proof := ssoIDFromResponse(t, string(c2.Response.Body()))
	claims, err := parseSSOBindingToken(ctx2, c2, proof, ssoBindingProofPurpose)
	if err != nil {
		t.Fatalf("parse binding proof: %v", err)
	}
	if claims.SsoID != "ou_test_openid" {
		t.Errorf("sso id = %q, want the Feishu open_id", claims.SsoID)
	}
}

func TestFeishuCallbackRequiresCode(t *testing.T) {
	setFeishuSSOSettings(t)
	ctx, c := feishuTestContext("https://openlist.example.com", "/api/auth/sso_callback?method=sso_get_token", nil)

	SSOLoginCallback(ctx, c)

	if c.Response.StatusCode() != http.StatusOK {
		t.Fatalf("status = %d, want %d", c.Response.StatusCode(), http.StatusOK)
	}
	body := string(c.Response.Body())
	if !strings.Contains(body, "No code provided") {
		t.Errorf("body = %s, want missing code error", body)
	}
	if !strings.Contains(body, `"code":400`) {
		t.Errorf("body = %s, want error code 400", body)
	}
}
