package common

import (
	"crypto/subtle"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/dlclark/regexp2"
)

const (
	hideRegexTimeout      = 50 * time.Millisecond
	maxCachedHidePatterns = 256
)

var (
	hideRegexMu    sync.RWMutex
	hideRegexCache = make(map[string][]*regexp2.Regexp)
)

func getCompiledHideRegexes(hides string) []*regexp2.Regexp {
	hideRegexMu.RLock()
	cached, ok := hideRegexCache[hides]
	hideRegexMu.RUnlock()
	if ok {
		return cached
	}
	var compiled []*regexp2.Regexp
	for hide := range strings.SplitSeq(hides, "\n") {
		if hide == "" {
			continue
		}
		re, err := regexp2.Compile(hide, regexp2.None)
		if err != nil {
			continue
		}
		re.MatchTimeout = hideRegexTimeout
		compiled = append(compiled, re)
	}
	hideRegexMu.Lock()
	if len(hideRegexCache) >= maxCachedHidePatterns {
		clear(hideRegexCache)
	}
	hideRegexCache[hides] = compiled
	hideRegexMu.Unlock()
	return compiled
}

func IsStorageSignEnabled(rawPath string) bool {
	storage := op.GetBalancedStorage(rawPath)
	return storage != nil && storage.GetStorage().EnableSign
}

// ReadRestricted reports whether the user needs a path check for this metadata.
// Internal requests (nil user) bypass per-user read restrictions.
func ReadRestricted(user *model.User, meta *model.Meta) bool {
	return user != nil && meta != nil && len(meta.ReadUsers) > 0 && !slices.Contains(meta.ReadUsers, user.ID)
}

func CanRead(user *model.User, meta *model.Meta, path string) bool {
	return !ReadRestricted(user, meta) || !MetaCoversPath(meta.Path, path, meta.ReadUsersSub)
}

func CanWrite(user *model.User, meta *model.Meta, path string) bool {
	// nil user is treated as internal/system context and bypasses per-user write restrictions
	if user == nil {
		return true
	}
	if meta != nil && len(meta.WriteUsers) > 0 && !slices.Contains(meta.WriteUsers, user.ID) && MetaCoversPath(meta.Path, path, meta.WriteUsersSub) {
		return false
	}
	return true
}

func CanWriteContentBypassUserPerms(meta *model.Meta, path string) bool {
	if meta == nil || !meta.Write {
		return false
	}
	if utils.PathEqual(meta.Path, path) {
		return true
	}
	return utils.IsSubPath(meta.Path, path) && meta.WSub
}

func CanAccess(user *model.User, meta *model.Meta, reqPath string, password string) bool {
	// if the reqPath is in hide (only can check the nearest meta) and user can't see hides, can't access
	if meta != nil && !user.CanSeeHides() && meta.Hide != "" &&
		MetaCoversPath(meta.Path, path.Dir(reqPath), meta.HSub) { // the meta should apply to the parent of current path
		baseName := path.Base(reqPath)
		for _, re := range getCompiledHideRegexes(meta.Hide) {
			if isMatch, _ := re.MatchString(baseName); isMatch {
				return false
			}
		}
	}
	if !CanRead(user, meta, reqPath) {
		return false
	}
	// if is not guest and can access without password
	if user.CanAccessWithoutPassword() {
		return true
	}
	// if meta is nil or password is empty, can access
	if meta == nil || meta.Password == "" {
		return true
	}
	// if meta doesn't apply to sub_folder, can access
	if !MetaCoversPath(meta.Path, reqPath, meta.PSub) {
		return true
	}
	// validate password in constant time
	return subtle.ConstantTimeCompare([]byte(meta.Password), []byte(password)) == 1
}

func isASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func MetaCoversPath(metaPath, reqPath string, applyToSubFolder bool) bool {
	metaPath = utils.FixAndCleanPath(metaPath)
	reqPath = utils.FixAndCleanPath(reqPath)
	if strings.EqualFold(metaPath, reqPath) {
		return true
	}
	if !applyToSubFolder {
		return false
	}
	if metaPath == "/" {
		return true
	}
	if len(reqPath) > len(metaPath) && reqPath[len(metaPath)] == '/' && strings.EqualFold(metaPath, reqPath[:len(metaPath)]) {
		return true
	}
	if isASCIIString(metaPath) && isASCIIString(reqPath) {
		return false
	}
	for {
		idx := strings.LastIndexByte(reqPath, '/')
		if idx <= 0 {
			return false
		}
		reqPath = reqPath[:idx]
		if strings.EqualFold(metaPath, reqPath) {
			return true
		}
	}
}

// ShouldProxy reports whether downloads from storage for filename must be proxied.
func ShouldProxy(storage driver.Driver, filename string) bool {
	if storage.Config().MustProxy() || storage.GetStorage().WebProxy {
		return true
	}
	return utils.IsProxyExt(filename)
}
