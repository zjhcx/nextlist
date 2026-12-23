package common

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strconv"
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/net"
	"github.com/OpenListTeam/OpenList/v4/internal/stream"
	"github.com/OpenListTeam/OpenList/v4/pkg/http_range"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/cloudwego/hertz/pkg/app"
)

// countingCloseReader tracks bytes read from a streaming body and runs onClose
// exactly once when Hertz closes the stream (or on completion/abort).
type countingCloseReader struct {
	rc       io.ReadCloser
	read     int64
	onClose  func(writtenBytes int64)
	closeOne sync.Once
	closeErr error
}

func (r *countingCloseReader) Read(p []byte) (int, error) {
	n, err := r.rc.Read(p)
	if n > 0 {
		r.read += int64(n)
	}
	return n, err
}

func (r *countingCloseReader) Close() error {
	r.closeOne.Do(func() {
		if r.rc != nil {
			r.closeErr = r.rc.Close()
		}
		if r.onClose != nil {
			r.onClose(r.read)
		}
	})
	return r.closeErr
}

// attachHertzHeaders sets standard Content-Disposition, Content-Type, and ETag
// headers directly on a Hertz response without going through net/http adaptor.
func attachHertzHeaders(c *app.RequestContext, file model.Obj, link *model.Link) {
	fileName := file.GetName()
	c.Response.Header.Set("Content-Disposition", utils.GenerateContentDisposition(fileName))
	size := link.ContentLength
	if size <= 0 {
		size = file.GetSize()
	}
	c.Response.Header.Set("Etag", GetEtag(file, size))
	contentType := link.Header.Get("Content-Type")
	if len(contentType) > 0 {
		c.Response.Header.Set("Content-Type", contentType)
	} else {
		c.Response.Header.Set("Content-Type", utils.GetMimeType(fileName))
	}
}

func sumRangesSize(ranges []http_range.Range) (size int64) {
	for _, ra := range ranges {
		size += ra.Length
	}
	return size
}

type countingWriter struct {
	n int64
}

func (w *countingWriter) Write(p []byte) (int, error) {
	w.n += int64(len(p))
	return len(p), nil
}

func rangesMIMESize(ranges []http_range.Range, contentType string, contentSize int64) (int64, error) {
	var w countingWriter
	mw := multipart.NewWriter(&w)
	var encSize int64
	for _, ra := range ranges {
		_, err := mw.CreatePart(ra.MimeHeader(contentType, contentSize))
		if err != nil {
			return 0, err
		}
		encSize += ra.Length
	}
	if err := mw.Close(); err != nil {
		return 0, err
	}
	return encSize + w.n, nil
}

func setHertzLastModified(c *app.RequestContext, modTime time.Time) {
	if !modTime.IsZero() && !modTime.Equal(time.Unix(0, 0)) {
		c.Response.Header.Set("Last-Modified", modTime.UTC().Format(http.TimeFormat))
	}
}

func checkHertzPreconditions(c *app.RequestContext, modTime time.Time) (done bool, rangeHeader string) {
	// Lightweight header-only shim so we reuse internal/net.CheckPreconditions
	// (RFC 7232 If-Match, If-Unmodified-Since, If-None-Match, If-Modified-Since, If-Range)
	// without allocating a full adaptor request or response writer.
	rw := &headResponseWriter{header: make(http.Header)}
	c.Response.Header.VisitAll(func(k, v []byte) {
		rw.header.Add(string(k), string(v))
	})
	req := &http.Request{
		Method: string(c.Request.Method()),
		Header: CompatHeader(c),
	}
	done, rangeHeader = net.CheckPreconditions(rw, req, modTime, true)
	for k, vals := range rw.header {
		if len(vals) == 0 {
			continue
		}
		c.Response.Header.Del(k)
		for _, v := range vals {
			c.Response.Header.Add(k, v)
		}
	}
	if done {
		status := rw.statusCode
		if status == 0 {
			status = http.StatusNotModified
		}
		c.Response.Header.SetStatusCode(status)
		c.Response.SkipBody = true
	}
	return done, rangeHeader
}

// ProxyHertz streams link/file directly to a Hertz RequestContext without using
// adaptor.HertzHandler. When a stream is attached, onComplete(writtenBytes) is
// invoked once when streaming finishes or aborts; callers should close link
// inside onComplete (or immediately if handled=true and no stream is attached).
//
// Returns (streaming, err):
//   - streaming == true: Hertz owns the body stream and will invoke onComplete on Close.
//   - streaming == false: Response was already written (or error returned); caller handles cleanup.
func ProxyHertz(
	ctx context.Context,
	c *app.RequestContext,
	link *model.Link,
	file model.Obj,
	onComplete func(writtenBytes int64),
) (streaming bool, err error) {
	method := string(c.Request.Method())
	downloadLimiter := GetDownloadLimiter(ctx)

	wrapReader := func(rc io.ReadCloser) io.ReadCloser {
		if downloadLimiter != nil {
			rc = &stream.RateLimitReader{
				Reader:  rc,
				Limiter: downloadLimiter,
				Ctx:     ctx,
			}
		}
		return &countingCloseReader{
			rc:      rc,
			onClose: onComplete,
		}
	}

	if link.Concurrency > 0 || link.PartSize > 0 || link.RangeReader != nil {
		attachHertzHeaders(c, file, link)
		size := link.ContentLength
		if size <= 0 {
			size = file.GetSize()
		}
		rrf := link.RangeReader
		if link.Concurrency > 0 || link.PartSize > 0 {
			rrf, _ = stream.GetRangeReaderFromLink(size, link)
			if link.RangeReader == nil {
				ctx = context.WithValue(ctx, conf.RequestHeaderKey, CompatHeader(c))
			}
		}
		return serveRangeHertz(ctx, c, file.GetName(), file.ModTime(), size, rrf, method, wrapReader)
	}

	// Transparent upstream HTTP proxy.
	reqHeader := net.ProcessHeader(CompatHeader(c), link.Header)
	res, err := net.RequestHttp(ctx, method, reqHeader, link.URL)
	if err != nil {
		return false, err
	}
	for k, vals := range res.Header {
		c.Response.Header.Del(k)
		for _, v := range vals {
			c.Response.Header.Add(k, v)
		}
	}
	c.Response.Header.Set("Content-Disposition", utils.GenerateContentDisposition(file.GetName()))
	c.Response.Header.SetStatusCode(res.StatusCode)
	if method == http.MethodHead {
		_ = res.Body.Close()
		c.Response.SkipBody = true
		return false, nil
	}

	var bodyReader io.ReadCloser = res.Body
	if stream.ServerDownloadLimit != nil {
		bodyReader = &stream.RateLimitReader{
			Reader:  bodyReader,
			Limiter: stream.ServerDownloadLimit,
			Ctx:     ctx,
		}
	}
	bodySize := int(res.ContentLength)
	if res.ContentLength < 0 {
		bodySize = -1
	}
	c.Response.SetBodyStream(wrapReader(bodyReader), bodySize)
	return true, nil
}

func serveRangeHertz(
	ctx context.Context,
	c *app.RequestContext,
	name string,
	modTime time.Time,
	size int64,
	rangeReader model.RangeReaderIF,
	method string,
	wrapReader func(io.ReadCloser) io.ReadCloser,
) (bool, error) {
	setHertzLastModified(c, modTime)
	done, rangeReq := checkHertzPreconditions(c, modTime)
	if done {
		return false, nil
	}
	if size < 0 {
		return false, errors.New("negative content size not supported")
	}

	code := http.StatusOK
	contentType := string(c.Response.Header.Peek("Content-Type"))
	if contentType == "" {
		contentType = utils.GetMimeType(name)
		c.Response.Header.Set("Content-Type", contentType)
	}

	ranges, err := http_range.ParseRange(rangeReq, size)
	switch {
	case err == nil:
	case errors.Is(err, http_range.ErrNoOverlap):
		if size == 0 {
			ranges = nil
			break
		}
		c.Response.Header.Set("Content-Range", fmt.Sprintf("bytes */%d", size))
		c.Data(http.StatusRequestedRangeNotSatisfiable, "text/plain; charset=utf-8", []byte(err.Error()))
		return false, nil
	default:
		c.Data(http.StatusRequestedRangeNotSatisfiable, "text/plain; charset=utf-8", []byte(err.Error()))
		return false, nil
	}

	if sumRangesSize(ranges) > size {
		ranges = nil
	}

	sendSize := size
	var sendContent io.ReadCloser

	switch {
	case len(ranges) == 0:
		if method != http.MethodHead {
			sendContent, err = openHertzRange(ctx, rangeReader, http_range.Range{Length: -1})
			if err != nil {
				writeHertzRangeOpenError(c, err)
				return false, nil
			}
		}
	case len(ranges) == 1:
		ra := ranges[0]
		if method != http.MethodHead {
			sendContent, err = openHertzRange(ctx, rangeReader, ra)
			if err != nil {
				writeHertzRangeOpenError(c, err)
				return false, nil
			}
		}
		sendSize = ra.Length
		code = http.StatusPartialContent
		c.Response.Header.Set("Content-Range", ra.ContentRange(size))
	case len(ranges) > 1:
		sendSize, err = rangesMIMESize(ranges, contentType, size)
		if err != nil {
			c.Data(http.StatusRequestedRangeNotSatisfiable, "text/plain; charset=utf-8", []byte(err.Error()))
			return false, nil
		}
		code = http.StatusPartialContent
		if method != http.MethodHead {
			pr, pw := io.Pipe()
			mw := multipart.NewWriter(pw)
			c.Response.Header.Set("Content-Type", "multipart/byteranges; boundary="+mw.Boundary())
			sendContent = pr
			go func() {
				for _, ra := range ranges {
					part, err := mw.CreatePart(textproto.MIMEHeader(ra.MimeHeader(contentType, size)))
					if err != nil {
						pw.CloseWithError(err)
						return
					}
					rc, err := openHertzRange(ctx, rangeReader, ra)
					if err != nil {
						pw.CloseWithError(err)
						return
					}
					_, copyErr := utils.CopyWithBufferN(part, rc, ra.Length)
					closeErr := rc.Close()
					if copyErr != nil {
						pw.CloseWithError(copyErr)
						return
					}
					if closeErr != nil {
						pw.CloseWithError(closeErr)
						return
					}
				}
				_ = pw.CloseWithError(mw.Close())
			}()
		}
	}

	c.Response.Header.Set("Accept-Ranges", "bytes")
	if len(c.Response.Header.Peek("Content-Encoding")) == 0 {
		c.Response.Header.Set("Content-Length", strconv.FormatInt(sendSize, 10))
	}
	c.Response.Header.SetStatusCode(code)

	if method == http.MethodHead {
		c.Response.SkipBody = true
		return false, nil
	}

	c.Response.SetBodyStream(wrapReader(sendContent), int(sendSize))
	return true, nil
}

func openHertzRange(ctx context.Context, rangeReader model.RangeReaderIF, requested http_range.Range) (io.ReadCloser, error) {
	reader, err := rangeReader.RangeRead(ctx, requested)
	if err != nil {
		if reader != nil {
			_ = reader.Close()
		}
		return nil, err
	}
	if reader == nil {
		return nil, errors.New("range reader returned a nil body")
	}
	return reader, nil
}

func writeHertzRangeOpenError(c *app.RequestContext, err error) {
	code := http.StatusInternalServerError
	var statusCode net.HttpStatusCodeError
	if errors.As(err, &statusCode) {
		code = int(statusCode)
	} else if errors.Is(err, errs.TemporaryCapacity) {
		c.Response.Header.Set("Retry-After", "1")
		code = http.StatusServiceUnavailable
	}
	c.Data(code, "text/plain; charset=utf-8", []byte(err.Error()))
}
