package fileinfo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	stdpath "path"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/db"
	"github.com/OpenListTeam/OpenList/v4/internal/fs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/internal/stream"
	"github.com/OpenListTeam/OpenList/v4/pkg/singleflight"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
)

const (
	extractTimeout     = 30 * time.Second
	maxConcurrentInfos = 16
)

var extractSem = make(chan struct{}, maxConcurrentInfos)

// Result wraps the extracted or cached FileInfo with request observability flags.
type Result struct {
	Info   *model.FileInfo `json:"info"`
	Cached bool            `json:"cached"`
	Shared bool            `json:"shared"`
}

// Request describes a metadata extraction request for a virtual path.
type Request struct {
	Path     string
	Refresh  bool
	LinkArgs model.LinkArgs
}

var infoGroup singleflight.Group[*Result]

// Get returns file metadata using DB caching + singleflight coalescing + driver Range reads.
func Get(ctx context.Context, req Request) (*Result, error) {
	if req.Path == "" {
		return nil, errors.New("file path is required")
	}

	obj, err := fs.Get(ctx, req.Path, &fs.GetArgs{})
	if err != nil {
		return nil, err
	}
	if obj.IsDir() {
		return nil, errors.New("file info is only supported for files, not directories")
	}

	size := obj.GetSize()
	modNano := obj.ModTime().UnixNano()
	createNano := obj.CreateTime().UnixNano()
	name := obj.GetName()
	ext := strings.ToLower(stdpath.Ext(name))

	// Fast path: return persisted metadata when it matches source size/modTime/version.
	if !req.Refresh {
		if cached, err := db.GetFileInfoByPath(req.Path); err == nil && cached != nil && cached.MatchesSource(size, modNano) {
			return &Result{
				Info:   cached,
				Cached: true,
				Shared: false,
			}, nil
		}
	}

	var storageID uint
	var provider string
	if st, _, err := op.GetStorageAndActualPath(req.Path); err == nil && st != nil {
		if st.GetStorage() != nil {
			storageID = st.GetStorage().ID
		}
		provider = st.Config().Name
	}

	pathHash := model.ComputeFileInfoPathHash(req.Path)
	sfKey := fmt.Sprintf("%s:%d:%d:%t", pathHash, size, modNano, req.Refresh)

	res, err, shared := infoGroup.Do(sfKey, func() (*Result, error) {
		// Double-check DB inside singleflight in case a previous flight just finished.
		if !req.Refresh {
			if cached, err := db.GetFileInfoByPath(req.Path); err == nil && cached != nil && cached.MatchesSource(size, modNano) {
				return &Result{
					Info:   cached,
					Cached: true,
				}, nil
			}
		}

		// Bound concurrent detached extractions to avoid saturating storage bandwidth.
		select {
		case extractSem <- struct{}{}:
			defer func() { <-extractSem }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}

		// Detach from the initiating client's cancellation so coalesced waiters succeed.
		workCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), extractTimeout)
		defer cancel()

		info := &model.FileInfo{
			PathHash:         pathHash,
			Path:             req.Path,
			StorageID:        storageID,
			Provider:         provider,
			Name:             name,
			Extension:        ext,
			Category:         classifyCategory(name, ext),
			MimeType:         guessMimeType(ext),
			FileSize:         size,
			SourceModTime:    modNano,
			SourceCreateTime: createNano,
			ParserVersion:    model.FileInfoParserVersion,
			Status:           model.FileInfoStatusOK,
			ExtractedAt:      time.Now(),
		}

		link, _, err := fs.Link(workCtx, req.Path, req.LinkArgs)
		if err != nil {
			info.Status = model.FileInfoStatusPartial
			info.ErrorMsg = "failed to resolve storage link"
			_ = db.UpsertFileInfo(info)
			return &Result{Info: info, Cached: false}, nil
		}
		defer link.Close()

		effectiveSize := size
		if link.ContentLength > 0 {
			effectiveSize = link.ContentLength
		}

		rr, err := stream.GetRangeReaderFromLink(effectiveSize, link)
		if err != nil {
			info.Status = model.FileInfoStatusPartial
			info.ErrorMsg = "range reader unavailable"
			_ = db.UpsertFileInfo(info)
			return &Result{Info: info, Cached: false}, nil
		}

		ExtractFromRangeReader(workCtx, rr, effectiveSize, info)

		if err := db.UpsertFileInfo(info); err != nil {
			// Still return extracted info even if DB persistence fails.
			info.ErrorMsg = strings.TrimSpace(info.ErrorMsg + " (db save failed)")
		}
		return &Result{
			Info:   info,
			Cached: false,
		}, nil
	})
	if err != nil {
		return nil, err
	}

	return &Result{
		Info:   res.Info,
		Cached: res.Cached,
		Shared: shared,
	}, nil
}

// ExtractFromRangeReader inspects file content using bounded Range reads and
// populates info's indexed fields and ExtraJSON. Exported for direct unit testing.
func ExtractFromRangeReader(ctx context.Context, rr model.RangeReaderIF, size int64, info *model.FileInfo) {
	if info.Extension == "" {
		info.Extension = strings.ToLower(stdpath.Ext(info.Name))
	}
	if info.Category == "" {
		info.Category = classifyCategory(info.Name, info.Extension)
	}
	if info.MimeType == "" {
		info.MimeType = guessMimeType(info.Extension)
	}
	if info.Status == "" {
		info.Status = model.FileInfoStatusOK
	}

	chunkReader := NewRangeChunkReader(ctx, rr, size, DefaultChunkSize, DefaultMaxReadBytes)
	extra := make(map[string]any)

	if size > 0 {
		switch info.Category {
		case model.FileInfoCategoryVideo:
			parseVideo(chunkReader, info.Extension, info, extra)
		case model.FileInfoCategoryImage:
			parseImage(chunkReader, info.Extension, info, extra)
		case model.FileInfoCategoryAudio:
			parseAudio(chunkReader, info.Extension, info, extra)
		case model.FileInfoCategoryDocument:
			parseDocument(chunkReader, info.Extension, info, extra)
		default:
			parseBinary(chunkReader, info, extra)
		}
	}

	info.ReadBytes = chunkReader.ReadBytes()
	if info.PathHash == "" && info.Path != "" {
		info.PathHash = model.ComputeFileInfoPathHash(info.Path)
	}
	if len(extra) > 0 {
		if b, err := json.Marshal(extra); err == nil {
			info.ExtraJSON = string(b)
		}
	}
}

func classifyCategory(name, ext string) string {
	switch ext {
	case ".docx", ".pptx", ".xlsx", ".docm", ".pptm", ".xlsm",
		".doc", ".ppt", ".xls", ".odt", ".odp", ".ods", ".pdf",
		".txt", ".md", ".markdown", ".json", ".xml", ".csv",
		".yaml", ".yml", ".log", ".ini", ".toml", ".html", ".htm", ".rtf":
		return model.FileInfoCategoryDocument
	case ".mp4", ".m4v", ".mov", ".mkv", ".webm", ".avi", ".flv", ".3gp", ".3g2", ".f4v", ".wmv", ".ts", ".m2ts":
		return model.FileInfoCategoryVideo
	case ".mp3", ".flac", ".wav", ".wave", ".ogg", ".oga", ".opus", ".m4a", ".m4b", ".aac", ".alac", ".wma", ".ape":
		return model.FileInfoCategoryAudio
	case ".jpg", ".jpeg", ".png", ".gif", ".webp", ".bmp", ".tif", ".tiff", ".svg", ".ico", ".avif", ".heic", ".heif":
		return model.FileInfoCategoryImage
	}

	switch utils.GetFileType(name) {
	case conf.VIDEO:
		return model.FileInfoCategoryVideo
	case conf.AUDIO:
		return model.FileInfoCategoryAudio
	case conf.IMAGE:
		return model.FileInfoCategoryImage
	case conf.TEXT:
		return model.FileInfoCategoryDocument
	default:
		return model.FileInfoCategoryBinary
	}
}

func guessMimeType(ext string) string {
	if ext != "" {
		if m := mime.TypeByExtension(ext); m != "" {
			if i := strings.IndexByte(m, ';'); i >= 0 {
				m = strings.TrimSpace(m[:i])
			}
			return m
		}
	}
	switch ext {
	case ".mkv":
		return "video/x-matroska"
	case ".flv":
		return "video/x-flv"
	case ".flac":
		return "audio/flac"
	case ".opus":
		return "audio/opus"
	case ".docx":
		return "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	case ".pptx":
		return "application/vnd.openxmlformats-officedocument.presentationml.presentation"
	case ".xlsx":
		return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	case ".odt":
		return "application/vnd.oasis.opendocument.text"
	case ".odp":
		return "application/vnd.oasis.opendocument.presentation"
	case ".ods":
		return "application/vnd.oasis.opendocument.spreadsheet"
	default:
		return "application/octet-stream"
	}
}
