package cache

import (
	"testing"
	"time"
)

func TestComputeETagDeterministicAndSensitive(t *testing.T) {
	a := ComputeETag("dir", "a.txt", "123")
	b := ComputeETag("dir", "a.txt", "123")
	c := ComputeETag("dir", "a.txt", "124")
	if a != b {
		t.Fatalf("expected deterministic ETag, got %q != %q", a, b)
	}
	if a == c {
		t.Fatalf("expected distinct ETag when input changes, both %q", a)
	}
	if len(a) < 2 || a[0] != '"' || a[len(a)-1] != '"' {
		t.Fatalf("expected quoted strong ETag, got %q", a)
	}
}

func TestMatchesETagRFC7232(t *testing.T) {
	etag := `"abc123"`
	cases := []struct {
		header string
		want   bool
	}{
		{"", false},
		{`"abc123"`, true},
		{`W/"abc123"`, true},
		{`"other", "abc123"`, true},
		{`"other", W/"abc123"`, true},
		{"*", true},
		{`"other"`, false},
		{`"abc124"`, false},
	}
	for _, tc := range cases {
		if got := MatchesETag(tc.header, etag); got != tc.want {
			t.Errorf("MatchesETag(%q, %q) = %v, want %v", tc.header, etag, got, tc.want)
		}
	}
}

func TestSWRCacheETagLifecycle(t *testing.T) {
	c := NewSWRCache[string](SWROptions{
		TTL:      time.Minute,
		StaleTTL: time.Minute,
	})
	c.SetWithETag("k", "body-v1", `"etag-1"`, time.Minute, time.Minute)
	val, etag, ok := c.GetWithETag("k")
	if !ok || val != "body-v1" || etag != `"etag-1"` {
		t.Fatalf("GetWithETag = (%q, %q, %v), want (body-v1, \"etag-1\", true)", val, etag, ok)
	}
	gotTag, state := c.GetETag("k")
	if state != CacheFresh || gotTag != `"etag-1"` {
		t.Fatalf("GetETag = (%q, %v), want (\"etag-1\", CacheFresh)", gotTag, state)
	}
	c.RecordNotModified()
	if s := c.Stats(); s.NotModifiedHits != 1 {
		t.Fatalf("NotModifiedHits = %d, want 1", s.NotModifiedHits)
	}
	c.Delete("k")
	if _, state := c.GetETag("k"); state != CacheMiss {
		t.Fatalf("expected CacheMiss after Delete, got %v", state)
	}
}
