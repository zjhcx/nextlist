package net

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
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
