package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"strings"
)

// ComputeETag returns a strong quoted ETag computed from the given string parts.
func ComputeETag(parts ...string) string {
	h := NewETagHash()
	for _, p := range parts {
		_, _ = h.Write([]byte(p))
		_, _ = h.Write([]byte{0})
	}
	return h.ETag()
}

// ETagHash accepts the same NUL-terminated fields as ComputeETag, incrementally.
type ETagHash struct{ hash.Hash }

func NewETagHash() ETagHash { return ETagHash{sha256.New()} }

func (h ETagHash) ETag() string {
	var digest [sha256.Size]byte
	sum := h.Sum(digest[:0])
	var tag [26]byte
	tag[0], tag[25] = '"', '"'
	hex.Encode(tag[1:25], sum[:12])
	return string(tag[:])
}

// MatchesETag reports whether an If-None-Match header matches etag using
// RFC 7232 section 2.3.2 weak comparison. It supports "*" and comma-separated
// entity-tag lists.
func MatchesETag(ifNoneMatch, etag string) bool {
	ifNoneMatch = strings.TrimSpace(ifNoneMatch)
	etag = strings.TrimSpace(etag)
	if ifNoneMatch == "" || etag == "" {
		return false
	}
	if ifNoneMatch == "*" {
		return true
	}
	target := stripWeakPrefix(etag)
	for candidate := range strings.SplitSeq(ifNoneMatch, ",") {
		c := strings.TrimSpace(candidate)
		if c == "*" {
			return true
		}
		if c != "" && stripWeakPrefix(c) == target {
			return true
		}
	}
	return false
}

func stripWeakPrefix(tag string) string {
	if len(tag) >= 2 && (tag[0] == 'W' || tag[0] == 'w') && tag[1] == '/' {
		return strings.TrimSpace(tag[2:])
	}
	return tag
}
