package common

import (
	stdpath "path"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/setting"
	"github.com/OpenListTeam/OpenList/v4/internal/sign"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
)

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
}

func NewBatchSigner(parent string, encrypt bool) BatchSigner {
	return BatchSigner{
		parent:  parent,
		encrypt: encrypt,
	}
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
	if name == "" || name == "." || name == ".." || strings.IndexByte(name, '/') >= 0 {
		return sign.SignAt(stdpath.Join(bs.cleanParent, name), bs.expireAt)
	}
	return sign.SignChildAt(bs.parentPrefix, name, bs.expireAt)
}
