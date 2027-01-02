package model

import (
	"crypto/sha256"
	"encoding/hex"
	"time"
)

const (
	FileInfoCategoryVideo    = "video"
	FileInfoCategoryImage    = "image"
	FileInfoCategoryAudio    = "audio"
	FileInfoCategoryDocument = "document"
	FileInfoCategoryBinary   = "binary"

	FileInfoStatusOK      = "ok"
	FileInfoStatusPartial = "partial"

	// FileInfoParserVersion is incremented whenever metadata extraction changes
	// materially so stale persisted rows are automatically re-parsed.
	FileInfoParserVersion = 2
)

// FileInfo stores extracted file metadata with indexed columns for fast querying.
type FileInfo struct {
	ID uint `json:"id" gorm:"primaryKey"`

	// PathHash is a SHA-256 hex digest of Path used as a safe unique index across
	// SQLite, MySQL (utf8mb4 key length limit), and PostgreSQL.
	PathHash  string `json:"path_hash" gorm:"size:64;uniqueIndex;not null"`
	Path      string `json:"path" gorm:"type:text;not null"`
	StorageID uint   `json:"storage_id" gorm:"index"`
	Provider  string `json:"provider" gorm:"size:64;index"`

	Name      string `json:"name" gorm:"size:255;index"`
	Extension string `json:"extension" gorm:"size:32;index"`
	Category  string `json:"category" gorm:"size:32;index"`
	MimeType  string `json:"mime_type" gorm:"size:128;index"`
	FileSize  int64  `json:"file_size" gorm:"index"`

	// Source timestamps reported by the underlying storage driver (UnixNano).
	SourceModTime    int64 `json:"source_mod_time" gorm:"index"`
	SourceCreateTime int64 `json:"source_create_time" gorm:"index"`

	// Common embedded metadata.
	Title         string `json:"title" gorm:"size:255;index"`
	Author        string `json:"author" gorm:"size:255;index"`
	Description   string `json:"description" gorm:"type:text"`
	DocCreatedAt  int64  `json:"doc_created_at" gorm:"index"`
	DocModifiedAt int64  `json:"doc_modified_at" gorm:"index"`

	// Image & video dimensions.
	Width  int `json:"width" gorm:"index"`
	Height int `json:"height" gorm:"index"`

	// Audio & video technical metadata.
	DurationMs int64   `json:"duration_ms" gorm:"index"`
	Bitrate    int     `json:"bitrate" gorm:"index"`
	SampleRate int     `json:"sample_rate" gorm:"index"`
	Channels   int     `json:"channels"`
	FrameRate  float64 `json:"frame_rate"`
	Codec      string  `json:"codec" gorm:"size:64;index"`
	Container  string  `json:"container" gorm:"size:64;index"`

	// Audio tags.
	Album string `json:"album" gorm:"size:255;index"`
	Genre string `json:"genre" gorm:"size:128;index"`
	Year  int    `json:"year" gorm:"index"`
	Track int    `json:"track"`

	// Document statistics.
	PageCount int `json:"page_count" gorm:"index"`
	WordCount int `json:"word_count" gorm:"index"`

	// Binary limited-data inspection metadata.
	SampleSize int64   `json:"sample_size"`
	Entropy    float64 `json:"entropy"`
	HeaderHex  string  `json:"header_hex" gorm:"size:128"`

	// ExtraJSON holds supplementary structured details (EXIF, camera, streams,
	// document properties, binary magic/ASCII preview, etc.).
	ExtraJSON string `json:"extra_json" gorm:"type:text"`

	ParserVersion int       `json:"parser_version" gorm:"index"`
	ReadBytes     int64     `json:"read_bytes"`
	Status        string    `json:"status" gorm:"size:32;index"`
	ErrorMsg      string    `json:"error_msg" gorm:"type:text"`
	ExtractedAt   time.Time `json:"extracted_at" gorm:"index"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// ComputeFileInfoPathHash returns the SHA-256 hex digest of a normalized virtual path.
func ComputeFileInfoPathHash(path string) string {
	sum := sha256.Sum256([]byte(path))
	return hex.EncodeToString(sum[:])
}

// MatchesSource returns true when the cached metadata still matches the file's
// size, modification timestamp, and current parser version.
func (f *FileInfo) MatchesSource(size int64, modTimeUnixNano int64) bool {
	if f == nil {
		return false
	}
	return f.ParserVersion == FileInfoParserVersion &&
		f.FileSize == size &&
		f.SourceModTime == modTimeUnixNano
}
