package net

import (
	"context"
	"errors"
	gonet "net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
)

func TestNewOptimizedTransport(t *testing.T) {
	tr := NewOptimizedTransport(false)
	if !tr.ForceAttemptHTTP2 {
		t.Fatalf("ForceAttemptHTTP2 = false, want true")
	}
	if tr.MaxIdleConns < 128 {
		t.Fatalf("MaxIdleConns = %d, want >= 128", tr.MaxIdleConns)
	}
	if tr.MaxIdleConnsPerHost < 16 {
		t.Fatalf("MaxIdleConnsPerHost = %d, want >= 16", tr.MaxIdleConnsPerHost)
	}
	if tr.ReadBufferSize < 32*1024 || tr.WriteBufferSize < 32*1024 {
		t.Fatalf("Read/WriteBufferSize = %d/%d, want >= 32768", tr.ReadBufferSize, tr.WriteBufferSize)
	}
}

func TestSafeTransportLiteralIP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	tr := &safeTransport{base: NewOptimizedTransport(false)}
	client := &http.Client{Transport: tr}

	// Normal literal loopback IP succeeds without DNS lookup.
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("expected loopback request to succeed, got %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	// Cloud metadata IP is still rejected immediately.
	req, _ := http.NewRequest(http.MethodGet, "http://169.254.169.254/latest/meta-data/", nil)
	_, err = tr.RoundTrip(req)
	if !errors.Is(err, ErrCloudMetadataEndpoint) {
		t.Fatalf("err = %v, want ErrCloudMetadataEndpoint", err)
	}
}

func TestNewOptimizedTransportLowMemory(t *testing.T) {
	prev := conf.GetEffectiveMemoryTotal()
	t.Cleanup(func() { conf.SetEffectiveMemoryTotal(prev) })
	conf.SetEffectiveMemoryTotal(256 << 20)

	tr := NewOptimizedTransport(false)
	if tr.MaxIdleConns != 32 || tr.MaxIdleConnsPerHost != 8 {
		t.Fatalf("idle conns = %d/%d, want 32/8", tr.MaxIdleConns, tr.MaxIdleConnsPerHost)
	}
	if tr.ReadBufferSize != 16*1024 || tr.WriteBufferSize != 16*1024 {
		t.Fatalf("buffers = %d/%d, want 16384/16384", tr.ReadBufferSize, tr.WriteBufferSize)
	}
}

func TestSafeDialContextBlocksMetadataIP(t *testing.T) {
	dial := safeDialContext(&gonet.Dialer{})
	_, err := dial(context.Background(), "tcp", "169.254.169.254:80")
	if !errors.Is(err, ErrCloudMetadataEndpoint) {
		t.Fatalf("err = %v, want ErrCloudMetadataEndpoint", err)
	}
}

func TestRequestHttpCapsErrorBody(t *testing.T) {
	big := strings.Repeat("x", 128*1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(big))
	}))
	defer srv.Close()

	_, err := RequestHttp(context.Background(), http.MethodGet, nil, srv.URL)
	if err == nil {
		t.Fatal("expected error for HTTP 500")
	}
	if len(err.Error()) > 65*1024 {
		t.Fatalf("error body was not capped: len=%d", len(err.Error()))
	}
}
