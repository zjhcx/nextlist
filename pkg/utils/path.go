package utils

import (
	"net/url"
	stdpath "path"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/errs"
)

// FixAndCleanPath
// The upper layer of the root directory is still the root directory.
// So ".." And "." will be cleared
// for example
// 1. ".." or "." => "/"
// 2. "../..." or "./..." => "/..."
// 3. "../.x." or "./.x." => "/.x."
// 4. "x//\\y" = > "/z/x"
func isCleanSlashPath(p string) bool {
	n := len(p)
	if n == 0 || p[0] != '/' {
		return false
	}
	if n == 1 {
		return true
	}
	if p[n-1] == '/' {
		return false
	}
	for i := 0; i < n; i++ {
		switch p[i] {
		case '\\':
			return false
		case '/':
			next := p[i+1]
			if next == '/' {
				return false
			}
			if next == '.' {
				if i+2 == n || p[i+2] == '/' {
					return false
				}
				if p[i+2] == '.' && (i+3 == n || p[i+3] == '/') {
					return false
				}
			}
		}
	}
	return true
}

func FixAndCleanPath(path string) string {
	if isCleanSlashPath(path) {
		return path
	}
	if strings.IndexByte(path, '\\') >= 0 {
		path = strings.ReplaceAll(path, "\\", "/")
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return stdpath.Clean(path)
}

// PathAddSeparatorSuffix Add path '/' suffix
// for example /root => /root/
func PathAddSeparatorSuffix(path string) string {
	if !strings.HasSuffix(path, "/") {
		path = path + "/"
	}
	return path
}

// PathEqual judge path is equal
func PathEqual(path1, path2 string) bool {
	return FixAndCleanPath(path1) == FixAndCleanPath(path2)
}

func IsSubPath(path string, subPath string) bool {
	path, subPath = FixAndCleanPath(path), FixAndCleanPath(subPath)
	if path == "/" || path == subPath {
		return true
	}
	return len(subPath) > len(path) && subPath[len(path)] == '/' && strings.HasPrefix(subPath, path)
}

func Ext(path string) string {
	return strings.ToLower(SourceExt(path))
}

func SourceExt(path string) string {
	ext := stdpath.Ext(path)
	if len(ext) > 0 && ext[0] == '.' {
		ext = ext[1:]
	}
	return ext
}

var encodePathReplacer = strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23")

func isUnreservedPathChars(p string) bool {
	for i := 0; i < len(p); i++ {
		c := p[i]
		if ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || ('0' <= c && c <= '9') ||
			c == '/' || c == '-' || c == '_' || c == '.' || c == '~' {
			continue
		}
		return false
	}
	return true
}

func EncodePath(path string, all ...bool) string {
	if len(all) == 0 || !all[0] {
		if strings.IndexByte(path, '%') < 0 && strings.IndexByte(path, '?') < 0 && strings.IndexByte(path, '#') < 0 {
			return path
		}
		// "/" is never replaced, so the whole path can be escaped at once
		return encodePathReplacer.Replace(path)
	}
	if isUnreservedPathChars(path) {
		return path
	}
	seg := strings.Split(path, "/")
	for i := range seg {
		seg[i] = url.PathEscape(seg[i])
	}
	return strings.Join(seg, "/")
}

func JoinBasePath(basePath, reqPath string) (string, error) {
	isRelativePath := strings.Contains(reqPath, "..")
	reqPath = FixAndCleanPath(reqPath)
	if isRelativePath && !strings.Contains(reqPath, "..") {
		return "", errs.RelativePath
	}
	cleanBase := FixAndCleanPath(basePath)
	if cleanBase == "/" {
		return reqPath, nil
	}
	if reqPath == "/" {
		return cleanBase, nil
	}
	return cleanBase + reqPath, nil
}

func GetFullPath(mountPath, path string) string {
	actualMount := GetActualMountPath(mountPath)
	if isCleanSlashPath(actualMount) {
		if path == "" || path == "/" {
			return actualMount
		}
		if isCleanSlashPath(path) {
			if actualMount == "/" {
				return path
			}
			return actualMount + path
		}
	}
	return stdpath.Join(actualMount, path)
}

// GetPathHierarchy generates a hierarchy of paths from the given path.
//
// Example:
//  1. "/" => {"/"}
//  2. "" => {"/"}
//  3. "/a/b/c" => {"/", "/a", "/a/b", "/a/b/c"}
//  4. "/a/b/c/d/e.txt" => {"/", "/a", "/a/b", "/a/b/c", "/a/b/c/d", "/a/b/c/d/e.txt"}
//  5. "./a/b///c" => {"/", "/a", "/a/b", "/a/b/c"}
func GetPathHierarchy(path string) []string {
	if path == "" || path == "/" {
		return []string{"/"}
	}

	path = FixAndCleanPath(path)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}

	hierarchy := []string{"/"}

	var currentPath strings.Builder
	for part := range strings.SplitSeq(path, "/") {
		if part == "" {
			continue
		}
		currentPath.WriteString("/")
		currentPath.WriteString(part)
		hierarchy = append(hierarchy, currentPath.String())
	}

	return hierarchy
}
