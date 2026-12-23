package handles

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestShouldCountDownload(t *testing.T) {
	tests := []struct {
		name   string
		method string
		rangeH string
		want   bool
	}{
		{name: "GET without range", method: http.MethodGet, want: true},
		{name: "GET with bytes=0-", method: http.MethodGet, rangeH: "bytes=0-1023", want: true},
		{name: "GET with bytes=0- open", method: http.MethodGet, rangeH: "bytes=0-", want: true},
		{name: "GET with subsequent range", method: http.MethodGet, rangeH: "bytes=1024-2047", want: false},
		{name: "HEAD without range", method: http.MethodHead, want: false},
		{name: "POST without range", method: http.MethodPost, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "/d/test.bin", nil)
			if tc.rangeH != "" {
				req.Header.Set("Range", tc.rangeH)
			}
			if got := shouldCountDownload(req); got != tc.want {
				t.Fatalf("shouldCountDownload() = %v, want %v", got, tc.want)
			}
		})
	}
}
