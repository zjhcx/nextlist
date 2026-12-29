package db

import (
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestFileInfoUpsertGetDelete(t *testing.T) {
	oldDB := db
	t.Cleanup(func() {
		db = oldDB
	})

	d, err := gorm.Open(sqlite.Open("file::memory:?cache=shared"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, d.AutoMigrate(&model.FileInfo{}))
	db = d

	// Missing record returns (nil, nil).
	got, err := GetFileInfoByPath("/videos/demo.mp4")
	require.NoError(t, err)
	assert.Nil(t, got)

	info := &model.FileInfo{
		Path:          "/videos/demo.mp4",
		StorageID:     1,
		Provider:      "Local",
		Name:          "demo.mp4",
		Extension:     ".mp4",
		Category:      model.FileInfoCategoryVideo,
		MimeType:      "video/mp4",
		FileSize:      1024,
		SourceModTime: 1000,
		Title:         "Demo",
		Author:        "Alice",
		Width:         1920,
		Height:        1080,
		DurationMs:    5000,
		ParserVersion: model.FileInfoParserVersion,
		Status:        model.FileInfoStatusOK,
	}
	require.NoError(t, UpsertFileInfo(info))

	got, err = GetFileInfoByPath("/videos/demo.mp4")
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "Demo", got.Title)
	assert.Equal(t, "Alice", got.Author)
	assert.Equal(t, 1920, got.Width)
	assert.Equal(t, 1080, got.Height)
	assert.Equal(t, int64(5000), got.DurationMs)
	assert.True(t, got.MatchesSource(1024, 1000))
	assert.False(t, got.MatchesSource(2048, 1000))
	assert.False(t, got.MatchesSource(1024, 2000))

	// Upsert updates existing row keyed by PathHash without duplicating.
	info.Title = "Demo v2"
	info.FileSize = 2048
	require.NoError(t, UpsertFileInfo(info))

	got, err = GetFileInfoByPath("/videos/demo.mp4")
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "Demo v2", got.Title)
	assert.Equal(t, int64(2048), got.FileSize)

	var count int64
	require.NoError(t, d.Model(&model.FileInfo{}).Count(&count).Error)
	assert.Equal(t, int64(1), count)

	// Delete removes the record.
	require.NoError(t, DeleteFileInfoByPath("/videos/demo.mp4"))
	got, err = GetFileInfoByPath("/videos/demo.mp4")
	require.NoError(t, err)
	assert.Nil(t, got)
}
