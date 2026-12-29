package db

import (
	"errors"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// GetFileInfoByPath returns cached FileInfo for the given virtual path.
// Returns (nil, nil) if no record exists.
func GetFileInfoByPath(path string) (*model.FileInfo, error) {
	if db == nil {
		return nil, nil
	}
	pathHash := model.ComputeFileInfoPathHash(path)
	var info model.FileInfo
	err := db.Where("path_hash = ?", pathHash).First(&info).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &info, nil
}

// UpsertFileInfo inserts or updates a FileInfo record keyed by PathHash.
func UpsertFileInfo(info *model.FileInfo) error {
	if db == nil || info == nil {
		return nil
	}
	if info.PathHash == "" {
		info.PathHash = model.ComputeFileInfoPathHash(info.Path)
	}
	now := time.Now()
	if info.ExtractedAt.IsZero() {
		info.ExtractedAt = now
	}
	info.UpdatedAt = now
	return db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "path_hash"}},
		UpdateAll: true,
	}).Create(info).Error
}

// DeleteFileInfoByPath removes cached metadata for a virtual path.
func DeleteFileInfoByPath(path string) error {
	if db == nil {
		return nil
	}
	pathHash := model.ComputeFileInfoPathHash(path)
	return db.Where("path_hash = ?", pathHash).Delete(&model.FileInfo{}).Error
}

// DeleteFileInfoByStorageID removes all cached metadata belonging to a storage mount.
func DeleteFileInfoByStorageID(storageID uint) error {
	if db == nil {
		return nil
	}
	return db.Where("storage_id = ?", storageID).Delete(&model.FileInfo{}).Error
}
