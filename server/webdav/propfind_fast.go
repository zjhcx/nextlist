package webdav

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/fs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	ixml "github.com/OpenListTeam/OpenList/v4/server/webdav/internal/xml"
	"github.com/cloudwego/hertz/pkg/app"
)

type livePropKind uint8

const (
	livePropUnknown livePropKind = iota
	livePropHidden
	livePropResourceType
	livePropDisplayName
	livePropContentLength
	livePropLastModified
	livePropCreationDate
	livePropContentType
	livePropETag
	livePropSupportedLock
	livePropChecksums
)

type compiledProp struct {
	name xml.Name
	kind livePropKind
}

var (
	allpropDirList = []compiledProp{
		{name: xml.Name{Space: "DAV:", Local: "resourcetype"}, kind: livePropResourceType},
		{name: xml.Name{Space: "DAV:", Local: "displayname"}, kind: livePropDisplayName},
		{name: xml.Name{Space: "DAV:", Local: "getlastmodified"}, kind: livePropLastModified},
		{name: xml.Name{Space: "DAV:", Local: "creationdate"}, kind: livePropCreationDate},
		{name: xml.Name{Space: "DAV:", Local: "supportedlock"}, kind: livePropSupportedLock},
	}
	allpropFileList = []compiledProp{
		{name: xml.Name{Space: "DAV:", Local: "resourcetype"}, kind: livePropResourceType},
		{name: xml.Name{Space: "DAV:", Local: "displayname"}, kind: livePropDisplayName},
		{name: xml.Name{Space: "DAV:", Local: "getcontentlength"}, kind: livePropContentLength},
		{name: xml.Name{Space: "DAV:", Local: "getlastmodified"}, kind: livePropLastModified},
		{name: xml.Name{Space: "DAV:", Local: "creationdate"}, kind: livePropCreationDate},
		{name: xml.Name{Space: "DAV:", Local: "getcontenttype"}, kind: livePropContentType},
		{name: xml.Name{Space: "DAV:", Local: "getetag"}, kind: livePropETag},
		{name: xml.Name{Space: "DAV:", Local: "supportedlock"}, kind: livePropSupportedLock},
		{name: xml.Name{Space: "http://owncloud.org/ns", Local: "checksums"}, kind: livePropChecksums},
	}
	emptyStructSingleton = new(struct{})
	propfindScratchPool  = sync.Pool{
		New: func() any {
			b := make([]byte, 0, 16384)
			return &b
		},
	}
)

func classifyLiveProp(pn xml.Name) (kind livePropKind, dirOK, fileOK bool) {
	if pn.Space == "DAV:" {
		switch pn.Local {
		case "resourcetype":
			return livePropResourceType, true, true
		case "displayname":
			return livePropDisplayName, true, true
		case "getcontentlength":
			return livePropContentLength, false, true
		case "getlastmodified":
			return livePropLastModified, true, true
		case "creationdate":
			return livePropCreationDate, true, true
		case "getcontenttype":
			return livePropContentType, false, true
		case "getetag":
			return livePropETag, false, true
		case "supportedlock":
			return livePropSupportedLock, true, true
		case "getcontentlanguage", "lockdiscovery":
			return livePropHidden, false, false
		}
		return livePropUnknown, false, false
	}
	if pn.Space == "http://owncloud.org/ns" && pn.Local == "checksums" {
		return livePropChecksums, false, true
	}
	return livePropUnknown, false, false
}

func isSimpleXMLNCName(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') ||
			(i > 0 && (('0' <= c && c <= '9') || c == '-' || c == '.' || c == '_')) ||
			c == '_' {
			continue
		}
		return false
	}
	return true
}

func canStreamFastPropfind(pf propfind) bool {
	for _, pn := range pf.Prop {
		if !isSimpleXMLNCName(pn.Local) {
			return false
		}
	}
	for _, pn := range pf.Include {
		if !isSimpleXMLNCName(pn.Local) {
			return false
		}
	}
	return true
}

type propfindFastPlan struct {
	propname     bool
	creationFmt  string
	fileOK       []compiledProp
	fileNotFound []compiledProp
	dirOK        []compiledProp
	dirNotFound  []compiledProp
}

func buildPropfindFastPlan(pf propfind, userAgent string) propfindFastPlan {
	creationFmt := time.RFC3339
	if containsASCIIFold(userAgent, "microsoft-webdav") {
		creationFmt = http.TimeFormat
	}
	if pf.Propname != nil {
		return propfindFastPlan{
			propname:    true,
			creationFmt: creationFmt,
			fileOK:      allpropFileList,
			dirOK:       allpropDirList,
		}
	}
	if pf.Allprop != nil {
		return propfindFastPlan{
			creationFmt: creationFmt,
			fileOK:      allpropFileList,
			dirOK:       allpropDirList,
		}
	}
	n := len(pf.Prop)
	plan := propfindFastPlan{
		creationFmt: creationFmt,
		fileOK:      make([]compiledProp, 0, n),
		dirOK:       make([]compiledProp, 0, n),
	}
	for _, pn := range pf.Prop {
		kind, dirOK, fileOK := classifyLiveProp(pn)
		cp := compiledProp{name: pn, kind: kind}
		if fileOK {
			plan.fileOK = append(plan.fileOK, cp)
		} else {
			plan.fileNotFound = append(plan.fileNotFound, cp)
		}
		if dirOK {
			plan.dirOK = append(plan.dirOK, cp)
		} else {
			plan.dirNotFound = append(plan.dirNotFound, cp)
		}
	}
	return plan
}

func isUnescapedHrefSegment(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || ('0' <= c && c <= '9') ||
			c == '/' || c == '-' || c == '_' || c == '.' || c == '~' {
			continue
		}
		return false
	}
	return true
}

func appendXMLEscapedString(dst []byte, s string) []byte {
	start := 0
	for i := 0; i < len(s); i++ {
		var esc string
		switch s[i] {
		case '&':
			esc = "&amp;"
		case '<':
			esc = "&lt;"
		case '>':
			esc = "&gt;"
		case '"':
			esc = "&#34;"
		case '\'':
			esc = "&#39;"
		default:
			continue
		}
		dst = append(dst, s[start:i]...)
		dst = append(dst, esc...)
		start = i + 1
	}
	return append(dst, s[start:]...)
}

func appendHrefFast(dst []byte, dirPrefix, childName string, isDir bool) []byte {
	if isUnescapedHrefSegment(dirPrefix) && isUnescapedHrefSegment(childName) {
		dst = append(dst, dirPrefix...)
		dst = append(dst, childName...)
		if isDir && (len(dirPrefix)+len(childName) != 1 || dirPrefix != "/") {
			dst = append(dst, '/')
		}
		return dst
	}
	raw := dirPrefix + childName
	if isDir && raw != "/" {
		raw += "/"
	}
	escaped := (&url.URL{Path: raw}).EscapedPath()
	return appendXMLEscapedString(dst, escaped)
}

func appendPropEmptyTag(dst []byte, pn xml.Name) []byte {
	if pn.Space == "DAV:" {
		dst = append(dst, "<D:"...)
		dst = append(dst, pn.Local...)
		return append(dst, "/>"...)
	}
	dst = append(dst, '<')
	dst = append(dst, pn.Local...)
	if pn.Space != "" {
		dst = append(dst, ` xmlns="`...)
		dst = appendXMLEscapedString(dst, pn.Space)
		dst = append(dst, '"')
	}
	return append(dst, "/>"...)
}

func appendFastETag(ctx context.Context, dst []byte, fi model.Obj) ([]byte, error) {
	if do, ok := fi.(ETager); ok {
		etag, err := do.ETag(ctx)
		if !errors.Is(err, ErrNotImplemented) {
			if err != nil {
				return dst, err
			}
			return append(dst, etag...), nil
		}
	}
	hash := ""
	for _, v := range fi.GetHash().Export() {
		if v > hash {
			hash = v
		}
	}
	dst = append(dst, '"')
	if len(hash) > 0 {
		dst = append(dst, hash...)
	} else {
		dst = strconv.AppendInt(dst, fi.ModTime().Unix(), 16)
		dst = append(dst, '-')
		dst = strconv.AppendInt(dst, fi.GetSize(), 16)
	}
	return append(dst, '"'), nil
}

func appendLivePropValue(ctx context.Context, dst []byte, cp compiledProp, fi model.Obj, isDir bool, creationFmt string) ([]byte, error) {
	switch cp.kind {
	case livePropResourceType:
		if isDir {
			return append(dst, `<D:resourcetype><D:collection xmlns:D="DAV:"/></D:resourcetype>`...), nil
		}
		return append(dst, `<D:resourcetype/>`...), nil
	case livePropDisplayName:
		name := fi.GetName()
		if name == "" || slashClean(name) == "/" {
			return append(dst, `<D:displayname/>`...), nil
		}
		dst = append(dst, `<D:displayname>`...)
		dst = appendXMLEscapedString(dst, name)
		return append(dst, `</D:displayname>`...), nil
	case livePropContentLength:
		dst = append(dst, `<D:getcontentlength>`...)
		dst = strconv.AppendInt(dst, fi.GetSize(), 10)
		return append(dst, `</D:getcontentlength>`...), nil
	case livePropLastModified:
		dst = append(dst, `<D:getlastmodified>`...)
		dst = fi.ModTime().UTC().AppendFormat(dst, http.TimeFormat)
		return append(dst, `</D:getlastmodified>`...), nil
	case livePropCreationDate:
		dst = append(dst, `<D:creationdate>`...)
		dst = fi.CreateTime().UTC().AppendFormat(dst, creationFmt)
		return append(dst, `</D:creationdate>`...), nil
	case livePropContentType:
		dst = append(dst, `<D:getcontenttype>`...)
		dst = appendXMLEscapedString(dst, utils.GetMimeType(fi.GetName()))
		return append(dst, `</D:getcontenttype>`...), nil
	case livePropETag:
		dst = append(dst, `<D:getetag>`...)
		var err error
		dst, err = appendFastETag(ctx, dst, fi)
		if err != nil {
			return dst, err
		}
		return append(dst, `</D:getetag>`...), nil
	case livePropSupportedLock:
		return append(dst, `<D:supportedlock><D:lockentry xmlns:D="DAV:"><D:lockscope><D:exclusive/></D:lockscope><D:locktype><D:write/></D:locktype></D:lockentry></D:supportedlock>`...), nil
	case livePropChecksums:
		hashes := fi.GetHash().Export()
		if len(hashes) == 0 {
			return append(dst, `<checksums xmlns="http://owncloud.org/ns"/>`...), nil
		}
		dst = append(dst, `<checksums xmlns="http://owncloud.org/ns">`...)
		for ht, hv := range hashes {
			dst = append(dst, `<checksum>`...)
			dst = append(dst, ht.Name...)
			dst = append(dst, ':')
			dst = append(dst, hv...)
			dst = append(dst, `</checksum>`...)
		}
		return append(dst, `</checksums>`...), nil
	default:
		return appendPropEmptyTag(dst, cp.name), nil
	}
}

func appendFastPropfindResponse(
	ctx context.Context,
	dst []byte,
	plan *propfindFastPlan,
	hrefDirPrefix string,
	hrefChildName string,
	fi model.Obj,
) ([]byte, error) {
	isDir := fi.IsDir()
	dst = append(dst, `<D:response><D:href>`...)
	dst = appendHrefFast(dst, hrefDirPrefix, hrefChildName, isDir)
	dst = append(dst, `</D:href>`...)

	okProps := plan.fileOK
	notFoundProps := plan.fileNotFound
	if isDir {
		okProps = plan.dirOK
		notFoundProps = plan.dirNotFound
	}

	if len(okProps) > 0 || len(notFoundProps) == 0 {
		dst = append(dst, `<D:propstat><D:prop>`...)
		if plan.propname {
			for _, cp := range okProps {
				dst = appendPropEmptyTag(dst, cp.name)
			}
		} else {
			var err error
			for _, cp := range okProps {
				dst, err = appendLivePropValue(ctx, dst, cp, fi, isDir, plan.creationFmt)
				if err != nil {
					return dst, err
				}
			}
		}
		dst = append(dst, `</D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat>`...)
	}

	if len(notFoundProps) > 0 {
		dst = append(dst, `<D:propstat><D:prop>`...)
		for _, cp := range notFoundProps {
			dst = appendPropEmptyTag(dst, cp.name)
		}
		dst = append(dst, `</D:prop><D:status>HTTP/1.1 404 Not Found</D:status></D:propstat>`...)
	}

	return append(dst, `</D:response>`...), nil
}

const (
	fastMultistatusOpen  = `<?xml version="1.0" encoding="UTF-8"?><D:multistatus xmlns:D="DAV:">`
	fastMultistatusClose = `</D:multistatus>`
)

func readPropfindBytes(body []byte) (pf propfind, status int, err error) {
	const maxBody = 64 << 10
	if len(body) >= maxBody {
		return propfind{}, http.StatusRequestEntityTooLarge, nil
	}
	if len(body) == 0 {
		return propfind{Allprop: emptyStructSingleton}, 0, nil
	}
	if hasEmptyNamespacePrefix(body) {
		return propfind{}, http.StatusBadRequest, errInvalidPropfind
	}
	if err = ixml.NewDecoder(bytes.NewReader(body)).Decode(&pf); err != nil {
		return propfind{}, http.StatusBadRequest, err
	}
	if pf.Allprop == nil && pf.Include != nil {
		return propfind{}, http.StatusBadRequest, errInvalidPropfind
	}
	if pf.Allprop != nil && (pf.Prop != nil || pf.Propname != nil) {
		return propfind{}, http.StatusBadRequest, errInvalidPropfind
	}
	if pf.Prop != nil && pf.Propname != nil {
		return propfind{}, http.StatusBadRequest, errInvalidPropfind
	}
	if pf.Propname == nil && pf.Allprop == nil && pf.Prop == nil {
		return propfind{}, http.StatusBadRequest, errInvalidPropfind
	}
	return pf, 0, nil
}

func (h *Handler) buildFastPropfindBody(
	ctx context.Context,
	user *model.User,
	reqPath string,
	fi model.Obj,
	depth int,
	plan *propfindFastPlan,
) ([]byte, error) {
	rootHref := path.Join(h.Prefix, strings.TrimPrefix(reqPath, user.BasePath))
	if rootHref == "" && fi.IsDir() {
		rootHref = "/"
	}

	perItemBytes := 560
	if plan.propname {
		perItemBytes = 240
	}

	if !fi.IsDir() || depth == 0 {
		buf := make([]byte, 0, len(fastMultistatusOpen)+perItemBytes+len(fastMultistatusClose))
		buf = append(buf, fastMultistatusOpen...)
		var err error
		buf, err = appendFastPropfindResponse(ctx, buf, plan, rootHref, "", fi)
		if err != nil {
			return nil, err
		}
		return append(buf, fastMultistatusClose...), nil
	}

	if depth == 1 {
		meta, _ := op.GetNearestMeta(reqPath)
		objs, err := fs.List(context.WithValue(ctx, conf.MetaKey, meta), reqPath, &fs.ListArgs{ReadOnly: true})
		if err != nil {
			return nil, err
		}
		buf := make([]byte, 0, len(fastMultistatusOpen)+(len(objs)+1)*perItemBytes+len(fastMultistatusClose))
		buf = append(buf, fastMultistatusOpen...)
		buf, err = appendFastPropfindResponse(ctx, buf, plan, rootHref, "", fi)
		if err != nil {
			return nil, err
		}
		childHrefPrefix := rootHref
		if h.Prefix == "" && user.BasePath == "/" && reqPath == "/" {
			childHrefPrefix = ""
		} else if !strings.HasSuffix(childHrefPrefix, "/") {
			childHrefPrefix += "/"
		}
		for _, child := range objs {
			name := child.GetName()
			if name == "" || name == "." || name == ".." || strings.IndexByte(name, '/') >= 0 {
				childPath := path.Join(reqPath, name)
				childHref := path.Join(h.Prefix, strings.TrimPrefix(childPath, user.BasePath))
				buf, err = appendFastPropfindResponse(ctx, buf, plan, childHref, "", child)
			} else {
				buf, err = appendFastPropfindResponse(ctx, buf, plan, childHrefPrefix, name, child)
			}
			if err != nil {
				return nil, err
			}
		}
		return append(buf, fastMultistatusClose...), nil
	}

	buf := make([]byte, 0, 8192)
	buf = append(buf, fastMultistatusOpen...)
	walkErr := walkFS(ctx, depth, reqPath, fi, func(currentPath string, info model.Obj, err error) error {
		if err != nil {
			if currentPath == reqPath {
				return err
			}
			return filepath.SkipDir
		}
		href := path.Join(h.Prefix, strings.TrimPrefix(currentPath, user.BasePath))
		if href == "" && info.IsDir() {
			href = "/"
		}
		buf, err = appendFastPropfindResponse(ctx, buf, plan, href, "", info)
		return err
	})
	if walkErr != nil {
		return nil, walkErr
	}
	return append(buf, fastMultistatusClose...), nil
}

// ServeHertzPropfind handles PROPFIND directly on a Hertz RequestContext without
// going through net/http adaptor.HertzHandler or double-buffering the XML payload.
// It returns false when the request is not eligible for the direct Hertz path so
// the caller can fall back to common.HertzServeHTTP.
func (h *Handler) ServeHertzPropfind(ctx context.Context, c *app.RequestContext) bool {
	if h == nil || h.LockSystem == nil {
		return false
	}
	if !bytes.Equal(c.Request.Method(), []byte("PROPFIND")) {
		return false
	}
	if common.GetUploadLimiter(ctx) != nil || common.GetDownloadLimiter(ctx) != nil {
		return false
	}
	rawOrig := c.Request.URI().PathOriginal()
	if len(rawOrig) == 0 || bytes.IndexByte(rawOrig, '%') >= 0 || bytes.IndexByte(rawOrig, '?') >= 0 {
		return false
	}
	if c.Request.IsBodyStream() {
		return false
	}

	urlPath := string(rawOrig)
	writeErrStatus := func(status int, err error) bool {
		c.Response.SetStatusCode(status)
		if status != http.StatusNoContent {
			c.Response.SetBodyString(StatusText(status))
		}
		if h.Logger != nil && err != nil {
			h.Logger(&http.Request{Method: "PROPFIND", URL: &url.URL{Path: urlPath}}, err)
		}
		return true
	}

	reqPath, status, err := h.stripPrefix(urlPath)
	if err != nil {
		return writeErrStatus(status, err)
	}
	user, _ := ctx.Value(conf.UserKey).(*model.User)
	if user == nil {
		return false
	}
	password, _ := ctx.Value(conf.MetaPassKey).(string)
	reqPath, err = user.JoinPath(reqPath)
	if err != nil {
		return writeErrStatus(http.StatusForbidden, err)
	}
	meta, err := op.GetNearestMeta(reqPath)
	if err != nil && !errors.Is(err, errs.MetaNotFound) {
		return writeErrStatus(http.StatusInternalServerError, err)
	}
	if !common.CanAccess(user, meta, reqPath, password) {
		return writeErrStatus(http.StatusForbidden, errs.PermissionDenied)
	}
	depth := infiniteDepth
	if hdr := c.Request.Header.Peek("Depth"); len(hdr) > 0 {
		depth = parseDepth(string(hdr))
		if depth == invalidDepth {
			return writeErrStatus(http.StatusBadRequest, errInvalidDepth)
		}
	}
	pf, status, err := readPropfindBytes(c.Request.Body())
	if err != nil || status != 0 {
		return writeErrStatus(status, err)
	}
	if !canStreamFastPropfind(pf) {
		return false
	}

	fi, err := fs.Get(ctx, reqPath, &fs.GetArgs{})
	if err != nil {
		if errs.IsNotFoundError(err) {
			return writeErrStatus(http.StatusNotFound, err)
		}
		return writeErrStatus(http.StatusInternalServerError, err)
	}

	liveOnly := pf.Propname == nil && pf.Allprop == nil && allLiveProps(pf.Prop)
	if !liveOnly {
		deadPropsByPath, err := preloadDeadProps(ctx, reqPath, fi.IsDir() && depth != 0)
		if err != nil {
			return writeErrStatus(http.StatusInternalServerError, err)
		}
		if len(deadPropsByPath) > 0 {
			return false
		}
	}

	userAgent := string(c.Request.Header.Peek("User-Agent"))
	plan := buildPropfindFastPlan(pf, userAgent)
	body, err := h.buildFastPropfindBody(ctx, user, reqPath, fi, depth, &plan)
	if err != nil {
		return writeErrStatus(http.StatusInternalServerError, err)
	}

	c.Response.Header.Set("Content-Type", "text/xml; charset=utf-8")
	c.Response.SetStatusCode(StatusMulti)
	c.Response.SetBodyRaw(body)
	return true
}

func (h *Handler) writeFastPropfind(
	ctx context.Context,
	w http.ResponseWriter,
	user *model.User,
	reqPath string,
	fi model.Obj,
	depth int,
	pf propfind,
	userAgent string,
) error {
	plan := buildPropfindFastPlan(pf, userAgent)

	if brw, ok := w.(*bufferedResponseWriter); ok {
		body, err := h.buildFastPropfindBody(ctx, user, reqPath, fi, depth, &plan)
		if err != nil {
			return err
		}
		brw.Header().Add("Content-Type", "text/xml; charset=utf-8")
		brw.WriteHeader(StatusMulti)
		brw.data = body
		return nil
	}

	scratchPtr := propfindScratchPool.Get().(*[]byte)
	scratch := (*scratchPtr)[:0]
	defer func() {
		if cap(scratch) <= 32768 {
			*scratchPtr = scratch[:0]
			propfindScratchPool.Put(scratchPtr)
		}
	}()

	started := false
	ensureStarted := func() {
		if !started {
			started = true
			w.Header().Add("Content-Type", "text/xml; charset=utf-8")
			w.WriteHeader(StatusMulti)
			scratch = append(scratch, fastMultistatusOpen...)
		}
	}
	flushScratch := func(force bool) error {
		if len(scratch) == 0 || (!force && len(scratch) < 12288) {
			return nil
		}
		_, err := w.Write(scratch)
		scratch = scratch[:0]
		return err
	}

	rootHref := path.Join(h.Prefix, strings.TrimPrefix(reqPath, user.BasePath))
	if rootHref == "" && fi.IsDir() {
		rootHref = "/"
	}

	if !fi.IsDir() || depth == 0 {
		ensureStarted()
		var err error
		scratch, err = appendFastPropfindResponse(ctx, scratch, &plan, rootHref, "", fi)
		if err != nil {
			return err
		}
	} else if depth == 1 {
		meta, _ := op.GetNearestMeta(reqPath)
		objs, err := fs.List(context.WithValue(ctx, conf.MetaKey, meta), reqPath, &fs.ListArgs{ReadOnly: true})
		if err != nil {
			return err
		}
		ensureStarted()
		scratch, err = appendFastPropfindResponse(ctx, scratch, &plan, rootHref, "", fi)
		if err != nil {
			return err
		}
		childHrefPrefix := rootHref
		if h.Prefix == "" && user.BasePath == "/" && reqPath == "/" {
			childHrefPrefix = ""
		} else if !strings.HasSuffix(childHrefPrefix, "/") {
			childHrefPrefix += "/"
		}
		for _, child := range objs {
			name := child.GetName()
			if name == "" || name == "." || name == ".." || strings.IndexByte(name, '/') >= 0 {
				childPath := path.Join(reqPath, name)
				childHref := path.Join(h.Prefix, strings.TrimPrefix(childPath, user.BasePath))
				scratch, err = appendFastPropfindResponse(ctx, scratch, &plan, childHref, "", child)
			} else {
				scratch, err = appendFastPropfindResponse(ctx, scratch, &plan, childHrefPrefix, name, child)
			}
			if err != nil {
				return err
			}
			if err := flushScratch(false); err != nil {
				return err
			}
		}
	} else {
		walkErr := walkFS(ctx, depth, reqPath, fi, func(currentPath string, info model.Obj, err error) error {
			if err != nil {
				if currentPath == reqPath {
					return err
				}
				return filepath.SkipDir
			}
			ensureStarted()
			href := path.Join(h.Prefix, strings.TrimPrefix(currentPath, user.BasePath))
			if href == "" && info.IsDir() {
				href = "/"
			}
			scratch, err = appendFastPropfindResponse(ctx, scratch, &plan, href, "", info)
			if err != nil {
				return err
			}
			return flushScratch(false)
		})
		if walkErr != nil {
			return walkErr
		}
	}

	if !started {
		return nil
	}
	scratch = append(scratch, fastMultistatusClose...)
	return flushScratch(true)
}
