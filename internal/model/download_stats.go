package model

import "time"

// DownloadStats stores cumulative download statistics in a single row (ID = 1).
type DownloadStats struct {
	ID            uint      `json:"id" gorm:"primaryKey"`
	DownloadCount int64     `json:"download_count"`
	DownloadBytes int64     `json:"download_bytes"`
	UpdatedAt     time.Time `json:"updated_at"`
}
