package common

import (
	"context"
	"net/http"
	"net/textproto"
	"strings"
	"sync/atomic"
	"unsafe"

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

func asciiEqualFoldBytes(b []byte, lowerASCII string) bool {
	if len(b) != len(lowerASCII) {
		return false
	}
	for i := 0; i < len(b); i++ {
		c := b[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerASCII[i] {
			return false
		}
	}
	return true
}

func canonicalStaticHeaderKey(k []byte) string {
	switch len(k) {
	case 4:
		if asciiEqualFoldBytes(k, "host") {
			return "Host"
		}
		if asciiEqualFoldBytes(k, "date") {
			return "Date"
		}
		if asciiEqualFoldBytes(k, "etag") {
			return "Etag"
		}
	case 5:
		if asciiEqualFoldBytes(k, "range") {
			return "Range"
		}
		if asciiEqualFoldBytes(k, "depth") {
			return "Depth"
		}
	case 6:
		if asciiEqualFoldBytes(k, "accept") {
			return "Accept"
		}
		if asciiEqualFoldBytes(k, "cookie") {
			return "Cookie"
		}
		if asciiEqualFoldBytes(k, "origin") {
			return "Origin"
		}
		if asciiEqualFoldBytes(k, "expect") {
			return "Expect"
		}
	case 7:
		if asciiEqualFoldBytes(k, "referer") {
			return "Referer"
		}
	case 8:
		if asciiEqualFoldBytes(k, "if-match") {
			return "If-Match"
		}
		if asciiEqualFoldBytes(k, "if-range") {
			return "If-Range"
		}
	case 9:
		if asciiEqualFoldBytes(k, "overwrite") {
			return "Overwrite"
		}
	case 10:
		if asciiEqualFoldBytes(k, "user-agent") {
			return "User-Agent"
		}
		if asciiEqualFoldBytes(k, "connection") {
			return "Connection"
		}
	case 11:
		if asciiEqualFoldBytes(k, "destination") {
			return "Destination"
		}
	case 12:
		if asciiEqualFoldBytes(k, "content-type") {
			return "Content-Type"
		}
	case 13:
		if asciiEqualFoldBytes(k, "authorization") {
			return "Authorization"
		}
		if asciiEqualFoldBytes(k, "if-none-match") {
			return "If-None-Match"
		}
		if asciiEqualFoldBytes(k, "cache-control") {
			return "Cache-Control"
		}
	case 14:
		if asciiEqualFoldBytes(k, "content-length") {
			return "Content-Length"
		}
	case 15:
		if asciiEqualFoldBytes(k, "accept-encoding") {
			return "Accept-Encoding"
		}
		if asciiEqualFoldBytes(k, "accept-language") {
			return "Accept-Language"
		}
		if asciiEqualFoldBytes(k, "x-forwarded-for") {
			return "X-Forwarded-For"
		}
	case 16:
		if asciiEqualFoldBytes(k, "x-forwarded-host") {
			return "X-Forwarded-Host"
		}
	case 17:
		if asciiEqualFoldBytes(k, "if-modified-since") {
			return "If-Modified-Since"
		}
		if asciiEqualFoldBytes(k, "x-forwarded-proto") {
			return "X-Forwarded-Proto"
		}
		if asciiEqualFoldBytes(k, "transfer-encoding") {
			return "Transfer-Encoding"
		}
	case 19:
		if asciiEqualFoldBytes(k, "if-unmodified-since") {
			return "If-Unmodified-Since"
		}
	}
	return textproto.CanonicalMIMEHeaderKey(string(k))
}

// CompatHeader copies Hertz request headers into a standard http.Header using a
// pre-sized map, shared value slice backing array, and single byte arena.
func CompatHeader(c *app.RequestContext) http.Header {
	n := c.Request.Header.Len()
	if n == 0 {
		return make(http.Header)
	}
	h := make(http.Header, n)
	vals := make([]string, 0, n)
	valArena := NewStringArena(n * 32)
	c.Request.Header.VisitAll(func(k, v []byte) {
		ck := canonicalStaticHeaderKey(k)
		var sv string
		if len(v) > 0 {
			valArena.reserve(len(v))
			start := len(valArena.buf)
			valArena.buf = append(valArena.buf, v...)
			sv = unsafe.String(&valArena.buf[start], len(v))
		}
		if existing, ok := h[ck]; ok {
			h[ck] = append(existing, sv)
			return
		}
		idx := len(vals)
		vals = append(vals, sv)
		h[ck] = vals[idx : idx+1 : idx+1]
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

type cachedApiOrigin struct {
	siteURL string
	https   bool
	host    string
	result  string
}

var lastApiOrigin atomic.Pointer[cachedApiOrigin]

// GetApiUrlFromHertz computes the site API base URL from a Hertz request.
func GetApiUrlFromHertz(c *app.RequestContext) string {
	api := conf.Conf.SiteURL
	if strings.HasPrefix(api, "http") {
		if snap := lastApiOrigin.Load(); snap != nil && snap.siteURL == api && snap.host == "" && !snap.https {
			return snap.result
		}
		res := strings.TrimSuffix(api, "/")
		lastApiOrigin.Store(&cachedApiOrigin{siteURL: api, result: res})
		return res
	}
	if c != nil {
		isHTTPS := IsTLS(c) || asciiEqualFoldBytes(c.Request.Header.Peek("X-Forwarded-Proto"), "https")
		rawHost := c.Request.Header.Peek("X-Forwarded-Host")
		if len(rawHost) == 0 {
			rawHost = c.Host()
		}
		if snap := lastApiOrigin.Load(); snap != nil && snap.siteURL == api && snap.https == isHTTPS && string(rawHost) == snap.host {
			return snap.result
		}
		protocol := "http"
		if isHTTPS {
			protocol = "https"
		}
		host := string(rawHost)
		var res string
		if api == "" || api == "/" {
			res = strings.TrimSuffix(protocol+"://"+host, "/")
		} else {
			sub := api
			if !strings.HasPrefix(sub, "/") {
				sub = "/" + sub
			}
			res = strings.TrimSuffix(protocol+"://"+host+sub, "/")
		}
		lastApiOrigin.Store(&cachedApiOrigin{
			siteURL: api,
			https:   isHTTPS,
			host:    host,
			result:  res,
		})
		return res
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
