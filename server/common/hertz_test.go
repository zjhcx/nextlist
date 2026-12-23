package common

import (
	"context"
	"net/http"
	"testing"

	"github.com/cloudwego/hertz/pkg/app"
)

func TestHertzServeHTTPPreservesHEADContentLength(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Length", "134217728")
		w.WriteHeader(http.StatusOK)
	})
	c := app.NewContext(0)
	c.Request.Header.SetMethod(http.MethodHead)
	c.Request.SetRequestURI("http://127.0.0.1:5244/p/local/large.bin")

	HertzServeHTTP(context.Background(), c, h)

	if got := c.Response.StatusCode(); got != http.StatusOK {
		t.Fatalf("status = %d, want %d", got, http.StatusOK)
	}
	if got := string(c.Response.Header.Peek("Content-Length")); got != "134217728" {
		t.Fatalf("Content-Length = %q, want %q", got, "134217728")
	}
	if got := string(c.Response.Header.Peek("Accept-Ranges")); got != "bytes" {
		t.Fatalf("Accept-Ranges = %q, want %q", got, "bytes")
	}
	if !c.Response.SkipBody {
		t.Fatal("expected SkipBody to be true for HEAD response")
	}
}
