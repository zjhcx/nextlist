package db

import (
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestDownloadStatsRecordAndFlush(t *testing.T) {
	oldDB := db
	t.Cleanup(func() {
		db = oldDB
		pendingDownloadCount.Store(0)
		pendingDownloadBytes.Store(0)
	})

	d, err := gorm.Open(sqlite.Open("file::memory:?cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := d.AutoMigrate(&model.DownloadStats{}); err != nil {
		t.Fatalf("auto migrate: %v", err)
	}
	db = d
	pendingDownloadCount.Store(0)
	pendingDownloadBytes.Store(0)

	// Initial stats should be zero even before the row exists.
	stats, err := GetDownloadStats()
	if err != nil {
		t.Fatalf("initial GetDownloadStats: %v", err)
	}
	if stats.DownloadCount != 0 || stats.DownloadBytes != 0 {
		t.Fatalf("expected zero stats, got count=%d bytes=%d", stats.DownloadCount, stats.DownloadBytes)
	}

	// Accumulate multiple downloads and flush.
	RecordDownload(1, 1024)
	RecordDownload(2, 2048)
	RecordDownload(0, 512)
	RecordDownload(-1, -100) // ignored

	stats, err = GetDownloadStats()
	if err != nil {
		t.Fatalf("GetDownloadStats after record: %v", err)
	}
	if stats.DownloadCount != 3 || stats.DownloadBytes != 3584 {
		t.Fatalf("expected count=3 bytes=3584, got count=%d bytes=%d", stats.DownloadCount, stats.DownloadBytes)
	}

	// Ensure subsequent records add on top of the persisted row.
	RecordDownload(1, 416)
	if err := FlushDownloadStats(); err != nil {
		t.Fatalf("FlushDownloadStats: %v", err)
	}
	stats, err = GetDownloadStats()
	if err != nil {
		t.Fatalf("GetDownloadStats after second flush: %v", err)
	}
	if stats.DownloadCount != 4 || stats.DownloadBytes != 4000 {
		t.Fatalf("expected count=4 bytes=4000, got count=%d bytes=%d", stats.DownloadCount, stats.DownloadBytes)
	}
}
