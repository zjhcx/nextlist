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

	downloadStatsTimerActive atomic.Bool
	downloadStatsFlushMu     sync.Mutex
	downloadStatsFlushTimer  *time.Timer
	downloadStatsTimerMu     sync.Mutex

	persistedStatsDB        atomic.Pointer[gorm.DB]
	persistedStatsLoaded    atomic.Bool
	persistedDownloadCount  atomic.Int64
	persistedDownloadBytes  atomic.Int64
	persistedUpdatedAtUnixN atomic.Int64
)

func resetDownloadStatsCache() {
	persistedStatsLoaded.Store(false)
	persistedStatsDB.Store(nil)
	persistedDownloadCount.Store(0)
	persistedDownloadBytes.Store(0)
	persistedUpdatedAtUnixN.Store(0)
}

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
	if downloadStatsTimerActive.Load() {
		return
	}
	downloadStatsTimerMu.Lock()
	if downloadStatsFlushTimer != nil {
		downloadStatsTimerMu.Unlock()
		return
	}
	downloadStatsTimerActive.Store(true)
	downloadStatsFlushTimer = time.AfterFunc(5*time.Second, func() {
		downloadStatsTimerMu.Lock()
		downloadStatsFlushTimer = nil
		downloadStatsTimerActive.Store(false)
		downloadStatsTimerMu.Unlock()
		if err := FlushDownloadStats(); err != nil {
			log.Warnf("failed to flush download stats: %+v", err)
		}
	})
	downloadStatsTimerMu.Unlock()
}

// FlushDownloadStats atomically persists any pending in-memory download deltas.
func FlushDownloadStats() error {
	curDB := db
	if curDB == nil {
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
	err := curDB.Transaction(func(tx *gorm.DB) error {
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
	if persistedStatsLoaded.Load() && persistedStatsDB.Load() == curDB {
		persistedDownloadCount.Add(deltaCount)
		persistedDownloadBytes.Add(deltaBytes)
		persistedUpdatedAtUnixN.Store(now.UnixNano())
	}
	return nil
}

// GetDownloadStats flushes pending deltas (best-effort) and returns the cumulative stats.
func GetDownloadStats() (*model.DownloadStats, error) {
	curDB := db
	if curDB == nil {
		return &model.DownloadStats{
			ID:            downloadStatsRowID,
			DownloadCount: pendingDownloadCount.Load(),
			DownloadBytes: pendingDownloadBytes.Load(),
		}, nil
	}
	if pendingDownloadCount.Load() != 0 || pendingDownloadBytes.Load() != 0 {
		if err := FlushDownloadStats(); err != nil {
			log.Warnf("failed to flush download stats before read: %+v", err)
		}
	}
	if persistedStatsLoaded.Load() && persistedStatsDB.Load() == curDB {
		var updatedAt time.Time
		if ts := persistedUpdatedAtUnixN.Load(); ts > 0 {
			updatedAt = time.Unix(0, ts)
		}
		return &model.DownloadStats{
			ID:            downloadStatsRowID,
			DownloadCount: persistedDownloadCount.Load() + pendingDownloadCount.Load(),
			DownloadBytes: persistedDownloadBytes.Load() + pendingDownloadBytes.Load(),
			UpdatedAt:     updatedAt,
		}, nil
	}

	downloadStatsFlushMu.Lock()
	defer downloadStatsFlushMu.Unlock()

	var stats model.DownloadStats
	err := curDB.First(&stats, downloadStatsRowID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		persistedDownloadCount.Store(0)
		persistedDownloadBytes.Store(0)
		persistedUpdatedAtUnixN.Store(0)
		persistedStatsDB.Store(curDB)
		persistedStatsLoaded.Store(true)
		return &model.DownloadStats{
			ID:            downloadStatsRowID,
			DownloadCount: pendingDownloadCount.Load(),
			DownloadBytes: pendingDownloadBytes.Load(),
		}, nil
	}
	if err != nil {
		return nil, err
	}
	persistedDownloadCount.Store(stats.DownloadCount)
	persistedDownloadBytes.Store(stats.DownloadBytes)
	if !stats.UpdatedAt.IsZero() {
		persistedUpdatedAtUnixN.Store(stats.UpdatedAt.UnixNano())
	} else {
		persistedUpdatedAtUnixN.Store(0)
	}
	persistedStatsDB.Store(curDB)
	persistedStatsLoaded.Store(true)

	stats.DownloadCount += pendingDownloadCount.Load()
	stats.DownloadBytes += pendingDownloadBytes.Load()
	return &stats, nil
}
