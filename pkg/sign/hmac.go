package sign

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"hash"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"
)

type pooledHMAC struct {
	h      hash.Hash
	tsBuf  [21]byte
	sumBuf [sha256.Size]byte
}

type HMACSign struct {
	SecretKey []byte
	pool      *sync.Pool
}

func (s HMACSign) acquireHMAC() *pooledHMAC {
	if s.pool != nil {
		return s.pool.Get().(*pooledHMAC)
	}
	return &pooledHMAC{h: hmac.New(sha256.New, s.SecretKey)}
}

func (s HMACSign) releaseHMAC(p *pooledHMAC) {
	if s.pool != nil {
		p.h.Reset()
		s.pool.Put(p)
	}
}

func writeStringNoCopy(h hash.Hash, str string) {
	if len(str) > 0 {
		_, _ = h.Write(unsafe.Slice(unsafe.StringData(str), len(str)))
	}
}

const hmacSHA256Base64Len = 44 // ((32 + 2) / 3) * 4

func (s HMACSign) signInto(out *[hmacSHA256Base64Len + 21]byte, prefix, data string, expire int64) int {
	p := s.acquireHMAC()
	p.tsBuf[0] = ':'
	ts := strconv.AppendInt(p.tsBuf[:1], expire, 10)

	writeStringNoCopy(p.h, prefix)
	writeStringNoCopy(p.h, data)
	_, _ = p.h.Write(ts)

	sum := p.h.Sum(p.sumBuf[:0])
	base64.URLEncoding.Encode(out[:hmacSHA256Base64Len], sum)
	n := hmacSHA256Base64Len + copy(out[hmacSHA256Base64Len:], ts)
	s.releaseHMAC(p)
	return n
}

func (s HMACSign) Sign(data string, expire int64) string {
	var out [hmacSHA256Base64Len + 21]byte
	n := s.signInto(&out, "", data, expire)
	return string(out[:n])
}

// SignAppend appends the signature for data to dst without allocating a separate string.
func (s HMACSign) SignAppend(dst []byte, data string, expire int64) []byte {
	var out [hmacSHA256Base64Len + 21]byte
	n := s.signInto(&out, "", data, expire)
	return append(dst, out[:n]...)
}

// SignPath signs prefix+name without allocating the concatenated path string.
func (s HMACSign) SignPath(prefix, name string, expire int64) string {
	var out [hmacSHA256Base64Len + 21]byte
	n := s.signInto(&out, prefix, name, expire)
	return string(out[:n])
}

// SignPathAppend appends the signature for prefix+name to dst without allocating
// either the concatenated path or an individual signature string.
func (s HMACSign) SignPathAppend(dst []byte, prefix, name string, expire int64) []byte {
	var out [hmacSHA256Base64Len + 21]byte
	n := s.signInto(&out, prefix, name, expire)
	return append(dst, out[:n]...)
}

func (s HMACSign) Verify(data, sign string) error {
	// check whether contains exp time
	colonIdx := strings.LastIndexByte(sign, ':')
	exp := sign[colonIdx+1:]
	if exp == "" {
		return ErrExpireMissing
	}
	// check whether expire time is expired
	expires, err := strconv.ParseInt(exp, 10, 64)
	if err != nil {
		return ErrExpireInvalid
	}
	// if expire time is expired, return error
	if expires < time.Now().Unix() && expires != 0 {
		return ErrSignExpired
	}
	// verify sign in constant time with zero heap allocations
	var out [hmacSHA256Base64Len + 21]byte
	n := s.signInto(&out, "", data, expires)
	if len(sign) != n || subtle.ConstantTimeCompare(out[:n], unsafe.Slice(unsafe.StringData(sign), len(sign))) != 1 {
		return ErrSignInvalid
	}
	return nil
}

func NewHMACSign(secret []byte) Sign {
	key := bytes.Clone(secret)
	return HMACSign{
		SecretKey: key,
		pool: &sync.Pool{
			New: func() any {
				return &pooledHMAC{h: hmac.New(sha256.New, key)}
			},
		},
	}
}
