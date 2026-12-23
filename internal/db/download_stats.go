package db

import (
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
	log "github.com/sirupsen/logrus"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const downloadStatsRowID uint = 1

var (
	pendingDownloadCount atomic.Int64
	pendingDownloadBytes atomic.Int64

	downloadStatsFlushMu    sync.Mutex
	downloadStatsFlushTimer *time.Timer
	downloadStatsTimerMu    sync.Mutex
)

// RecordDownload accumulates download count and byte volume in memory and
// schedules an asynchronous flush to the database.
func RecordDownload(count, bytes int64) {
	if count <= 0 && bytes <= 0 {
		return
	}
	if count > 0 {
		pendingDownloadCount.Add(count)
	}
	if bytes > 0 {
		pendingDownloadBytes.Add(bytes)
	}
	scheduleDownloadStatsFlush()
}

func scheduleDownloadStatsFlush() {
	downloadStatsTimerMu.Lock()
	defer downloadStatsTimerMu.Unlock()
	if downloadStatsFlushTimer != nil {
		return
	}
	downloadStatsFlushTimer = time.AfterFunc(5*time.Second, func() {
		downloadStatsTimerMu.Lock()
		downloadStatsFlushTimer = nil
		downloadStatsTimerMu.Unlock()
		if err := FlushDownloadStats(); err != nil {
			log.Warnf("failed to flush download stats: %+v", err)
		}
	})
}

// FlushDownloadStats atomically persists any pending in-memory download deltas.
func FlushDownloadStats() error {
	if db == nil {
		return nil
	}
	downloadStatsFlushMu.Lock()
	defer downloadStatsFlushMu.Unlock()

	deltaCount := pendingDownloadCount.Swap(0)
	deltaBytes := pendingDownloadBytes.Swap(0)
	if deltaCount == 0 && deltaBytes == 0 {
		return nil
	}

	now := time.Now()
	err := db.Transaction(func(tx *gorm.DB) error {
		// Ensure the single statistics row exists without failing on concurrent inserts.
		row := model.DownloadStats{
			ID:        downloadStatsRowID,
			UpdatedAt: now,
		}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; err != nil {
			return err
		}
		return tx.Model(&model.DownloadStats{}).
			Where("id = ?", downloadStatsRowID).
			Updates(map[string]any{
				"download_count": gorm.Expr("download_count + ?", deltaCount),
				"download_bytes": gorm.Expr("download_bytes + ?", deltaBytes),
				"updated_at":     now,
			}).Error
	})
	if err != nil {
		// Restore pending deltas so they can be retried on the next flush.
		pendingDownloadCount.Add(deltaCount)
		pendingDownloadBytes.Add(deltaBytes)
		return err
	}
	return nil
}

// GetDownloadStats flushes pending deltas (best-effort) and returns the cumulative stats.
func GetDownloadStats() (*model.DownloadStats, error) {
	if db == nil {
		return &model.DownloadStats{
			ID:            downloadStatsRowID,
			DownloadCount: pendingDownloadCount.Load(),
			DownloadBytes: pendingDownloadBytes.Load(),
		}, nil
	}
	if err := FlushDownloadStats(); err != nil {
		log.Warnf("failed to flush download stats before read: %+v", err)
	}
	var stats model.DownloadStats
	err := db.First(&stats, downloadStatsRowID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return &model.DownloadStats{
			ID:            downloadStatsRowID,
			DownloadCount: pendingDownloadCount.Load(),
			DownloadBytes: pendingDownloadBytes.Load(),
		}, nil
	}
	if err != nil {
		return nil, err
	}
	stats.DownloadCount += pendingDownloadCount.Load()
	stats.DownloadBytes += pendingDownloadBytes.Load()
	return &stats, nil
}
