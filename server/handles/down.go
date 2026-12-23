package handles

import (
	"context"
	"errors"
	"net/http"
	stdpath "path"
	"slices"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/db"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/fs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/net"
	"github.com/OpenListTeam/OpenList/v4/internal/setting"
	"github.com/OpenListTeam/OpenList/v4/internal/stream"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/common/adaptor"
	log "github.com/sirupsen/logrus"
)

func shouldCountDownload(req *http.Request) bool {
	if req == nil || req.Method != http.MethodGet {
		return false
	}
	rangeHeader := strings.TrimSpace(req.Header.Get("Range"))
	return rangeHeader == "" || strings.HasPrefix(rangeHeader, "bytes=0-")
}

func Down(ctx context.Context, c *app.RequestContext) {
	rawPath := ctx.Value(conf.PathKey).(string)
	filename := stdpath.Base(rawPath)
	storage, err := fs.GetStorage(rawPath, &fs.GetStoragesArgs{})
	if err != nil {
		common.ErrorPage(c, err, 500)
		return
	}
	if common.ShouldProxy(storage, filename) {
		Proxy(ctx, c)
		return
	}
	link, _, err := fs.Link(ctx, rawPath, model.LinkArgs{
		IP:       c.ClientIP(),
		Header:   common.CompatHeader(c),
		Type:     c.Query("type"),
		Redirect: true,
	})
	if err != nil {
		common.ErrorPage(c, err, 500)
		return
	}
	redirect(c, link)
}

func Proxy(ctx context.Context, c *app.RequestContext) {
	rawPath := ctx.Value(conf.PathKey).(string)
	filename := stdpath.Base(rawPath)
	storage, err := fs.GetStorage(rawPath, &fs.GetStoragesArgs{})
	if err != nil {
		common.ErrorPage(c, err, 500)
		return
	}
	_, forceProxy := c.GetQuery("force")
	if forceProxy || canProxy(storage, filename) {
		if _, ok := c.GetQuery("d"); !ok {
			if url := common.GenerateDownProxyURL(storage.GetStorage(), rawPath); url != "" {
				if string(c.Request.Method()) == http.MethodGet {
					rangeHeader := strings.TrimSpace(string(c.GetHeader("Range")))
					if rangeHeader == "" || strings.HasPrefix(rangeHeader, "bytes=0-") {
						db.RecordDownload(1, 0)
					}
				}
				c.Redirect(302, []byte(url))
				return
			}
		}
		link, file, err := fs.Link(ctx, rawPath, model.LinkArgs{
			Header: common.CompatHeader(c),
			Type:   c.Query("type"),
		})
		if err != nil {
			common.ErrorPage(c, err, 500)
			return
		}
		proxy(ctx, c, link, file, storage.GetStorage().ProxyRange)
	} else {
		common.ErrorPage(c, errors.New("proxy not allowed"), 403)
		return
	}
}

func redirect(c *app.RequestContext, link *model.Link) {
	defer link.Close()
	var err error
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("Cache-Control", "max-age=0, no-cache, no-store, must-revalidate")
	if setting.GetBool(conf.ForwardDirectLinkParams) {
		req, reqErr := adaptor.GetCompatRequest(&c.Request)
		if reqErr == nil {
			query := req.URL.Query()
			for _, v := range conf.SlicesMap[conf.IgnoreDirectLinkParams] {
				query.Del(v)
			}
			link.URL, err = utils.InjectQuery(link.URL, query)
			if err != nil {
				common.ErrorPage(c, err, 500)
				return
			}
		}
	}
	if string(c.Request.Method()) == http.MethodGet {
		rangeHeader := strings.TrimSpace(string(c.GetHeader("Range")))
		if rangeHeader == "" || strings.HasPrefix(rangeHeader, "bytes=0-") {
			db.RecordDownload(1, 0)
		}
	}
	c.Redirect(302, []byte(link.URL))
}

func proxy(ctx context.Context, c *app.RequestContext, link *model.Link, file model.Obj, proxyRange bool) {
	defer link.Close()
	var err error
	if link.URL != "" && setting.GetBool(conf.ForwardDirectLinkParams) {
		req, reqErr := adaptor.GetCompatRequest(&c.Request)
		if reqErr == nil {
			query := req.URL.Query()
			for _, v := range conf.SlicesMap[conf.IgnoreDirectLinkParams] {
				query.Del(v)
			}
			link.URL, err = utils.InjectQuery(link.URL, query)
			if err != nil {
				common.ErrorPage(c, err, 500)
				return
			}
		}
	}
	if proxyRange {
		link = common.ProxyRange(ctx, link, file.GetSize())
	}

	var proxyErr error
	var written bool
	var writtenBytes int64
	downloadLimiter := common.GetDownloadLimiter(ctx)

	adaptor.HertzHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetW := w
		if downloadLimiter != nil {
			targetW = &common.InterceptResponseWriter{
				ResponseWriter: w,
				Writer: &stream.RateLimitWriter{
					Writer:  w,
					Limiter: downloadLimiter,
					Ctx:     r.Context(),
				},
			}
		}
		ww := &common.WrittenResponseWriter{ResponseWriter: targetW}
		proxyErr = common.Proxy(ww, r, link, file)
		written = ww.IsWritten()
		writtenBytes = ww.BytesWritten()
		if r.Method == http.MethodGet && written {
			var count int64
			if shouldCountDownload(r) {
				count = 1
			}
			db.RecordDownload(count, writtenBytes)
		}
		if proxyErr != nil && !written {
			if statusCode, ok := errs.UnwrapOrSelf(proxyErr).(net.HttpStatusCodeError); ok {
				http.Error(w, proxyErr.Error(), int(statusCode))
			} else {
				http.Error(w, proxyErr.Error(), http.StatusInternalServerError)
			}
		}
	}))(ctx, c)

	if proxyErr != nil && written {
		log.Errorf("%s %s local proxy error: %+v", string(c.Request.Method()), string(c.URI().Path()), proxyErr)
	}
}

func canProxy(storage driver.Driver, filename string) bool {
	if storage.Config().MustProxy() || storage.GetStorage().WebProxy || storage.GetStorage().WebdavProxyURL() {
		return true
	}
	if slices.Contains(conf.SlicesMap[conf.ProxyTypes], utils.Ext(filename)) {
		return true
	}
	if slices.Contains(conf.SlicesMap[conf.TextTypes], utils.Ext(filename)) {
		return true
	}
	return false
}
