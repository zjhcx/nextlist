package webdav

import (
	"bytes"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
)

func TestBufferedResponseWriterPoolDropsOversizedBuffer(t *testing.T) {
	maxKeep := conf.ActiveRuntimeProfile().HertzMaxKeepBodySize
	if maxKeep <= 0 {
		maxKeep = 16 << 10
	}

	w := acquireBufferedResponseWriter()
	w.Header().Set("DAV", "1, 2")
	w.WriteHeader(207)
	_, _ = w.Write(bytes.Repeat([]byte("x"), maxKeep+4096))
	if cap(w.data) <= maxKeep {
		t.Fatalf("expected oversized buffer cap > %d, got %d", maxKeep, cap(w.data))
	}
	releaseBufferedResponseWriter(w)

	if w.statusCode != 0 {
		t.Fatalf("expected reset statusCode 0, got %d", w.statusCode)
	}
	if len(w.header) != 0 {
		t.Fatalf("expected cleared headers, got %d", len(w.header))
	}
	if w.data != nil {
		t.Fatalf("expected oversized buffer to be dropped on release, got cap=%d", cap(w.data))
	}

	// Small buffers within HertzMaxKeepBodySize should remain reusable.
	w2 := acquireBufferedResponseWriter()
	_, _ = w2.Write([]byte("<D:multistatus/>"))
	smallCap := cap(w2.data)
	releaseBufferedResponseWriter(w2)
	if cap(w2.data) != smallCap || len(w2.data) != 0 {
		t.Fatalf("expected small buffer capacity %d retained with len 0, got len=%d cap=%d", smallCap, len(w2.data), cap(w2.data))
	}
}
