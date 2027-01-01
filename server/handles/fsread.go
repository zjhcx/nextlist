package handles

import (
	"context"
	stdpath "path"
	"strings"

	"errors"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/fs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/internal/setting"
	"github.com/OpenListTeam/OpenList/v4/internal/sign"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/cloudwego/hertz/pkg/app"
)

type ListReq struct {
	model.PageReq
	Path     string `json:"path" form:"path"`
	Password string `json:"password" form:"password"`
	Refresh  bool   `json:"refresh"`
}

type DirReq struct {
	Path      string `json:"path" form:"path"`
	Password  string `json:"password" form:"password"`
	ForceRoot bool   `json:"force_root" form:"force_root"`
}

type ObjResp struct {
	Name         string                     `json:"name"`
	Size         int64                      `json:"size"`
	IsDir        bool                       `json:"is_dir"`
	Modified     string                     `json:"modified"`
	Created      string                     `json:"created"`
	Sign         string                     `json:"sign"`
	Thumb        string                     `json:"thumb"`
	Type         int                        `json:"type"`
	HashInfoStr  string                     `json:"hashinfo"`
	HashInfo     map[*utils.HashType]string `json:"hash_info"`
	MountDetails *model.StorageDetails      `json:"mount_details,omitempty"`
}

type FsListResp struct {
	Content            []ObjResp `json:"content"`
	Total              int64     `json:"total"`
	Readme             string    `json:"readme"`
	Header             string    `json:"header"`
	Write              bool      `json:"write"`
	WriteContentBypass bool      `json:"write_content_bypass"`
	Provider           string    `json:"provider"`
	DirectUploadTools  []string  `json:"direct_upload_tools,omitempty"`
}

func FsListSplit(ctx context.Context, c *app.RequestContext) {
	var req ListReq
	if err := c.BindAndValidate(&req); err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	req.Validate()
	if strings.HasPrefix(req.Path, "/@s") {
		req.Path = strings.TrimPrefix(req.Path, "/@s")
		SharingList(ctx, c, &req)
		return
	}
	user := ctx.Value(conf.UserKey).(*model.User)
	if user.IsGuest() && user.Disabled {
		common.ErrorStrResp(c, "Guest user is disabled, login please", 401)
		return
	}
	FsList(ctx, c, &req, user)
}

func FsList(ctx context.Context, c *app.RequestContext, req *ListReq, user *model.User) {
	reqPath, err := user.JoinPath(req.Path)
	if err != nil {
		common.ErrorResp(c, err, 403)
		return
	}
	meta, err := op.GetNearestMeta(reqPath)
	if err != nil && !errors.Is(err, errs.MetaNotFound) {
		common.ErrorResp(c, err, 500, true)
		return
	}
	ctx = common.ContentWithValues(ctx, conf.MetaKey, meta)
	if !common.CanAccess(user, meta, reqPath, req.Password) {
		common.ErrorStrResp(c, "password is incorrect or you have no permission", 403)
		return
	}
	canWrite := common.CanWrite(user, meta, reqPath)
	canWriteBypass := common.CanWriteContentBypassUserPerms(meta, reqPath)
	canWriteContentAtPath := canWrite && (user.CanWriteContent() || canWriteBypass)
	if req.Refresh && !canWriteContentAtPath {
		common.ErrorStrResp(c, "Refresh without permission", 403)
		return
	}
	objs, err := fs.List(ctx, reqPath, &fs.ListArgs{
		Refresh:            req.Refresh,
		WithStorageDetails: !user.IsGuest() && !setting.GetBool(conf.HideStorageDetails),
		ReadOnly:           true,
	})
	if err != nil {
		common.ErrorResp(c, err, 500)
		return
	}
	total, objs := pagination(objs, &req.PageReq)
	provider := "unknown"
	var directUploadTools []string
	storageSignEnabled := false
	if storage, err := fs.GetStorage(reqPath, &fs.GetStoragesArgs{}); err == nil {
		st := storage.GetStorage()
		provider = st.Driver
		storageSignEnabled = st.EnableSign
		if canWriteContentAtPath {
			directUploadTools = op.GetDirectUploadTools(storage)
		}
	}
	encrypt := storageSignEnabled || isMetaPasswordProtected(meta, reqPath)
	common.SuccessResp(c, FsListResp{
		Content:            toObjsResp(objs, reqPath, encrypt),
		Total:              int64(total),
		Readme:             getReadme(meta, reqPath),
		Header:             getHeader(meta, reqPath),
		Write:              canWrite,
		WriteContentBypass: canWriteBypass,
		Provider:           provider,
		DirectUploadTools:  directUploadTools,
	})
}

func FsDirs(ctx context.Context, c *app.RequestContext) {
	var req DirReq
	if err := c.BindAndValidate(&req); err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	user := ctx.Value(conf.UserKey).(*model.User)
	reqPath := req.Path
	if req.ForceRoot {
		if !user.IsAdmin() {
			common.ErrorStrResp(c, "Permission denied", 403)
			return
		}
	} else {
		tmp, err := user.JoinPath(req.Path)
		if err != nil {
			common.ErrorResp(c, err, 403)
			return
		}
		reqPath = tmp
	}
	meta, err := op.GetNearestMeta(reqPath)
	if err != nil && !errors.Is(err, errs.MetaNotFound) {
		common.ErrorResp(c, err, 500, true)
		return
	}
	ctx = common.ContentWithValues(ctx, conf.MetaKey, meta)
	if !common.CanAccess(user, meta, reqPath, req.Password) {
		common.ErrorStrResp(c, "password is incorrect or you have no permission", 403)
		return
	}
	objs, err := fs.List(ctx, reqPath, &fs.ListArgs{ReadOnly: true})
	if err != nil {
		common.ErrorResp(c, err, 500)
		return
	}
	dirs := filterDirs(objs)
	common.SuccessResp(c, dirs)
}

type DirResp struct {
	Name     string `json:"name"`
	Modified string `json:"modified"`
}

func filterDirs(objs []model.Obj) []DirResp {
	dirCount := 0
	for _, obj := range objs {
		if obj.IsDir() {
			dirCount++
		}
	}
	if dirCount == 0 {
		return nil
	}
	arena := common.NewStringArena(dirCount * 36)
	dirs := make([]DirResp, 0, dirCount)
	for _, obj := range objs {
		if obj.IsDir() {
			dirs = append(dirs, DirResp{
				Name:     obj.GetName(),
				Modified: arena.FormatTime(obj.ModTime()),
			})
		}
	}
	return dirs
}

func getReadme(meta *model.Meta, path string) string {
	if meta != nil && common.MetaCoversPath(meta.Path, path, meta.RSub) {
		return meta.Readme
	}
	return ""
}

func getHeader(meta *model.Meta, path string) string {
	if meta != nil && common.MetaCoversPath(meta.Path, path, meta.HeaderSub) {
		return meta.Header
	}
	return ""
}

func isMetaPasswordProtected(meta *model.Meta, path string) bool {
	if meta == nil || meta.Password == "" {
		return false
	}
	return common.MetaCoversPath(meta.Path, path, meta.PSub)
}

func isEncrypt(meta *model.Meta, path string) bool {
	if common.IsStorageSignEnabled(path) {
		return true
	}
	return isMetaPasswordProtected(meta, path)
}

func pagination(objs []model.Obj, req *model.PageReq) (int, []model.Obj) {
	pageIndex, pageSize := req.Page, req.PerPage
	total := len(objs)
	start := (pageIndex - 1) * pageSize
	if start > total {
		return total, []model.Obj{}
	}
	end := start + pageSize
	if end > total {
		end = total
	}
	return total, objs[start:end]
}

func baseObjResp(obj model.Obj) ObjResp {
	name, isDir := obj.GetName(), obj.IsDir()
	hash := obj.GetHash()
	modTime := obj.ModTime()
	createTime := obj.CreateTime()
	modStr := common.FormatRFC3339Nano(modTime)
	createdStr := modStr
	if !createTime.Equal(modTime) {
		createdStr = common.FormatRFC3339Nano(createTime)
	}
	return ObjResp{
		Name:        name,
		Size:        obj.GetSize(),
		IsDir:       isDir,
		Modified:    modStr,
		Created:     createdStr,
		HashInfoStr: hash.String(),
		HashInfo:    hash.Export(),
		Type:        utils.GetObjType(name, isDir),
	}
}

func fsObjResp(obj model.Obj, parent string, encrypt bool) ObjResp {
	resp := baseObjResp(obj)
	resp.Thumb, _ = model.GetThumb(obj)
	resp.MountDetails, _ = model.GetStorageDetails(obj)
	resp.Sign = common.Sign(obj, parent, encrypt)
	return resp
}

func toObjsResp(objs []model.Obj, parent string, encrypt bool) []ObjResp {
	n := len(objs)
	if n == 0 {
		return nil
	}
	signer := common.NewBatchSigner(parent, encrypt)
	perObjBytes := 72
	if encrypt {
		perObjBytes += 66
	}
	arena := common.NewStringArena(min(n*perObjBytes, 65536))
	signer.SetArena(&arena)
	resp := make([]ObjResp, n)
	for i, obj := range objs {
		name, isDir := obj.GetName(), obj.IsDir()
		hash := obj.GetHash()
		modStr, createdStr := arena.FormatTimePair(obj.ModTime(), obj.CreateTime())
		thumb, _ := model.GetThumb(obj)
		mountDetails, _ := model.GetStorageDetails(obj)
		resp[i] = ObjResp{
			Name:         name,
			Size:         obj.GetSize(),
			IsDir:        isDir,
			Modified:     modStr,
			Created:      createdStr,
			Sign:         signer.Sign(obj),
			Thumb:        thumb,
			Type:         utils.GetObjType(name, isDir),
			HashInfoStr:  arena.FormatHashInfo(hash),
			HashInfo:     hash.Export(),
			MountDetails: mountDetails,
		}
	}
	return resp
}

type FsGetReq struct {
	Path     string `json:"path" form:"path"`
	Password string `json:"password" form:"password"`
}

type FsGetResp struct {
	ObjResp
	RawURL   string    `json:"raw_url"`
	Readme   string    `json:"readme"`
	Header   string    `json:"header"`
	Provider string    `json:"provider"`
	Related  []ObjResp `json:"related"`
}

func FsGetSplit(ctx context.Context, c *app.RequestContext) {
	var req FsGetReq
	if err := c.BindAndValidate(&req); err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	if strings.HasPrefix(req.Path, "/@s") {
		req.Path = strings.TrimPrefix(req.Path, "/@s")
		SharingGet(ctx, c, &req)
		return
	}
	user := ctx.Value(conf.UserKey).(*model.User)
	if user.IsGuest() && user.Disabled {
		common.ErrorStrResp(c, "Guest user is disabled, login please", 401)
		return
	}
	FsGet(ctx, c, &req, user)
}

func FsGet(ctx context.Context, c *app.RequestContext, req *FsGetReq, user *model.User) {
	reqPath, err := user.JoinPath(req.Path)
	if err != nil {
		common.ErrorResp(c, err, 403)
		return
	}
	meta, err := op.GetNearestMeta(reqPath)
	if err != nil && !errors.Is(err, errs.MetaNotFound) {
		common.ErrorResp(c, err, 500, true)
		return
	}
	ctx = context.WithValue(ctx, conf.MetaKey, meta)
	if !common.CanAccess(user, meta, reqPath, req.Password) {
		common.ErrorStrResp(c, "password is incorrect or you have no permission", 403)
		return
	}
	obj, err := fs.Get(ctx, reqPath, &fs.GetArgs{
		WithStorageDetails: !user.IsGuest() && !setting.GetBool(conf.HideStorageDetails),
	})
	if err != nil {
		common.ErrorResp(c, err, 500)
		return
	}
	var rawURL string

	storage, err := fs.GetStorage(reqPath, &fs.GetStoragesArgs{})
	provider, ok := model.GetProvider(obj)
	if !ok && err == nil {
		provider = storage.Config().Name
	}
	if !obj.IsDir() {
		if err != nil {
			common.ErrorResp(c, err, 500)
			return
		}
		if storage.Config().MustProxy() || storage.GetStorage().WebProxy {
			rawURL = common.GenerateDownProxyURL(storage.GetStorage(), reqPath)
			if rawURL == "" {
				apiBase := common.GetApiUrl(ctx)
				encPath := utils.EncodePath(reqPath, true)
				if isEncrypt(meta, reqPath) || setting.GetBool(conf.SignAll) {
					rawURL = apiBase + "/p" + encPath + "?sign=" + sign.Sign(reqPath)
				} else {
					rawURL = apiBase + "/p" + encPath
				}
			}
		} else {
			// file have raw url
			if url, ok := model.GetUrl(obj); ok {
				rawURL = url
			} else {
				// if storage is not proxy, use raw url by LinkHertz
				link, _, err := common.LinkHertz(ctx, c, reqPath, "", true)
				if err != nil {
					common.ErrorResp(c, err, 500)
					return
				}
				defer link.Close()
				rawURL = link.URL
			}
		}
	}
	parentPath := stdpath.Dir(reqPath)
	var related []model.Obj
	if !obj.IsDir() && utils.GetFileType(obj.GetName()) == conf.VIDEO {
		sameLevelFiles, err := fs.List(ctx, parentPath, &fs.ListArgs{ReadOnly: true})
		if err == nil {
			related = filterRelated(sameLevelFiles, obj)
		}
	}
	parentMeta, _ := op.GetNearestMeta(parentPath)
	common.SuccessResp(c, FsGetResp{
		ObjResp:  fsObjResp(obj, parentPath, isEncrypt(meta, reqPath)),
		RawURL:   rawURL,
		Readme:   getReadme(meta, reqPath),
		Header:   getHeader(meta, reqPath),
		Provider: provider,
		Related:  toObjsResp(related, parentPath, isEncrypt(parentMeta, parentPath)),
	})
}

func filterRelated(objs []model.Obj, obj model.Obj) []model.Obj {
	var related []model.Obj
	nameWithoutExt := strings.TrimSuffix(obj.GetName(), stdpath.Ext(obj.GetName()))
	for _, o := range objs {
		if o.GetName() == obj.GetName() {
			continue
		}
		if strings.HasPrefix(o.GetName(), nameWithoutExt) {
			related = append(related, o)
		}
	}
	return related
}

type FsOtherReq struct {
	model.FsOtherArgs
	Password string `json:"password" form:"password"`
}

func FsOther(ctx context.Context, c *app.RequestContext) {
	var req FsOtherReq
	if err := c.BindAndValidate(&req); err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	user := ctx.Value(conf.UserKey).(*model.User)
	var err error
	req.Path, err = user.JoinPath(req.Path)
	if err != nil {
		common.ErrorResp(c, err, 403)
		return
	}
	meta, err := op.GetNearestMeta(req.Path)
	if err != nil && !errors.Is(err, errs.MetaNotFound) {
		common.ErrorResp(c, err, 500)
		return
	}
	ctx = common.ContentWithValues(ctx, conf.MetaKey, meta)
	if !common.CanAccess(user, meta, req.Path, req.Password) {
		common.ErrorStrResp(c, "password is incorrect or you have no permission", 403)
		return
	}
	res, err := fs.Other(ctx, req.FsOtherArgs)
	if err != nil {
		common.ErrorResp(c, err, 500)
		return
	}
	common.SuccessResp(c, res)
}
