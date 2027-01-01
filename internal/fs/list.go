package fs

import (
	"context"
	"errors"
	"path"
	"slices"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	log "github.com/sirupsen/logrus"
)

// List files
func list(ctx context.Context, path string, args *ListArgs) ([]model.Obj, error) {
	meta, _ := ctx.Value(conf.MetaKey).(*model.Meta)
	user, _ := ctx.Value(conf.UserKey).(*model.User)
	virtualFiles := op.GetStorageVirtualFilesWithDetailsByPath(ctx, path, !args.WithStorageDetails, args.Refresh, "")
	storage, actualPath, err := op.GetStorageAndActualPath(path)
	if err != nil && len(virtualFiles) == 0 {
		return nil, errs.Wrap(err, "failed get storage")
	}

	hide := whetherHide(user, meta, path)
	if storage != nil && len(virtualFiles) == 0 && !hide {
		deduped, hasDirs, err := op.ListDeduplicated(ctx, storage, actualPath, model.ListArgs{
			ReqPath:            path,
			Refresh:            args.Refresh,
			WithStorageDetails: args.WithStorageDetails,
		})
		if err != nil {
			if !args.NoLog {
				log.Errorf("fs/list: %+v", err)
			}
			return nil, errs.Wrap(err, "failed get objs")
		}
		if len(deduped) == 0 {
			return nil, nil
		}
		if user == nil || (!common.ReadRestricted(user, meta) && (!hasDirs || !op.HasReadRestrictedMetas())) {
			if args.ReadOnly {
				return deduped, nil
			}
			return slices.Clone(deduped), nil
		}
		return filterReadableObjs(slices.Clone(deduped), user, path, meta)
	}

	var _objs []model.Obj
	if storage != nil {
		_objs, err = op.List(ctx, storage, actualPath, model.ListArgs{
			ReqPath:            path,
			Refresh:            args.Refresh,
			WithStorageDetails: args.WithStorageDetails,
		})
		if err != nil {
			if !args.NoLog {
				log.Errorf("fs/list: %+v", err)
			}
			if len(virtualFiles) == 0 {
				return nil, errs.Wrap(err, "failed get objs")
			}
		}
	}

	om := model.NewObjMerge()
	if hide {
		om.InitHideReg(meta.Hide)
	}
	objs := om.Merge(_objs, virtualFiles...)
	objs, err = filterReadableObjs(objs, user, path, meta)
	return objs, err
}

func filterReadableObjs(objs []model.Obj, user *model.User, reqPath string, parentMeta *model.Meta) ([]model.Obj, error) {
	// Merge created a private slice. Compact it without touching op.List's
	// shared directory snapshot or retaining discarded objects in the tail.
	if len(objs) == 0 {
		return nil, nil
	}
	if user == nil {
		return objs, nil
	}
	result := objs[:0]
	// Files share their parent's read list. Directories may override it.
	restrictedFiles := common.ReadRestricted(user, parentMeta)
	cleanReqPath := utils.FixAndCleanPath(reqPath)
	allFilesRestricted := false
	singleRestrictedFile := ""
	if restrictedFiles {
		cleanMetaPath := utils.FixAndCleanPath(parentMeta.Path)
		if parentMeta.ReadUsersSub && common.MetaCoversPath(cleanMetaPath, cleanReqPath, true) {
			allFilesRestricted = true
		} else if cleanMetaPath != "/" && strings.EqualFold(path.Dir(cleanMetaPath), cleanReqPath) {
			singleRestrictedFile = path.Base(cleanMetaPath)
		}
	}
	var paths [256]string
	var isDir [len(paths)]bool
	for chunk := range slices.Chunk(objs, len(paths)) {
		dirs := paths[:0]
		for i, obj := range chunk {
			isDir[i] = obj.IsDir()
			if isDir[i] {
				dirs = append(dirs, path.Join(cleanReqPath, obj.GetName()))
			}
		}
		if len(dirs) == 0 && !restrictedFiles {
			result = append(result, chunk...)
			continue
		}
		op.PrefetchMetas(dirs)
		for i, obj := range chunk {
			if isDir[i] {
				objPath := dirs[0]
				dirs = dirs[1:]
				meta, err := op.GetNearestMeta(objPath)
				if err != nil && !errors.Is(err, errs.MetaNotFound) {
					return result, err
				}
				if !common.CanRead(user, meta, objPath) {
					continue
				}
			} else if restrictedFiles {
				name := obj.GetName()
				if name == "" || name == "." || name == ".." || strings.IndexByte(name, '/') >= 0 || strings.IndexByte(name, '\\') >= 0 {
					if common.MetaCoversPath(parentMeta.Path, path.Join(cleanReqPath, name), parentMeta.ReadUsersSub) {
						continue
					}
				} else if allFilesRestricted || (singleRestrictedFile != "" && strings.EqualFold(singleRestrictedFile, name)) {
					continue
				}
			}
			result = append(result, obj)
		}
	}
	clear(objs[len(result):])
	if len(result) == 0 {
		return nil, nil
	}
	return result, nil
}

func whetherHide(user *model.User, meta *model.Meta, path string) bool {
	// if is admin, don't hide
	if user == nil || user.CanSeeHides() {
		return false
	}
	// if meta is nil, don't hide
	if meta == nil {
		return false
	}
	// if meta.Hide is empty, don't hide
	if meta.Hide == "" {
		return false
	}
	// if meta doesn't apply to sub_folder, don't hide
	if !common.MetaCoversPath(meta.Path, path, meta.HSub) {
		return false
	}
	// if is guest, hide
	return true
}
