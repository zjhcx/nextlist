package handles

import (
	"context"
	"fmt"
	stdpath "path"
	"strings"

	"errors"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/fs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/internal/sign"
	"github.com/OpenListTeam/OpenList/v4/internal/task"
	"github.com/OpenListTeam/OpenList/v4/pkg/generic"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/cloudwego/hertz/pkg/app"
	hutils "github.com/cloudwego/hertz/pkg/common/utils"
)

type MkdirOrLinkReq struct {
	Path string `json:"path" form:"path"`
}

func FsMkdir(ctx context.Context, c *app.RequestContext) {
	var req MkdirOrLinkReq
	if err := c.BindAndValidate(&req); err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	user := ctx.Value(conf.UserKey).(*model.User)
	reqPath, err := user.JoinPath(req.Path)
	if err != nil {
		common.ErrorResp(c, err, 403)
		return
	}
	parentPath := stdpath.Dir(reqPath)
	parentMeta, err := op.GetNearestMeta(parentPath)
	if err != nil && !errors.Is(err, errs.MetaNotFound) {
		common.ErrorResp(c, err, 500, true)
		return
	}
	if !user.CanWriteContent() && !common.CanWriteContentBypassUserPerms(parentMeta, parentPath) {
		common.ErrorResp(c, errs.PermissionDenied, 403)
		return
	}
	if !common.CanWrite(user, parentMeta, parentPath) {
		common.ErrorResp(c, errs.PermissionDenied, 403)
		return
	}
	if err := fs.MakeDir(ctx, reqPath); err != nil {
		common.ErrorResp(c, err, 500)
		return
	}
	common.SuccessResp(c)
}

type MoveCopyReq struct {
	SrcDir       string   `json:"src_dir"`
	DstDir       string   `json:"dst_dir"`
	Names        []string `json:"names"`
	Overwrite    bool     `json:"overwrite"`
	SkipExisting bool     `json:"skip_existing"`
	Merge        bool     `json:"merge"`
	FollowSeed   bool     `json:"follow_seed"`
}

// FsMove performs batch move (individual item permission checks skipped for performance).
func FsMove(ctx context.Context, c *app.RequestContext) {
	var req MoveCopyReq
	if err := c.BindAndValidate(&req); err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	if len(req.Names) == 0 {
		common.ErrorStrResp(c, "Empty file names", 400)
		return
	}
	user := ctx.Value(conf.UserKey).(*model.User)
	if !user.CanMove() {
		common.ErrorResp(c, errs.PermissionDenied, 403)
		return
	}
	srcDir, err := user.JoinPath(req.SrcDir)
	if err != nil {
		common.ErrorResp(c, err, 403)
		return
	}
	srcMeta, err := op.GetNearestMeta(srcDir)
	if err != nil && !errors.Is(err, errs.MetaNotFound) {
		common.ErrorResp(c, err, 500, true)
		return
	}
	if !common.CanWrite(user, srcMeta, srcDir) {
		common.ErrorResp(c, errs.PermissionDenied, 403)
		return
	}
	dstDir, err := user.JoinPath(req.DstDir)
	if err != nil {
		common.ErrorResp(c, err, 403)
		return
	}
	dstMeta, err := op.GetNearestMeta(dstDir)
	if err != nil && !errors.Is(err, errs.MetaNotFound) {
		common.ErrorResp(c, err, 500, true)
		return
	}
	if !common.CanWrite(user, dstMeta, dstDir) {
		common.ErrorResp(c, errs.PermissionDenied, 403)
		return
	}
	if !strings.HasSuffix(srcDir, "/") {
		srcDir += "/"
	}
	for i, name := range req.Names {
		if err := checkRelativePath(name); err != nil {
			common.ErrorResp(c, err, 403)
			return
		}
		// ensure req.Names is not a relative path
		srcPath := stdpath.Join(srcDir, name)
		if !strings.HasPrefix(srcPath+"/", srcDir) {
			req.Names[i] = ""
			continue
		}
		req.Names[i] = srcPath
		if !req.Overwrite {
			base := stdpath.Base(srcPath)
			if base == "." || base == "/" {
				common.ErrorStrResp(c, fmt.Sprintf("invalid file name [%s]", name), 400)
				return
			}
			if res, _ := fs.Get(ctx, stdpath.Join(dstDir, base), &fs.GetArgs{NoLog: true}); res != nil {
				if !req.SkipExisting {
					common.ErrorStrResp(c, fmt.Sprintf("file [%s] exists", name), 403)
					return
				}
				req.Names[i] = ""
				continue
			}
		}
	}

	// Create all tasks immediately without any synchronous validation
	// All validation will be done asynchronously in the background
	var addedTasks []task.TaskExtensionInfo
	for i, p := range req.Names {
		if p == "" {
			continue
		}
		t, err := fs.Move(ctx, p, dstDir, len(req.Names) > i+1)
		if t != nil {
			addedTasks = append(addedTasks, t)
		}
		if err != nil {
			common.ErrorResp(c, err, 500)
			return
		}
		if req.FollowSeed {
			seedTasks, followErr := followSeedTransfer(ctx, c, "move", p, dstDir)
			if followErr != nil {
				common.ErrorResp(c, followErr, 500)
				return
			}
			addedTasks = append(addedTasks, seedTasks...)
		}
	}

	// Return immediately with task information
	if len(addedTasks) > 0 {
		common.SuccessResp(c, hutils.H{
			"message": fmt.Sprintf("Successfully created %d move task(s)", len(addedTasks)),
			"tasks":   getTaskInfos(addedTasks),
		})
	} else {
		common.SuccessResp(c, hutils.H{
			"message": "Move operations completed immediately",
		})
	}
}

// FsCopy performs batch copy (individual item permission checks skipped for performance).
func FsCopy(ctx context.Context, c *app.RequestContext) {
	var req MoveCopyReq
	if err := c.BindAndValidate(&req); err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	if len(req.Names) == 0 {
		common.ErrorStrResp(c, "Empty file names", 400)
		return
	}
	user := ctx.Value(conf.UserKey).(*model.User)
	if !user.CanCopy() {
		common.ErrorResp(c, errs.PermissionDenied, 403)
		return
	}
	srcDir, err := user.JoinPath(req.SrcDir)
	if err != nil {
		common.ErrorResp(c, err, 403)
		return
	}
	srcMeta, err := op.GetNearestMeta(srcDir)
	if err != nil && !errors.Is(err, errs.MetaNotFound) {
		common.ErrorResp(c, err, 500, true)
		return
	}
	if !common.CanRead(user, srcMeta, srcDir) {
		common.ErrorResp(c, errs.PermissionDenied, 403)
		return
	}
	dstDir, err := user.JoinPath(req.DstDir)
	if err != nil {
		common.ErrorResp(c, err, 403)
		return
	}
	dstMeta, err := op.GetNearestMeta(dstDir)
	if err != nil && !errors.Is(err, errs.MetaNotFound) {
		common.ErrorResp(c, err, 500, true)
		return
	}
	if !common.CanWrite(user, dstMeta, dstDir) {
		common.ErrorResp(c, errs.PermissionDenied, 403)
		return
	}

	if !strings.HasSuffix(srcDir, "/") {
		srcDir += "/"
	}
	for i, name := range req.Names {
		if err := checkRelativePath(name); err != nil {
			common.ErrorResp(c, err, 403)
			return
		}
		// ensure req.Names is not a relative path
		srcPath := stdpath.Join(srcDir, name)
		if !strings.HasPrefix(srcPath+"/", srcDir) {
			req.Names[i] = ""
			continue
		}
		req.Names[i] = srcPath
		if !req.Overwrite {
			base := stdpath.Base(srcPath)
			if base == "." || base == "/" {
				common.ErrorStrResp(c, fmt.Sprintf("invalid file name [%s]", name), 400)
				return
			}
			if res, _ := fs.Get(ctx, stdpath.Join(dstDir, base), &fs.GetArgs{NoLog: true}); res != nil {
				if !req.SkipExisting && !req.Merge {
					common.ErrorStrResp(c, fmt.Sprintf("file [%s] exists", name), 403)
					return
				} else if !req.Merge || !res.IsDir() {
					req.Names[i] = ""
					continue
				}
			}
		}
	}

	// Create all tasks immediately without any synchronous validation
	// All validation will be done asynchronously in the background
	var addedTasks []task.TaskExtensionInfo
	for i, p := range req.Names {
		if p == "" {
			continue
		}
		var t task.TaskExtensionInfo
		if req.Merge {
			t, err = fs.Merge(ctx, p, dstDir, len(req.Names) > i+1)
		} else {
			t, err = fs.Copy(ctx, p, dstDir, len(req.Names) > i+1)
		}
		if t != nil {
			addedTasks = append(addedTasks, t)
		}
		if err != nil {
			common.ErrorResp(c, err, 500)
			return
		}
		if req.FollowSeed {
			seedTasks, followErr := followSeedTransfer(ctx, c, "copy", p, dstDir)
			if followErr != nil {
				common.ErrorResp(c, followErr, 500)
				return
			}
			addedTasks = append(addedTasks, seedTasks...)
		}
	}

	// Return immediately with task information
	if len(addedTasks) > 0 {
		common.SuccessResp(c, hutils.H{
			"message": fmt.Sprintf("Successfully created %d copy task(s)", len(addedTasks)),
			"tasks":   getTaskInfos(addedTasks),
		})
	} else {
		common.SuccessResp(c, hutils.H{
			"message": "Copy operations completed immediately",
		})
	}
}

type RenameReq struct {
	Path       string `json:"path"`
	Name       string `json:"name"`
	Overwrite  bool   `json:"overwrite"`
	FollowSeed bool   `json:"follow_seed"`
}

func FsRename(ctx context.Context, c *app.RequestContext) {
	var req RenameReq
	if err := c.BindAndValidate(&req); err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	user := ctx.Value(conf.UserKey).(*model.User)
	if !user.CanRename() {
		common.ErrorResp(c, errs.PermissionDenied, 403)
		return
	}
	reqPath, err := user.JoinPath(req.Path)
	if err == nil {
		err = checkRelativePath(req.Name)
	}
	if err != nil {
		common.ErrorResp(c, err, 403)
		return
	}
	parentPath := stdpath.Dir(reqPath)
	parentMeta, err := op.GetNearestMeta(parentPath)
	if err != nil && !errors.Is(err, errs.MetaNotFound) {
		common.ErrorResp(c, err, 500, true)
		return
	}
	if !common.CanWrite(user, parentMeta, parentPath) {
		common.ErrorResp(c, errs.PermissionDenied, 403)
		return
	}
	if !req.Overwrite {
		dstPath := stdpath.Join(stdpath.Dir(reqPath), req.Name)
		if dstPath != reqPath {
			if res, _ := fs.Get(ctx, dstPath, &fs.GetArgs{NoLog: true}); res != nil {
				common.ErrorStrResp(c, fmt.Sprintf("file [%s] exists", req.Name), 403)
				return
			}
		}
	}
	if err := fs.Rename(ctx, reqPath, req.Name); err != nil {
		common.ErrorResp(c, err, 500)
		return
	}
	if req.FollowSeed {
		if err := followSeedRename(ctx, c, reqPath, req.Name); err != nil {
			common.ErrorResp(c, err, 500)
			return
		}
	}
	common.SuccessResp(c)
}

func checkRelativePath(path string) error {
	if strings.ContainsAny(path, "/\\") || path == "" || path == "." || path == ".." {
		return errs.RelativePath
	}
	return nil
}

type RemoveReq struct {
	Dir        string   `json:"dir"`
	Names      []string `json:"names"`
	FollowSeed bool     `json:"follow_seed"`
}

// FsRemove performs batch remove (individual item permission checks skipped for performance).
func FsRemove(ctx context.Context, c *app.RequestContext) {
	var req RemoveReq
	if err := c.BindAndValidate(&req); err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	if len(req.Names) == 0 {
		common.ErrorStrResp(c, "Empty file names", 400)
		return
	}
	user := ctx.Value(conf.UserKey).(*model.User)
	if !user.CanRemove() {
		common.ErrorResp(c, errs.PermissionDenied, 403)
		return
	}
	reqPath, err := user.JoinPath(req.Dir)
	if err != nil {
		common.ErrorResp(c, err, 403)
		return
	}
	meta, err := op.GetNearestMeta(reqPath)
	if err != nil && !errors.Is(err, errs.MetaNotFound) {
		common.ErrorResp(c, err, 500, true)
		return
	}
	if !common.CanWrite(user, meta, reqPath) {
		common.ErrorResp(c, errs.PermissionDenied, 403)
		return
	}
	if !strings.HasSuffix(reqPath, "/") {
		reqPath += "/"
	}
	for i, name := range req.Names {
		if err := checkRelativePath(name); err != nil {
			common.ErrorResp(c, err, 403)
			return
		}
		fullPath := stdpath.Join(reqPath, name)
		if !strings.HasPrefix(fullPath+"/", reqPath) {
			req.Names[i] = ""
			continue
		}
		req.Names[i] = fullPath
	}
	for _, path := range req.Names {
		if path == "" {
			continue
		}
		source, _ := fs.Get(ctx, path, &fs.GetArgs{NoLog: true})
		err := fs.Remove(ctx, path)
		if err != nil {
			common.ErrorResp(c, err, 500)
			return
		}
		if req.FollowSeed && source != nil && !source.IsDir() {
			if err = followSeedRemove(ctx, c, path); err != nil {
				common.ErrorResp(c, err, 500)
				return
			}
		}
	}
	//fs.ClearCache(req.Dir)
	common.SuccessResp(c)
}

func seedSidecarPaths(filePath string) []string {
	return []string{filePath + ".oss", filePath + ".torrent", filePath + ".cas", filePath + ".cas.torrent"}
}

func followSeedTransfer(ctx context.Context, c *app.RequestContext, operation, srcPath, dstDir string) ([]task.TaskExtensionInfo, error) {
	source, err := fs.Get(ctx, srcPath, &fs.GetArgs{NoLog: true})
	if err != nil || source == nil || source.IsDir() {
		return nil, nil
	}
	var tasks []task.TaskExtensionInfo
	for _, sidecarPath := range seedSidecarPaths(srcPath) {
		obj, err := fs.Get(ctx, sidecarPath, &fs.GetArgs{NoLog: true})
		if err != nil || obj == nil || obj.IsDir() {
			continue
		}
		var current task.TaskExtensionInfo
		switch operation {
		case "copy":
			current, err = fs.Copy(ctx, sidecarPath, dstDir, true)
		case "move":
			current, err = fs.Move(ctx, sidecarPath, dstDir, true)
		default:
			return nil, fmt.Errorf("unsupported seed sidecar operation %q", operation)
		}
		if err != nil {
			return tasks, fmt.Errorf("%s seed sidecar %s: %w", operation, sidecarPath, err)
		}
		if current != nil {
			tasks = append(tasks, current)
		}
	}
	return tasks, nil
}

func followSeedRename(ctx context.Context, c *app.RequestContext, srcPath, newName string) error {
	source, err := fs.Get(ctx, srcPath, &fs.GetArgs{NoLog: true})
	if err != nil || source == nil || source.IsDir() {
		return nil
	}
	for _, sidecarPath := range seedSidecarPaths(srcPath) {
		obj, err := fs.Get(ctx, sidecarPath, &fs.GetArgs{NoLog: true})
		if err != nil || obj == nil || obj.IsDir() {
			continue
		}
		suffix := strings.TrimPrefix(sidecarPath, srcPath)
		if err = fs.Rename(ctx, sidecarPath, newName+suffix, true); err != nil {
			return fmt.Errorf("rename seed sidecar %s: %w", sidecarPath, err)
		}
	}
	return nil
}

func followSeedRemove(ctx context.Context, c *app.RequestContext, srcPath string) error {
	for _, sidecarPath := range seedSidecarPaths(srcPath) {
		obj, err := fs.Get(ctx, sidecarPath, &fs.GetArgs{NoLog: true})
		if err != nil || obj == nil || obj.IsDir() {
			continue
		}
		if err = fs.Remove(ctx, sidecarPath); err != nil {
			return fmt.Errorf("remove seed sidecar %s: %w", sidecarPath, err)
		}
	}
	return nil
}

type RemoveEmptyDirectoryReq struct {
	SrcDir string `json:"src_dir"`
}

// FsRemoveEmptyDirectory recursively removes empty directories (individual item permission checks skipped for performance).
func FsRemoveEmptyDirectory(ctx context.Context, c *app.RequestContext) {
	var req RemoveEmptyDirectoryReq
	if err := c.BindAndValidate(&req); err != nil {
		common.ErrorResp(c, err, 400)
		return
	}

	user := ctx.Value(conf.UserKey).(*model.User)
	if !user.CanRemove() {
		common.ErrorResp(c, errs.PermissionDenied, 403)
		return
	}
	srcDir, err := user.JoinPath(req.SrcDir)
	if err != nil {
		common.ErrorResp(c, err, 403)
		return
	}

	meta, err := op.GetNearestMeta(srcDir)
	if err != nil && !errors.Is(err, errs.MetaNotFound) {
		common.ErrorResp(c, err, 500, true)
		return
	}
	if !common.CanWrite(user, meta, srcDir) {
		common.ErrorResp(c, errs.PermissionDenied, 403)
		return
	}
	ctx = common.ContentWithValues(ctx, conf.MetaKey, meta)

	rootFiles, err := fs.List(ctx, srcDir, &fs.ListArgs{})
	if err != nil {
		common.ErrorResp(c, err, 500)
		return
	}

	// record the file path
	filePathMap := make(map[model.Obj]string)
	// record the parent file
	fileParentMap := make(map[model.Obj]model.Obj)
	// removing files
	removingFiles := generic.NewQueue[model.Obj]()
	// removed files
	removedFiles := make(map[string]bool)
	for _, file := range rootFiles {
		if !file.IsDir() {
			continue
		}
		removingFiles.Push(file)
		filePathMap[file] = srcDir
	}

	for !removingFiles.IsEmpty() {

		removingFile := removingFiles.Pop()
		removingFilePath := fmt.Sprintf("%s/%s", filePathMap[removingFile], removingFile.GetName())

		if removedFiles[removingFilePath] {
			continue
		}

		subFiles, err := fs.List(ctx, removingFilePath, &fs.ListArgs{Refresh: true})
		if err != nil {
			common.ErrorResp(c, err, 500)
			return
		}

		if len(subFiles) == 0 {
			// remove empty directory
			err = fs.Remove(ctx, removingFilePath)
			removedFiles[removingFilePath] = true
			if err != nil {
				common.ErrorResp(c, err, 500)
				return
			}
			// recheck parent folder
			parentFile, exist := fileParentMap[removingFile]
			if exist {
				removingFiles.Push(parentFile)
			}

		} else {
			// recursive remove
			for _, subFile := range subFiles {
				if !subFile.IsDir() {
					continue
				}
				removingFiles.Push(subFile)
				filePathMap[subFile] = removingFilePath
				fileParentMap[subFile] = removingFile
			}
		}

	}

	common.SuccessResp(c)
}

// Link return real link, just for proxy program, it may contain cookie, so just allowed for admin
func Link(ctx context.Context, c *app.RequestContext) {
	var req MkdirOrLinkReq
	if err := c.BindAndValidate(&req); err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	//user := ctx.Value(conf.UserKey).(*model.User)
	//rawPath := stdpath.Join(user.BasePath, req.Path)
	// why need not join base_path? because it's always the full path
	rawPath := req.Path
	storage, err := fs.GetStorage(rawPath, &fs.GetStoragesArgs{})
	if err != nil {
		common.ErrorResp(c, err, 500)
		return
	}
	if storage.Config().NoLinkURL {
		common.SuccessResp(c, model.Link{
			URL: fmt.Sprintf("%s/p%s?d&sign=%s",
				common.GetApiUrl(ctx),
				utils.EncodePath(rawPath, true),
				sign.Sign(rawPath)),
		})
		return
	}
	link, _, err := fs.Link(ctx, rawPath, model.LinkArgs{IP: c.ClientIP(), Header: common.CompatHeader(c), Redirect: true})
	if err != nil {
		common.ErrorResp(c, err, 500)
		return
	}
	defer link.Close()
	common.SuccessResp(c, link)
}
