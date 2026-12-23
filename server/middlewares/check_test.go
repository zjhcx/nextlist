package middlewares

import (
	"context"
	"net/http"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/common/config"
	"github.com/cloudwego/hertz/pkg/common/ut"
	"github.com/cloudwego/hertz/pkg/route"
)

func TestStoragesLoadedAdmitsRequestOrigin(t *testing.T) {
	originalConf := conf.Conf
	originalLoaded := conf.StoragesLoaded
	t.Cleanup(func() {
		conf.Conf = originalConf
		conf.StoragesLoaded = originalLoaded
	})
	conf.StoragesLoaded = true

	router := route.NewEngine(config.NewOptions(nil))
	router.Use(StoragesLoaded)
	router.GET("/", func(ctx context.Context, c *app.RequestContext) {
		c.String(http.StatusOK, "%s", conf.GetApiUrl(ctx))
	})

	assertOrigin := func(name, siteURL, target string, header map[string]string, want string) {
		t.Run(name, func(t *testing.T) {
			conf.Conf = &conf.Config{SiteURL: siteURL}

			var headers []ut.Header
			for k, v := range header {
				headers = append(headers, ut.Header{Key: k, Value: v})
			}
			w := ut.PerformRequest(router, http.MethodGet, target, nil, headers...)
			if got := w.Result().Body(); string(got) != want {
				t.Fatalf("origin = %q, want %q", string(got), want)
			}
		})
	}

	assertOrigin(
		"configured site URL",
		"https://openlist.example/base/",
		"http://ignored.example/",
		nil,
		"https://openlist.example/base",
	)
	assertOrigin(
		"forwarded request",
		"",
		"http://internal.example/",
		map[string]string{
			"X-Forwarded-Proto": "https",
			"X-Forwarded-Host":  "public.example",
		},
		"https://public.example",
	)
}
