package db

import (
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

func GetMetaByPath(path string) (*model.Meta, error) {
	meta := model.Meta{Path: path}
	if err := db.Where(meta).First(&meta).Error; err != nil {
		return nil, errs.Wrapf(err, "failed select meta")
	}
	return &meta, nil
}

// GetMetasByPaths returns exact matches keyed by the requested spelling. Keep
// path on the left of the comparison so its database collation applies, just
// as it does for GetMetaByPath. SQLite and PostgreSQL both name the first
// column of a VALUES table column1.
func GetMetasByPaths(paths []string) (map[string]*model.Meta, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	var rows []struct {
		model.Meta
		Requested string
	}
	args := make([]any, len(paths))
	for i, path := range paths {
		args[i] = path
	}
	values := strings.Repeat("(?),", len(paths)-1) + "(?)"
	err := db.Model(&model.Meta{}).Select("*, wanted.column1 AS requested").
		Joins("JOIN (VALUES "+values+") AS wanted ON path = wanted.column1", args...).Find(&rows).Error
	if err != nil {
		return nil, errs.Wrapf(err, "failed select metas")
	}
	matches := make(map[string]*model.Meta, len(rows))
	for i := range rows {
		matches[rows[i].Requested] = &rows[i].Meta
	}
	return matches, nil
}

func GetAllMetas() ([]model.Meta, error) {
	var metas []model.Meta
	if err := db.Model(&model.Meta{}).Find(&metas).Error; err != nil {
		return nil, errs.Wrapf(err, "failed get all metas")
	}
	return metas, nil
}

func GetMetaById(id uint) (*model.Meta, error) {
	var u model.Meta
	if err := db.First(&u, id).Error; err != nil {
		return nil, errs.Wrapf(err, "failed get old meta")
	}
	return &u, nil
}

func CreateMeta(u *model.Meta) error {
	return db.Create(u).Error
}

func UpdateMeta(u *model.Meta) error {
	return db.Save(u).Error
}

func GetMetas(pageIndex, pageSize int) (metas []model.Meta, count int64, err error) {
	metaDB := db.Model(&model.Meta{})
	if err = metaDB.Count(&count).Error; err != nil {
		return nil, 0, errs.Wrapf(err, "failed get metas count")
	}
	if err = metaDB.Order(columnName("id")).Offset((pageIndex - 1) * pageSize).Limit(pageSize).Find(&metas).Error; err != nil {
		return nil, 0, errs.Wrapf(err, "failed get find metas")
	}
	return metas, count, nil
}

func DeleteMetaById(id uint) error {
	return db.Delete(&model.Meta{}, id).Error
}
