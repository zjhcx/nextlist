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

func TestNewOptimizedTransportScalesWithMemory(t *testing.T) {
	prev := conf.GetEffectiveMemoryTotal()
	t.Cleanup(func() { conf.SetEffectiveMemoryTotal(prev) })

	conf.SetEffectiveMemoryTotal(128 << 20)
	tr128 := NewOptimizedTransport(false)

	conf.SetEffectiveMemoryTotal(1024 << 20)
	tr1024 := NewOptimizedTransport(false)

	conf.SetEffectiveMemoryTotal(8192 << 20)
	tr8192 := NewOptimizedTransport(false)

	if !(tr128.MaxIdleConns < tr1024.MaxIdleConns && tr1024.MaxIdleConns <= tr8192.MaxIdleConns) {
		t.Fatalf("MaxIdleConns did not scale with memory: 128M=%d 1G=%d 8G=%d",
			tr128.MaxIdleConns, tr1024.MaxIdleConns, tr8192.MaxIdleConns)
	}
	if !(tr128.MaxIdleConnsPerHost <= tr1024.MaxIdleConnsPerHost && tr1024.MaxIdleConnsPerHost <= tr8192.MaxIdleConnsPerHost) {
		t.Fatalf("MaxIdleConnsPerHost did not scale with memory: 128M=%d 1G=%d 8G=%d",
			tr128.MaxIdleConnsPerHost, tr1024.MaxIdleConnsPerHost, tr8192.MaxIdleConnsPerHost)
	}
	if !(tr128.ReadBufferSize < tr1024.ReadBufferSize && tr1024.ReadBufferSize <= tr8192.ReadBufferSize) {
		t.Fatalf("ReadBufferSize did not scale with memory: 128M=%d 1G=%d 8G=%d",
			tr128.ReadBufferSize, tr1024.ReadBufferSize, tr8192.ReadBufferSize)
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
	errCap := int(conf.ActiveRuntimeProfile().MaxErrorBodyBytes)
	big := strings.Repeat("x", errCap*2+4096)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(big))
	}))
	defer srv.Close()

	_, err := RequestHttp(context.Background(), http.MethodGet, nil, srv.URL)
	if err == nil {
		t.Fatal("expected error for HTTP 500")
	}
	if len(err.Error()) > errCap+1024 {
		t.Fatalf("error body was not capped to profile MaxErrorBodyBytes (%d): len=%d", errCap, len(err.Error()))
	}
}
