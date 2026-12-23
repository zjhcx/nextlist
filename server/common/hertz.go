package common

import (
	"context"
	"net/http"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/stream"
	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/common/adaptor"
	"github.com/cloudwego/hertz/pkg/network"
)

type (
	uploadLimiterCtxKey   struct{}
	downloadLimiterCtxKey struct{}
)

// WithUploadLimiter attaches an upload rate limiter to ctx so handlers and
// net/http adaptors can throttle request body reads.
func WithUploadLimiter(ctx context.Context, limiter stream.Limiter) context.Context {
	return context.WithValue(ctx, uploadLimiterCtxKey{}, limiter)
}

// GetUploadLimiter returns the upload rate limiter stored in ctx, if any.
func GetUploadLimiter(ctx context.Context) stream.Limiter {
	if l, ok := ctx.Value(uploadLimiterCtxKey{}).(stream.Limiter); ok {
		return l
	}
	return nil
}

// WithDownloadLimiter attaches a download rate limiter to ctx so handlers and
// net/http adaptors can throttle response body writes.
func WithDownloadLimiter(ctx context.Context, limiter stream.Limiter) context.Context {
	return context.WithValue(ctx, downloadLimiterCtxKey{}, limiter)
}

// GetDownloadLimiter returns the download rate limiter stored in ctx, if any.
func GetDownloadLimiter(ctx context.Context) stream.Limiter {
	if l, ok := ctx.Value(downloadLimiterCtxKey{}).(stream.Limiter); ok {
		return l
	}
	return nil
}

// IsTLS reports whether the Hertz request arrived over a TLS connection.
func IsTLS(c *app.RequestContext) bool {
	if c == nil {
		return false
	}
	if _, ok := c.GetConn().(network.ConnTLSer); ok {
		return true
	}
	return strings.EqualFold(string(c.URI().Scheme()), "https")
}

// CompatHeader copies Hertz request headers into a standard http.Header.
func CompatHeader(c *app.RequestContext) http.Header {
	h := make(http.Header)
	c.Request.Header.VisitAll(func(k, v []byte) {
		h.Add(string(k), string(v))
	})
	return h
}

// CompatRequest builds a *http.Request suitable for helpers that expect net/http.
func CompatRequest(ctx context.Context, c *app.RequestContext) (*http.Request, error) {
	req, err := adaptor.GetCompatRequest(&c.Request)
	if err != nil {
		return nil, err
	}
	req = req.WithContext(ctx)
	req.RequestURI = string(c.Request.RequestURI())
	if c.RemoteAddr() != nil {
		req.RemoteAddr = c.RemoteAddr().String()
	}
	if tlsConn, ok := c.GetConn().(network.ConnTLSer); ok {
		state := tlsConn.ConnectionState()
		req.TLS = &state
	}
	if limiter := GetUploadLimiter(ctx); limiter != nil && req.Body != nil {
		req.Body = &stream.RateLimitReader{
			Reader:  req.Body,
			Limiter: limiter,
			Ctx:     ctx,
		}
	}
	return req, nil
}

type headResponseWriter struct {
	header      http.Header
	statusCode  int
	wroteHeader bool
}

func (w *headResponseWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *headResponseWriter) WriteHeader(statusCode int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	w.statusCode = statusCode
}

func (w *headResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	return len(p), nil
}

func (w *headResponseWriter) Flush() {}

// HertzServeHTTP executes an http.Handler with Hertz, applying any rate limiters
// attached to ctx and preserving Content-Length on HEAD responses.
func HertzServeHTTP(ctx context.Context, c *app.RequestContext, h http.Handler) {
	if string(c.Request.Method()) == http.MethodHead {
		req, err := CompatRequest(ctx, c)
		if err != nil {
			c.SetStatusCode(http.StatusInternalServerError)
			return
		}
		rw := &headResponseWriter{}
		h.ServeHTTP(rw, req)
		status := rw.statusCode
		if status == 0 {
			status = http.StatusOK
		}
		for k, vals := range rw.header {
			for _, v := range vals {
				c.Response.Header.Add(k, v)
			}
		}
		c.Response.Header.SetStatusCode(status)
		c.Response.SkipBody = true
		return
	}
	uploadLimiter := GetUploadLimiter(ctx)
	downloadLimiter := GetDownloadLimiter(ctx)
	wrapped := h
	if uploadLimiter != nil || downloadLimiter != nil {
		wrapped = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if uploadLimiter != nil && r.Body != nil {
				r.Body = &stream.RateLimitReader{
					Reader:  r.Body,
					Limiter: uploadLimiter,
					Ctx:     r.Context(),
				}
			}
			if downloadLimiter != nil {
				w = &InterceptResponseWriter{
					ResponseWriter: w,
					Writer: &stream.RateLimitWriter{
						Writer:  w,
						Limiter: downloadLimiter,
						Ctx:     r.Context(),
					},
				}
			}
			h.ServeHTTP(w, r)
		})
	}
	adaptor.HertzHandler(wrapped)(ctx, c)
}

// HertzHandler wraps an http.Handler into a Hertz app.HandlerFunc honoring
// context rate limiters.
func HertzHandler(h http.Handler) app.HandlerFunc {
	return func(ctx context.Context, c *app.RequestContext) {
		HertzServeHTTP(ctx, c, h)
	}
}

// GetApiUrlFromHertz computes the site API base URL from a Hertz request.
func GetApiUrlFromHertz(c *app.RequestContext) string {
	api := conf.Conf.SiteURL
	if strings.HasPrefix(api, "http") {
		return strings.TrimSuffix(api, "/")
	}
	if c != nil {
		protocol := "http"
		if IsTLS(c) || string(c.GetHeader("X-Forwarded-Proto")) == "https" {
			protocol = "https"
		}
		host := string(c.GetHeader("X-Forwarded-Host"))
		if host == "" {
			host = string(c.Host())
		}
		if api == "" || api == "/" {
			return strings.TrimSuffix(protocol+"://"+host, "/")
		}
		if !strings.HasPrefix(api, "/") {
			api = "/" + api
		}
		return strings.TrimSuffix(protocol+"://"+host+api, "/")
	}
	return strings.TrimSuffix(api, "/")
}

// GetPlaybackBaseFromHertz returns the playback URL base from a Hertz request.
func GetPlaybackBaseFromHertz(c *app.RequestContext) string {
	if strings.TrimSpace(conf.Conf.SiteURL) != "" {
		return GetApiUrlFromHertz(c)
	}
	if c != nil {
		host := strings.TrimSpace(string(c.GetHeader("X-Forwarded-Host")))
		if host == "" {
			host = string(c.Host())
		}
		if isLoopbackHost(host) {
			return ""
		}
	}
	return GetApiUrlFromHertz(c)
}

// ContextValueOrNil safely returns ctx.Value(key).
func ContextValueOrNil(ctx context.Context, key any) any {
	if ctx == nil {
		return nil
	}
	return ctx.Value(key)
}
