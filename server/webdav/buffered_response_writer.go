package webdav

import (
	"net/http"
	"sync"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
)

type bufferedResponseWriter struct {
	statusCode int
	data       []byte
	header     http.Header
}

var bufferedResponseWriterPool sync.Pool

func (w *bufferedResponseWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *bufferedResponseWriter) Grow(n int) {
	if n <= 0 || cap(w.data)-len(w.data) >= n {
		return
	}
	next := make([]byte, len(w.data), len(w.data)+n)
	copy(next, w.data)
	w.data = next
}

func (w *bufferedResponseWriter) Write(bytes []byte) (int, error) {
	w.data = append(w.data, bytes...)
	return len(bytes), nil
}

func (w *bufferedResponseWriter) WriteHeader(statusCode int) {
	if w.statusCode == 0 {
		w.statusCode = statusCode
	}
}

func (w *bufferedResponseWriter) WriteToResponse(rw http.ResponseWriter) (int, error) {
	h := rw.Header()
	for k, vs := range w.header {
		for _, v := range vs {
			h.Add(k, v)
		}
	}
	rw.WriteHeader(w.statusCode)
	return rw.Write(w.data)
}

func acquireBufferedResponseWriter() *bufferedResponseWriter {
	if v := bufferedResponseWriterPool.Get(); v != nil {
		return v.(*bufferedResponseWriter)
	}
	return &bufferedResponseWriter{}
}

func releaseBufferedResponseWriter(w *bufferedResponseWriter) {
	if w == nil {
		return
	}
	w.statusCode = 0
	if w.header != nil {
		clear(w.header)
	}
	maxKeep := conf.ActiveRuntimeProfile().HertzMaxKeepBodySize
	if maxKeep <= 0 {
		maxKeep = 16 << 10
	}
	if cap(w.data) <= maxKeep {
		w.data = w.data[:0]
	} else {
		w.data = nil
	}
	bufferedResponseWriterPool.Put(w)
}

func newBufferedResponseWriter() *bufferedResponseWriter {
	return acquireBufferedResponseWriter()
}
