package sign

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/setting"
	"github.com/OpenListTeam/OpenList/v4/pkg/sign"
)

var once sync.Once
var instancePtr atomic.Pointer[sign.HMACSign]

func getSigner() *sign.HMACSign {
	once.Do(Instance)
	return instancePtr.Load()
}

// ExpireAt computes the signature expiration unix timestamp (0 if link_expiration is 0).
func ExpireAt() int64 {
	expire := setting.GetInt(conf.LinkExpiration, 0)
	if expire == 0 {
		return 0
	}
	return time.Now().Add(time.Duration(expire) * time.Hour).Unix()
}

// SignAt signs data using a precomputed expiration unix timestamp.
func SignAt(data string, expireAt int64) string {
	return getSigner().Sign(data, expireAt)
}

// SignAtAppend appends the signature for data to dst using a precomputed expiration unix timestamp.
func SignAtAppend(dst []byte, data string, expireAt int64) []byte {
	return getSigner().SignAppend(dst, data, expireAt)
}

// SignChildAt signs parentPrefix+name using a precomputed expiration unix timestamp
// without allocating the concatenated child path string.
func SignChildAt(parentPrefix, name string, expireAt int64) string {
	return getSigner().SignPath(parentPrefix, name, expireAt)
}

// SignChildAtAppend appends the signature for parentPrefix+name to dst without
// allocating either the child path or an individual signature string.
func SignChildAtAppend(dst []byte, parentPrefix, name string, expireAt int64) []byte {
	return getSigner().SignPathAppend(dst, parentPrefix, name, expireAt)
}

func Sign(data string) string {
	expire := setting.GetInt(conf.LinkExpiration, 0)
	if expire == 0 {
		return NotExpired(data)
	}
	return WithDuration(data, time.Duration(expire)*time.Hour)
}

func WithDuration(data string, d time.Duration) string {
	return getSigner().Sign(data, time.Now().Add(d).Unix())
}

func NotExpired(data string) string {
	return getSigner().Sign(data, 0)
}

func Verify(data string, s string) error {
	return getSigner().Verify(data, s)
}

func Instance() {
	s := sign.NewHMACSign([]byte(setting.GetStr(conf.Token))).(sign.HMACSign)
	instancePtr.Store(&s)
}
