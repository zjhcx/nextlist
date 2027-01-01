package common

import (
	stdpath "path"
	"strings"
	"time"
	"unsafe"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/setting"
	"github.com/OpenListTeam/OpenList/v4/internal/sign"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
)

const zeroTimeRFC3339 = "0001-01-01T00:00:00Z"

// FormatRFC3339Nano formats t identically to time.Time.MarshalJSON without quotes,
// returning a static literal for the zero value.
func FormatRFC3339Nano(t time.Time) string {
	if t.IsZero() {
		return zeroTimeRFC3339
	}
	return t.Format(time.RFC3339Nano)
}

// StringArena packs many short-lived immutable response strings (timestamps,
// signatures, hashinfo JSON) into a single pointer-free (NOSCAN) byte slab so a
// 100-item listing allocates 1 byte buffer instead of hundreds of heap strings.
// If capacity is exceeded, a new slab is allocated without mutating prior slabs.
type StringArena struct {
	buf []byte
}

func NewStringArena(capacity int) StringArena {
	if capacity <= 0 {
		return StringArena{}
	}
	return StringArena{buf: make([]byte, 0, capacity)}
}

func (a *StringArena) reserve(need int) {
	if cap(a.buf)-len(a.buf) < need {
		newCap := max(need, 2048)
		if c := cap(a.buf); c >= 1024 && c < 65536 {
			newCap = max(newCap, c)
		}
		a.buf = make([]byte, 0, newCap)
	}
}

func (a *StringArena) FormatTime(t time.Time) string {
	if t.IsZero() {
		return zeroTimeRFC3339
	}
	a.reserve(40)
	start := len(a.buf)
	a.buf = t.AppendFormat(a.buf, time.RFC3339Nano)
	return unsafe.String(&a.buf[start], len(a.buf)-start)
}

func (a *StringArena) FormatTimePair(modified, created time.Time) (string, string) {
	modStr := a.FormatTime(modified)
	if created.Equal(modified) {
		return modStr, modStr
	}
	return modStr, a.FormatTime(created)
}

func (a *StringArena) FormatHashInfo(hi utils.HashInfo) string {
	m := hi.Export()
	if m == nil {
		return "null"
	}
	if len(m) == 0 {
		return "{}"
	}
	a.reserve(len(m)*96 + 16)
	start := len(a.buf)
	if out, lit, ok := hi.AppendJSON(a.buf); ok {
		if lit != "" {
			return lit
		}
		a.buf = out
		if len(a.buf) > start {
			return unsafe.String(&a.buf[start], len(a.buf)-start)
		}
		return ""
	}
	return hi.String()
}

func Sign(obj model.Obj, parent string, encrypt bool) string {
	if obj.IsDir() || (!encrypt && !setting.GetBool(conf.SignAll)) {
		return ""
	}
	return sign.Sign(stdpath.Join(parent, obj.GetName()))
}

// BatchSigner amortizes setting lookups, expiration timestamp computation, and
// parent path cleaning across all files in a single directory listing response.
// Settings are queried lazily upon seeing the first non-directory object.
type BatchSigner struct {
	parent       string
	encrypt      bool
	initialized  bool
	enabled      bool
	cleanParent  string
	parentPrefix string
	expireAt     int64
	arena        *StringArena
}

func NewBatchSigner(parent string, encrypt bool) BatchSigner {
	return BatchSigner{
		parent:  parent,
		encrypt: encrypt,
	}
}

func (bs *BatchSigner) SetArena(a *StringArena) {
	bs.arena = a
}

func (bs *BatchSigner) Enabled() bool {
	if !bs.initialized {
		bs.init()
	}
	return bs.enabled
}

func (bs *BatchSigner) init() {
	bs.initialized = true
	if !bs.encrypt && !setting.GetBool(conf.SignAll) {
		return
	}
	cleanParent := utils.FixAndCleanPath(bs.parent)
	parentPrefix := "/"
	if cleanParent != "/" {
		parentPrefix = cleanParent + "/"
	}
	bs.enabled = true
	bs.cleanParent = cleanParent
	bs.parentPrefix = parentPrefix
	bs.expireAt = sign.ExpireAt()
}

func (bs *BatchSigner) Sign(obj model.Obj) string {
	if obj.IsDir() {
		return ""
	}
	if !bs.initialized {
		bs.init()
	}
	if !bs.enabled {
		return ""
	}
	name := obj.GetName()
	irregular := name == "" || name == "." || name == ".." || strings.IndexByte(name, '/') >= 0
	if bs.arena != nil {
		bs.arena.reserve(68)
		start := len(bs.arena.buf)
		if irregular {
			bs.arena.buf = sign.SignAtAppend(bs.arena.buf, stdpath.Join(bs.cleanParent, name), bs.expireAt)
		} else {
			bs.arena.buf = sign.SignChildAtAppend(bs.arena.buf, bs.parentPrefix, name, bs.expireAt)
		}
		return unsafe.String(&bs.arena.buf[start], len(bs.arena.buf)-start)
	}
	if irregular {
		return sign.SignAt(stdpath.Join(bs.cleanParent, name), bs.expireAt)
	}
	return sign.SignChildAt(bs.parentPrefix, name, bs.expireAt)
}
