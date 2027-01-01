package mcp

import (
	"context"
	"encoding/json"

	"errors"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/fs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/internal/setting"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/OpenListTeam/OpenList/v4/server/handles"
	"github.com/cloudwego/hertz/pkg/app"
)

type fsListArgs struct {
	Path     string `json:"path"`
	Password string `json:"password"`
	Refresh  bool   `json:"refresh"`
	Page     int    `json:"page"`
	PerPage  int    `json:"per_page"`
}

func (s *Server) callFSList(ctx context.Context, c *app.RequestContext, raw json.RawMessage) (any, *rpcError) {
	args, mcpErr := parseFSListArgs(raw)
	if mcpErr != nil {
		return nil, mcpErr
	}

	user, ok := ctx.Value(conf.UserKey).(*model.User)
	if !ok || user == nil {
		return nil, &rpcError{Code: -32603, Message: "missing user context"}
	}
	if user.IsGuest() && user.Disabled {
		return nil, &rpcError{Code: -32001, Message: "guest user is disabled"}
	}

	reqPath, err := user.JoinPath(args.Path)
	if err != nil {
		return nil, &rpcError{Code: -32003, Message: err.Error()}
	}

	meta, err := op.GetNearestMeta(reqPath)
	if err != nil && !errors.Is(err, errs.MetaNotFound) {
		return nil, &rpcError{Code: -32603, Message: err.Error()}
	}
	if !common.CanAccess(user, meta, reqPath, args.Password) {
		return nil, &rpcError{Code: -32003, Message: "password is incorrect or you have no permission"}
	}

	write := common.CanWrite(user, meta, reqPath)
	writeContentBypass := common.CanWriteContentBypassUserPerms(meta, reqPath)
	canWriteContentAtPath := write && (user.CanWriteContent() || writeContentBypass)
	if args.Refresh && !canWriteContentAtPath {
		return nil, &rpcError{Code: -32003, Message: "refresh without permission"}
	}

	ctx = context.WithValue(ctx, conf.MetaKey, meta)
	objs, err := fs.List(ctx, reqPath, &fs.ListArgs{
		Refresh:            args.Refresh,
		WithStorageDetails: !user.IsGuest() && !setting.GetBool(conf.HideStorageDetails),
		ReadOnly:           true,
	})
	if err != nil {
		return nil, &rpcError{Code: -32603, Message: err.Error()}
	}

	total, paged := paginateObjs(objs, args.Page, args.PerPage)
	return handles.FsListResp{
		Content:            toObjResp(paged, reqPath, isEncrypt(meta, reqPath)),
		Total:              int64(total),
		Write:              write,
		WriteContentBypass: writeContentBypass,
		Provider:           "unknown",
		Readme:             getReadme(meta, reqPath),
		Header:             getHeader(meta, reqPath),
	}, nil
}

func parseFSListArgs(raw json.RawMessage) (*fsListArgs, *rpcError) {
	args := &fsListArgs{
		Page:    1,
		PerPage: model.MaxInt,
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil, &rpcError{Code: -32602, Message: "invalid openlist.fs.list arguments"}
	}

	if err := json.Unmarshal(raw, args); err != nil {
		return nil, &rpcError{Code: -32602, Message: "invalid openlist.fs.list arguments"}
	}
	if args.Path == "" {
		return nil, &rpcError{Code: -32602, Message: "path is required"}
	}
	normalizeFSListArgs(args)
	return args, nil
}

func normalizeFSListArgs(args *fsListArgs) {
	pageReq := model.PageReq{
		Page:    args.Page,
		PerPage: args.PerPage,
	}
	pageReq.Validate()
	args.Page = pageReq.Page
	args.PerPage = pageReq.PerPage
}

func paginateObjs(objs []model.Obj, page, perPage int) (int, []model.Obj) {
	total := len(objs)
	if page < 1 {
		page = 1
	}
	if perPage < 1 {
		perPage = model.MaxInt
	}
	offset := page - 1
	if offset > total/perPage {
		return total, []model.Obj{}
	}
	start := offset * perPage
	if start > total {
		return total, []model.Obj{}
	}
	end := total
	if perPage <= total-start {
		end = start + perPage
	}
	if end > total {
		end = total
	}
	return total, objs[start:end]
}

func fsObjRespWithSign(obj model.Obj, signStr string) handles.ObjResp {
	thumb, _ := model.GetThumb(obj)
	mountDetails, _ := model.GetStorageDetails(obj)
	name, isDir := obj.GetName(), obj.IsDir()
	hash := obj.GetHash()
	modTime := obj.ModTime()
	createTime := obj.CreateTime()
	modStr := common.FormatRFC3339Nano(modTime)
	createdStr := modStr
	if !createTime.Equal(modTime) {
		createdStr = common.FormatRFC3339Nano(createTime)
	}
	return handles.ObjResp{
		Name:         name,
		Size:         obj.GetSize(),
		IsDir:        isDir,
		Modified:     modStr,
		Created:      createdStr,
		Sign:         signStr,
		Thumb:        thumb,
		Type:         utils.GetObjType(name, isDir),
		HashInfoStr:  hash.String(),
		HashInfo:     hash.Export(),
		MountDetails: mountDetails,
	}
}

func fsObjResp(obj model.Obj, parent string, encrypt bool) handles.ObjResp {
	return fsObjRespWithSign(obj, common.Sign(obj, parent, encrypt))
}

func toObjResp(objs []model.Obj, parent string, encrypt bool) []handles.ObjResp {
	n := len(objs)
	if n == 0 {
		return []handles.ObjResp{}
	}
	signer := common.NewBatchSigner(parent, encrypt)
	perObjBytes := 72
	if encrypt {
		perObjBytes += 66
	}
	arena := common.NewStringArena(min(n*perObjBytes, 65536))
	signer.SetArena(&arena)
	resp := make([]handles.ObjResp, n)
	for i, obj := range objs {
		thumb, _ := model.GetThumb(obj)
		mountDetails, _ := model.GetStorageDetails(obj)
		name, isDir := obj.GetName(), obj.IsDir()
		hash := obj.GetHash()
		modStr, createdStr := arena.FormatTimePair(obj.ModTime(), obj.CreateTime())
		resp[i] = handles.ObjResp{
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

func isEncrypt(meta *model.Meta, path string) bool {
	if common.IsStorageSignEnabled(path) {
		return true
	}
	if meta == nil || meta.Password == "" {
		return false
	}
	return common.MetaCoversPath(meta.Path, path, meta.PSub)
}
