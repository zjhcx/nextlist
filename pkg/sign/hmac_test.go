package sign

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"
)

func referenceHMACSign(secret []byte, data string, expire int64) string {
	h := hmac.New(sha256.New, secret)
	ts := strconv.FormatInt(expire, 10)
	_, _ = h.Write([]byte(data + ":" + ts))
	return base64.URLEncoding.EncodeToString(h.Sum(nil)) + ":" + ts
}

func TestHMACSignAndVerify(t *testing.T) {
	secret := []byte("super-secret-token")
	signer := NewHMACSign(secret).(HMACSign)
	literalSigner := HMACSign{SecretKey: secret}

	future := time.Now().Add(time.Hour).Unix()
	for _, tc := range []struct {
		prefix string
		name   string
		expire int64
	}{
		{"/", "video.mp4", 0},
		{"/onedrive/movies/", "film_2026.mkv", future},
		{"/中文目录/", "测试文件 (1).zip", future},
	} {
		fullPath := tc.prefix + tc.name
		want := referenceHMACSign(secret, fullPath, tc.expire)

		if got := signer.Sign(fullPath, tc.expire); got != want {
			t.Fatalf("Sign(%q, %d) = %q, want %q", fullPath, tc.expire, got, want)
		}
		if got := signer.SignPath(tc.prefix, tc.name, tc.expire); got != want {
			t.Fatalf("SignPath(%q, %q, %d) = %q, want %q", tc.prefix, tc.name, tc.expire, got, want)
		}
		if got := literalSigner.Sign(fullPath, tc.expire); got != want {
			t.Fatalf("literal Sign(%q, %d) = %q, want %q", fullPath, tc.expire, got, want)
		}
		if err := signer.Verify(fullPath, want); err != nil {
			t.Fatalf("Verify(%q, %q) failed: %v", fullPath, want, err)
		}
	}

	expiredSig := signer.Sign("/file.txt", time.Now().Add(-time.Minute).Unix())
	if err := signer.Verify("/file.txt", expiredSig); !errors.Is(err, ErrSignExpired) {
		t.Fatalf("expected ErrSignExpired, got %v", err)
	}
	if err := signer.Verify("/file.txt", ""); !errors.Is(err, ErrExpireMissing) {
		t.Fatalf("expected ErrExpireMissing for empty sign, got %v", err)
	}
	if err := signer.Verify("/file.txt", "abc:"); !errors.Is(err, ErrExpireMissing) {
		t.Fatalf("expected ErrExpireMissing for trailing colon, got %v", err)
	}
	if err := signer.Verify("/file.txt", "abc:notanumber"); !errors.Is(err, ErrExpireInvalid) {
		t.Fatalf("expected ErrExpireInvalid, got %v", err)
	}
	if err := signer.Verify("/file.txt", "notanumber"); !errors.Is(err, ErrExpireInvalid) {
		t.Fatalf("expected ErrExpireInvalid without colon, got %v", err)
	}
	validZero := signer.Sign("/file.txt", 0)
	if err := signer.Verify("/other.txt", validZero); !errors.Is(err, ErrSignInvalid) {
		t.Fatalf("expected ErrSignInvalid for wrong path, got %v", err)
	}
	if err := signer.Verify("/file.txt", validZero+"0"); !errors.Is(err, ErrSignInvalid) {
		t.Fatalf("expected ErrSignInvalid for non-canonical expire suffix, got %v", err)
	}
}

func TestHMACSignConcurrent(t *testing.T) {
	signer := NewHMACSign([]byte("concurrent-key")).(HMACSign)
	var wg sync.WaitGroup
	for g := range 16 {
		wg.Go(func() {
			path := "/dir/file-" + strconv.Itoa(g) + ".bin"
			for i := range 200 {
				sig := signer.Sign(path, int64(i)*0)
				if err := signer.Verify(path, sig); err != nil {
					t.Errorf("concurrent Verify failed: %v", err)
					return
				}
			}
		})
	}
	wg.Wait()
}

func BenchmarkHMACSign(b *testing.B) {
	s := NewHMACSign([]byte("benchmark-secret-token")).(HMACSign)
	b.ReportAllocs()
	for b.Loop() {
		_ = s.Sign("/storage/movies/2026/sample_video_1080p.mp4", 0)
	}
}

func BenchmarkHMACSignPath(b *testing.B) {
	s := NewHMACSign([]byte("benchmark-secret-token")).(HMACSign)
	b.ReportAllocs()
	for b.Loop() {
		_ = s.SignPath("/storage/movies/2026/", "sample_video_1080p.mp4", 0)
	}
}

func BenchmarkHMACVerify(b *testing.B) {
	s := NewHMACSign([]byte("benchmark-secret-token")).(HMACSign)
	path := "/storage/movies/2026/sample_video_1080p.mp4"
	sig := s.Sign(path, 0)
	b.ReportAllocs()
	for b.Loop() {
		if err := s.Verify(path, sig); err != nil {
			b.Fatal(err)
		}
	}
}
