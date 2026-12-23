package handles

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	stdpath "path"
	"strconv"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/fs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/internal/setting"
	"github.com/OpenListTeam/OpenList/v4/internal/stream"
	"github.com/OpenListTeam/OpenList/v4/internal/task"
	"github.com/OpenListTeam/OpenList/v4/pkg/torrent"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/cloudwego/hertz/pkg/app"
	hutils "github.com/cloudwego/hertz/pkg/common/utils"
)

func getLastModified(ctx context.Context, c *app.RequestContext) time.Time {
	now := time.Now()
	lastModifiedStr := string(c.GetHeader("Last-Modified"))
	lastModifiedMillisecond, err := strconv.ParseInt(lastModifiedStr, 10, 64)
	if err != nil {
		return now
	}
	lastModified := time.UnixMilli(lastModifiedMillisecond)
	return lastModified
}

// shouldIgnoreSystemFile checks if the filename should be ignored based on settings
func shouldIgnoreSystemFile(filename string) bool {
	if setting.GetBool(conf.IgnoreSystemFiles) {
		return utils.IsSystemFile(filename)
	}
	return false
}

func requestBodyReader(ctx context.Context, c *app.RequestContext) io.ReadCloser {
	var r io.Reader
	if c.Request.IsBodyStream() {
		r = c.RequestBodyStream()
	} else {
		r = bytes.NewReader(c.Request.Body())
	}
	if limiter := common.GetUploadLimiter(ctx); limiter != nil {
		return &stream.RateLimitReader{
			Reader:  r,
			Limiter: limiter,
			Ctx:     ctx,
		}
	}
	if rc, ok := r.(io.ReadCloser); ok {
		return rc
	}
	return io.NopCloser(r)
}

func FsStream(ctx context.Context, c *app.RequestContext) {
	body := requestBodyReader(ctx, c)
	defer func() {
		if n, _ := io.ReadFull(body, []byte{0}); n == 1 {
			_, _ = utils.CopyWithBuffer(io.Discard, body)
		}
		_ = body.Close()
	}()
	path := string(c.GetHeader("File-Path"))
	path, err := url.PathUnescape(path)
	if err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	asTask := string(c.GetHeader("As-Task")) == "true"
	overwrite := string(c.GetHeader("Overwrite")) != "false"
	user := ctx.Value(conf.UserKey).(*model.User)
	path, err = user.JoinPath(path)
	if err != nil {
		common.ErrorResp(c, err, 403)
		return
	}
	if !overwrite {
		if res, _ := fs.Get(ctx, path, &fs.GetArgs{NoLog: true}); res != nil {
			common.ErrorStrResp(c, "file exists", 403)
			return
		}
	}
	dir, name := stdpath.Split(path)
	// Check if system file should be ignored
	if shouldIgnoreSystemFile(name) {
		common.ErrorStrResp(c, errs.IgnoredSystemFile.Error(), 403)
		return
	}
	// 如果请求头 Content-Length 和 X-File-Size 都没有，则 size=-1，表示未知大小的流式上传
	size := int64(c.Request.Header.ContentLength())
	if size < 0 {
		sizeStr := string(c.GetHeader("X-File-Size"))
		if sizeStr != "" {
			size, err = strconv.ParseInt(sizeStr, 10, 64)
			if err != nil {
				common.ErrorResp(c, err, 400)
				return
			}
		}
	}
	h := make(map[*utils.HashType]string)
	if md5 := string(c.GetHeader("X-File-Md5")); md5 != "" {
		h[utils.MD5] = md5
	}
	if sha1 := string(c.GetHeader("X-File-Sha1")); sha1 != "" {
		h[utils.SHA1] = sha1
	}
	if sha256 := string(c.GetHeader("X-File-Sha256")); sha256 != "" {
		h[utils.SHA256] = sha256
	}
	mimetype := string(c.GetHeader("Content-Type"))
	if len(mimetype) == 0 {
		mimetype = utils.GetMimeType(name)
	}
	generateSeed := shouldGenerateUploadSeed(ctx, c, dir)
	if generateSeed {
		if err = validateUploadSeedRequest(ctx, c); err != nil {
			common.ErrorStrResp(c, err.Error(), 400)
			return
		}
	}
	if generateSeed && asTask {
		common.ErrorStrResp(c, "seed sidecar generation requires synchronous upload", 400)
		return
	}
	// CAS 的分片大小由文件大小决定；大小未知时无法在流式读取过程中切对边界，
	// 读完再补算也不可能（数据已经写走）。在落盘前拒绝，避免「主文件已写入、
	// sidecar 阶段才失败」的不一致。
	if generateSeed && size < 0 && seedSidecarWantsCAS(ctx, c) {
		common.ErrorStrResp(c, "CAS sidecar generation requires a known file size: send Content-Length or X-File-Size", 400)
		return
	}
	var seedHasher *torrent.HashWriter
	var uploadReader io.Reader = body
	if generateSeed {
		sliceSize := uploadSeedSliceSize(ctx, c, size)
		seedHasher = torrent.NewHashWriter(sliceSize, sliceSize, 0)
		uploadReader = io.TeeReader(body, seedHasher)
	}
	s := &stream.FileStream{
		Obj: &model.Object{
			Name:     name,
			Size:     size,
			Modified: getLastModified(ctx, c),
			HashInfo: utils.NewHashInfoByMap(h),
		},
		Reader:       uploadReader,
		Mimetype:     mimetype,
		WebPutAsTask: asTask,
	}
	var t task.TaskExtensionInfo
	if asTask {
		t, err = fs.PutAsTask(ctx, dir, s)
	} else {
		err = fs.PutDirectly(ctx, dir, s)
	}
	if err != nil {
		common.ErrorResp(c, err, 500)
		return
	}
	if generateSeed {
		if err = writeUploadSeedSidecar(ctx, c, dir, name, size, seedHasher); err != nil {
			common.ErrorResp(c, err, 500)
			return
		}
	}
	if t == nil {
		common.SuccessResp(c)
		return
	}
	common.SuccessResp(c, hutils.H{
		"task": getTaskInfo(t),
	})
}

func FsForm(ctx context.Context, c *app.RequestContext) {
	body := requestBodyReader(ctx, c)
	defer func() {
		if n, _ := io.ReadFull(body, []byte{0}); n == 1 {
			_, _ = utils.CopyWithBuffer(io.Discard, body)
		}
		_ = body.Close()
	}()
	path := string(c.GetHeader("File-Path"))
	path, err := url.PathUnescape(path)
	if err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	asTask := string(c.GetHeader("As-Task")) == "true"
	overwrite := string(c.GetHeader("Overwrite")) != "false"
	user := ctx.Value(conf.UserKey).(*model.User)
	path, err = user.JoinPath(path)
	if err != nil {
		common.ErrorResp(c, err, 403)
		return
	}
	if !overwrite {
		if res, _ := fs.Get(ctx, path, &fs.GetArgs{NoLog: true}); res != nil {
			common.ErrorStrResp(c, "file exists", 403)
			return
		}
	}
	storage, err := fs.GetStorage(path, &fs.GetStoragesArgs{})
	if err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	if storage.Config().NoUpload {
		common.ErrorStrResp(c, "Current storage doesn't support upload", 405)
		return
	}
	file, err := c.FormFile("file")
	if err != nil {
		common.ErrorResp(c, err, 500)
		return
	}
	f, err := file.Open()
	if err != nil {
		common.ErrorResp(c, err, 500)
		return
	}
	defer f.Close()
	dir, name := stdpath.Split(path)
	// Check if system file should be ignored
	if shouldIgnoreSystemFile(name) {
		common.ErrorStrResp(c, errs.IgnoredSystemFile.Error(), 403)
		return
	}
	h := make(map[*utils.HashType]string)
	if md5 := string(c.GetHeader("X-File-Md5")); md5 != "" {
		h[utils.MD5] = md5
	}
	if sha1 := string(c.GetHeader("X-File-Sha1")); sha1 != "" {
		h[utils.SHA1] = sha1
	}
	if sha256 := string(c.GetHeader("X-File-Sha256")); sha256 != "" {
		h[utils.SHA256] = sha256
	}
	mimetype := file.Header.Get("Content-Type")
	if len(mimetype) == 0 {
		mimetype = utils.GetMimeType(name)
	}
	generateSeed := shouldGenerateUploadSeed(ctx, c, dir)
	if generateSeed {
		if err = validateUploadSeedRequest(ctx, c); err != nil {
			common.ErrorStrResp(c, err.Error(), 400)
			return
		}
	}
	if generateSeed && asTask {
		common.ErrorStrResp(c, "seed sidecar generation requires synchronous upload", 400)
		return
	}
	var seedHasher *torrent.HashWriter
	var uploadReader io.Reader = f
	if generateSeed {
		sliceSize := uploadSeedSliceSize(ctx, c, file.Size)
		seedHasher = torrent.NewHashWriter(sliceSize, sliceSize, 0)
		uploadReader = io.TeeReader(f, seedHasher)
	}
	s := &stream.FileStream{
		Obj: &model.Object{
			Name:     name,
			Size:     file.Size,
			Modified: getLastModified(ctx, c),
			HashInfo: utils.NewHashInfoByMap(h),
		},
		Reader:       uploadReader,
		Mimetype:     mimetype,
		WebPutAsTask: asTask,
	}
	var t task.TaskExtensionInfo
	if asTask {
		s.Reader = struct {
			io.Reader
		}{f}
		t, err = fs.PutAsTask(ctx, dir, s)
	} else {
		err = fs.PutDirectly(ctx, dir, s)
	}
	if err != nil {
		common.ErrorResp(c, err, 500)
		return
	}
	if generateSeed {
		if err = writeUploadSeedSidecar(ctx, c, dir, name, file.Size, seedHasher); err != nil {
			common.ErrorResp(c, err, 500)
			return
		}
	}
	if t == nil {
		common.SuccessResp(c)
		return
	}
	common.SuccessResp(c, hutils.H{
		"task": getTaskInfo(t),
	})
}

func shouldGenerateUploadSeed(ctx context.Context, c *app.RequestContext, path string) bool {
	if strings.TrimSpace(string(c.GetHeader("X-Seed-Sidecars"))) != "" {
		return true
	}
	policy := strings.ToLower(strings.TrimSpace(string(c.GetHeader("X-Generate-Seed"))))
	if policy != "" && policy != "inherit" {
		return policy == "on" || policy == "true" || policy == "1"
	}
	if storage := op.GetBalancedStorage(path); storage != nil {
		policy = strings.ToLower(strings.TrimSpace(storage.GetStorage().SeedPolicy))
	}
	if policy == "" || policy == "inherit" {
		policy = strings.ToLower(setting.GetStr(conf.SeedAutoGeneratePolicy, "off"))
	}
	return (policy == "on" || policy == "true" || policy == "1") && configuredSeedFormats() != ""
}

func seedPieceSize(ctx context.Context, c *app.RequestContext) int64 {
	value := string(c.GetHeader("X-Seed-Piece-Size"))
	if value == "" {
		return torrent.DefaultPieceSize
	}
	size, err := strconv.ParseInt(value, 10, 64)
	if err != nil || size <= 0 || size > 1<<30 {
		return torrent.DefaultPieceSize
	}
	return size
}

// seedSidecarFormats 返回本次上传要生成的种子格式串。
// 请求头优先（X-Seed-Sidecars / X-Seed-Format），其次全局策略。
func seedSidecarFormats(ctx context.Context, c *app.RequestContext) string {
	formatsHeader := strings.TrimSpace(string(c.GetHeader("X-Seed-Sidecars")))
	if formatsHeader == "" {
		formatsHeader = strings.TrimSpace(string(c.GetHeader("X-Seed-Format")))
	}
	if formatsHeader == "" {
		formatsHeader = configuredSeedFormats()
	}
	return formatsHeader
}

// seedSidecarWantsCAS reports whether this upload asks for a .cas sidecar.
func seedSidecarWantsCAS(ctx context.Context, c *app.RequestContext) bool {
	for _, format := range strings.Split(strings.ToLower(seedSidecarFormats(ctx, c)), ",") {
		if strings.TrimSpace(format) == "cas" {
			return true
		}
	}
	return false
}

// uploadSeedSliceSize 返回上传时计算哈希应使用的分片大小。
// CAS 的分片由文件大小唯一决定（CASSliceSize），请求头里的 piece size 对它无效；
// 其它格式沿用请求头/默认值。
func uploadSeedSliceSize(ctx context.Context, c *app.RequestContext, fileSize int64) int64 {
	if seedSidecarWantsCAS(ctx, c) {
		return torrent.CASSliceSize(fileSize)
	}
	return seedPieceSize(ctx, c)
}

func configuredSeedFormats() string {
	policies := make(map[string]string)
	if err := json.Unmarshal([]byte(setting.GetStr(conf.SeedFormatPolicies)), &policies); err != nil {
		return ""
	}
	formats := make([]string, 0, 3)
	for _, format := range []string{"oss", "torrent", "cas"} {
		if strings.EqualFold(strings.TrimSpace(policies[format]), "on") {
			formats = append(formats, format)
		}
	}
	return strings.Join(formats, ",")
}

// validateUploadSeedRequest rejects invalid seed sidecar headers before the
// main file is stored, so a bad X-Seed-* header cannot leave a partially
// uploaded file behind.
func validateUploadSeedRequest(ctx context.Context, c *app.RequestContext) error {
	if _, err := fs.NormalizeSeedFormats(strings.Split(seedSidecarFormats(ctx, c), ",")); err != nil {
		return err
	}
	if raw := strings.TrimSpace(string(c.GetHeader("X-Seed-Hash-Matrix"))); raw != "" {
		var matrix SeedHashMatrix
		if err := json.Unmarshal([]byte(raw), &matrix); err != nil {
			return fmt.Errorf("invalid seed hash matrix: %w", err)
		}
	}
	return nil
}

func writeUploadSeedSidecar(ctx context.Context, c *app.RequestContext, dir, name string, expectedSize int64, hasher *torrent.HashWriter) error {
	if hasher == nil {
		return nil
	}
	hasher.Finish()
	if expectedSize >= 0 && hasher.GetTotalWritten() != expectedSize {
		return fmt.Errorf("seed sidecar requires a complete stream: read %d of %d bytes", hasher.GetTotalWritten(), expectedSize)
	}
	seed := torrent.NewSeed(name, "OpenList", uploadSeedSliceSize(ctx, c, expectedSize))
	formats, err := fs.NormalizeSeedFormats(strings.Split(seedSidecarFormats(ctx, c), ","))
	if err != nil {
		return err
	}
	matrix := SeedHashMatrix{}
	if rawMatrix := strings.TrimSpace(string(c.GetHeader("X-Seed-Hash-Matrix"))); rawMatrix != "" {
		if err = json.Unmarshal([]byte(rawMatrix), &matrix); err != nil {
			return fmt.Errorf("invalid seed hash matrix: %w", err)
		}
	}
	matrix = normalizedSeedMatrix(matrix, formats)
	seedFile := hasher.BuildSeedFile(name, getLastModified(ctx, c).UTC().Format(time.RFC3339))
	applySeedMatrix(&seedFile, matrix)
	seed.Files = []torrent.SeedFile{seedFile}
	seen := make(map[string]struct{}, 3)
	for _, rawFormat := range formats {
		format := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(rawFormat), "."))
		if format == "bt" {
			format = "torrent"
		}
		if _, exists := seen[format]; exists {
			continue
		}
		seen[format] = struct{}{}
		data, err := fs.EncodeGeneratedSeed(seed, format, hasher.GetPieceHashes())
		if err != nil {
			return fmt.Errorf("generate %s seed sidecar: %w", format, err)
		}
		sidecar := &stream.FileStream{
			Ctx:    ctx,
			Obj:    &model.Object{Name: name + "." + format, Size: int64(len(data)), Modified: time.Now()},
			Reader: bytes.NewReader(data), Mimetype: "application/octet-stream",
		}
		if err = fs.PutDirectly(ctx, dir, sidecar, true); err != nil {
			return fmt.Errorf("upload %s seed sidecar: %w", format, err)
		}
	}
	return nil
}
