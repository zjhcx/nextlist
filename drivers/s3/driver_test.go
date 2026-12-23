package s3

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/aws/credentials"
	"github.com/aws/aws-sdk-go/aws/session"
	"github.com/aws/aws-sdk-go/service/s3"
)

func TestS3GetHandlesMissingHeadHeaders(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			// Intentionally omit Last-Modified and Content-Length.
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	sess, err := session.NewSession(&aws.Config{
		Credentials:      credentials.NewStaticCredentials("test", "test", ""),
		Region:           aws.String("us-east-1"),
		Endpoint:         aws.String(srv.URL),
		S3ForcePathStyle: aws.Bool(true),
	})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	d := &S3{
		Addition: Addition{
			RootPath: driver.RootPath{RootFolderPath: "/"},
			Bucket:   "bench",
		},
		Session: sess,
		client:  s3.New(sess),
	}

	obj, err := d.Get(context.Background(), "/large.bin")
	if err != nil {
		t.Fatalf("Get() returned error: %v", err)
	}
	if obj.GetName() != "large.bin" {
		t.Fatalf("name = %q, want large.bin", obj.GetName())
	}
	if obj.GetSize() != 0 {
		t.Fatalf("size = %d, want 0", obj.GetSize())
	}
	if !obj.ModTime().IsZero() {
		t.Fatalf("modtime = %v, want zero time", obj.ModTime())
	}
}

func TestS3InitSessionUsesOptimizedTransport(t *testing.T) {
	d := &S3{
		Addition: Addition{
			Bucket:          "bench",
			Endpoint:        "http://127.0.0.1:19000",
			Region:          "us-east-1",
			AccessKeyID:     "test",
			SecretAccessKey: "test",
			ForcePathStyle:  true,
		},
	}
	if err := d.initSession(); err != nil {
		t.Fatalf("initSession: %v", err)
	}
	if d.Session.Config.HTTPClient == nil {
		t.Fatal("Session.Config.HTTPClient is nil")
	}
	tr, ok := d.Session.Config.HTTPClient.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("Transport type = %T, want *http.Transport", d.Session.Config.HTTPClient.Transport)
	}
	if !tr.ForceAttemptHTTP2 || tr.MaxIdleConnsPerHost < 16 {
		t.Fatalf("unexpected transport settings: ForceAttemptHTTP2=%v MaxIdleConnsPerHost=%d", tr.ForceAttemptHTTP2, tr.MaxIdleConnsPerHost)
	}
}
