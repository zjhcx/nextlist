package s3

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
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

func TestS3NewUploaderTuning(t *testing.T) {
	sess, err := session.NewSession(&aws.Config{
		Credentials:      credentials.NewStaticCredentials("test", "test", ""),
		Region:           aws.String("us-east-1"),
		Endpoint:         aws.String("http://127.0.0.1:19000"),
		S3ForcePathStyle: aws.Bool(true),
	})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	d := &S3{Session: sess}

	small := d.newUploader(10 * 1024 * 1024)
	if small.Concurrency != 8 {
		t.Fatalf("small upload Concurrency = %d, want 8", small.Concurrency)
	}

	large := d.newUploader(128 * 1024 * 1024)
	if large.Concurrency != 8 || large.PartSize != 16*1024*1024 {
		t.Fatalf("large upload Concurrency=%d PartSize=%d, want 8 / 16MiB", large.Concurrency, large.PartSize)
	}
}

func TestS3ListV2ContextCancellation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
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
			Bucket:            "bench",
			ListObjectVersion: "v2",
		},
		Session: sess,
		client:  s3.New(sess),
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := d.listV2(ctx, "/", model.ListArgs{}); err == nil {
		t.Fatal("expected error for canceled context in listV2")
	}
}

func TestS3DeleteKeysBatchUsesSingleRequest(t *testing.T) {
	var postCount int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.RawQuery == "delete=" {
			postCount++
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`<DeleteResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"></DeleteResult>`))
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
		Addition: Addition{Bucket: "bench"},
		Session:  sess,
		client:   s3.New(sess),
	}
	if err := d.deleteKeysBatch(context.Background(), []string{"a.txt", "b.txt", "c.txt"}); err != nil {
		t.Fatalf("deleteKeysBatch: %v", err)
	}
	if postCount != 1 {
		t.Fatalf("expected 1 batch delete POST request, got %d", postCount)
	}
}
