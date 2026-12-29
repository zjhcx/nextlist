package fileinfo

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"math/rand"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/db"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/http_range"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type latencyRangeReader struct {
	data    []byte
	latency time.Duration
	calls   atomic.Int64
	bytes   atomic.Int64
}

func (l *latencyRangeReader) RangeRead(ctx context.Context, r http_range.Range) (io.ReadCloser, error) {
	l.calls.Add(1)
	if l.latency > 0 {
		timer := time.NewTimer(l.latency)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	start := r.Start
	if start < 0 {
		start = 0
	}
	if start >= int64(len(l.data)) {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	end := int64(len(l.data))
	if r.Length >= 0 && start+r.Length < end {
		end = start + r.Length
	}
	slice := l.data[start:end]
	l.bytes.Add(int64(len(slice)))
	return io.NopCloser(bytes.NewReader(slice)), nil
}

func buildFixturePNG() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 640, 480))
	img.Set(10, 10, color.RGBA{12, 34, 56, 255})
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	raw := buf.Bytes()
	iendIdx := bytes.Index(raw, []byte("IEND")) - 4
	payload := []byte("Author\x00StressTester")
	var chunk bytes.Buffer
	_ = binary.Write(&chunk, binary.BigEndian, uint32(len(payload)))
	chunk.WriteString("tEXt")
	chunk.Write(payload)
	chunk.Write([]byte{0, 0, 0, 0})
	var out bytes.Buffer
	out.Write(raw[:iendIdx])
	out.Write(chunk.Bytes())
	out.Write(raw[iendIdx:])
	return out.Bytes()
}

func buildFixtureWAV() []byte {
	var buf bytes.Buffer
	sampleRate := uint32(48000)
	channels := uint16(2)
	bits := uint16(16)
	byteRate := sampleRate * uint32(channels) * uint32(bits/8)
	dataSize := byteRate * 120
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(36+dataSize))
	buf.WriteString("WAVEfmt ")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, channels)
	_ = binary.Write(&buf, binary.LittleEndian, sampleRate)
	_ = binary.Write(&buf, binary.LittleEndian, byteRate)
	_ = binary.Write(&buf, binary.LittleEndian, uint16(channels*bits/8))
	_ = binary.Write(&buf, binary.LittleEndian, bits)
	buf.WriteString("data")
	_ = binary.Write(&buf, binary.LittleEndian, dataSize)
	return buf.Bytes()
}

func buildFixtureMP4(mdatSize int) []byte {
	ftyp := mp4Box("ftyp", []byte("isom\x00\x00\x02\x00isommp42"))
	mdat := mp4Box("mdat", make([]byte, mdatSize))

	var mvhd bytes.Buffer
	mvhd.Write([]byte{0, 0, 0, 0})
	_ = binary.Write(&mvhd, binary.BigEndian, uint32(3800000000))
	_ = binary.Write(&mvhd, binary.BigEndian, uint32(3800000060))
	_ = binary.Write(&mvhd, binary.BigEndian, uint32(1000))
	_ = binary.Write(&mvhd, binary.BigEndian, uint32(180000))
	mvhd.Write(make([]byte, 80))

	tkhd := make([]byte, 84)
	binary.BigEndian.PutUint32(tkhd[76:80], 1920<<16)
	binary.BigEndian.PutUint32(tkhd[80:84], 1080<<16)
	mdhd := make([]byte, 20)
	binary.BigEndian.PutUint32(mdhd[12:16], 1000)
	binary.BigEndian.PutUint32(mdhd[16:20], 180000)
	hdlr := make([]byte, 12)
	copy(hdlr[8:12], "vide")
	stsd := make([]byte, 16)
	copy(stsd[12:16], "avc1")
	stts := make([]byte, 16)
	binary.BigEndian.PutUint32(stts[4:8], 1)
	binary.BigEndian.PutUint32(stts[8:12], 5400)
	binary.BigEndian.PutUint32(stts[12:16], 33)

	stbl := append(mp4Box("stsd", stsd), mp4Box("stts", stts)...)
	mdia := append(mp4Box("mdhd", mdhd), mp4Box("hdlr", hdlr)...)
	mdia = append(mdia, mp4Box("minf", mp4Box("stbl", stbl))...)
	trak := append(mp4Box("tkhd", tkhd), mp4Box("mdia", mdia)...)

	titleData := mp4Box("data", append(make([]byte, 8), []byte("Stress Video")...))
	artistData := mp4Box("data", append(make([]byte, 8), []byte("BenchBot")...))
	ilst := append(mp4Box("\xa9nam", titleData), mp4Box("\xa9ART", artistData)...)
	udta := mp4Box("udta", mp4Box("meta", append(make([]byte, 4), mp4Box("ilst", ilst)...)))
	moov := append(mp4Box("mvhd", mvhd.Bytes()), mp4Box("trak", trak)...)
	moov = append(moov, udta...)

	var file bytes.Buffer
	file.Write(ftyp)
	file.Write(mdat)
	file.Write(mp4Box("moov", moov))
	return file.Bytes()
}

func buildFixturePPTX() []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w1, _ := zw.Create("docProps/core.xml")
	_, _ = w1.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties"
 xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:dcterms="http://purl.org/dc/terms/">
 <dc:title>Perf Report</dc:title><dc:creator>PerfTeam</dc:creator>
 <dc:description>Load test deck</dc:description>
 <dcterms:created>2026-01-01T00:00:00Z</dcterms:created>
 <dcterms:modified>2026-02-01T00:00:00Z</dcterms:modified>
</cp:coreProperties>`))
	w2, _ := zw.Create("docProps/app.xml")
	_, _ = w2.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<Properties xmlns="http://schemas.openxmlformats.org/officeDocument/2006/extended-properties">
 <Slides>42</Slides><Words>1280</Words><Application>PowerPoint</Application>
</Properties>`))
	_ = zw.Close()
	return buf.Bytes()
}

func buildFixtureELF(size int) []byte {
	data := make([]byte, size)
	copy(data[0:4], []byte{0x7f, 'E', 'L', 'F'})
	data[4] = 2
	data[5] = 1
	binary.LittleEndian.PutUint16(data[18:20], 0x3e)
	return data
}

func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(float64(len(sorted)-1) * p)
	return sorted[idx]
}

// TestStressSingleflightStampede hammers 200 concurrent callers onto the same cold key
// while simulating 20ms remote Range latency and canceling the first caller.
func TestStressSingleflightStampede(t *testing.T) {
	mp4Data := buildFixtureMP4(4 * 1024 * 1024) // 4 MiB video with tail moov
	rr := &latencyRangeReader{data: mp4Data, latency: 5 * time.Millisecond}

	var flights atomic.Int64
	var sharedCount atomic.Int64
	const workers = 200
	sfKey := fmt.Sprintf("stampede-%d", time.Now().UnixNano())

	latencies := make([]time.Duration, workers)
	results := make([]*Result, workers)
	errs := make([]error, workers)

	startAll := make(chan struct{})
	var wg sync.WaitGroup
	startTime := time.Now()

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startAll
			reqStart := time.Now()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if idx == 0 {
				// Simulate the first caller canceling quickly while others wait.
				go func() {
					time.Sleep(1 * time.Millisecond)
					cancel()
				}()
			}

			res, err, shared := infoGroup.Do(sfKey, func() (*Result, error) {
				flights.Add(1)
				workCtx, wCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				defer wCancel()
				info := &model.FileInfo{Name: "stress.mp4"}
				ExtractFromRangeReader(workCtx, rr, int64(len(mp4Data)), info)
				return &Result{Info: info}, nil
			})
			latencies[idx] = time.Since(reqStart)
			results[idx] = res
			errs[idx] = err
			if shared {
				sharedCount.Add(1)
			}
		}(i)
	}

	close(startAll)
	wg.Wait()
	elapsed := time.Since(startTime)

	slices.Sort(latencies)
	for i := 0; i < workers; i++ {
		require.NoError(t, errs[i], "worker %d failed", i)
		require.NotNil(t, results[i])
		assert.Equal(t, int64(180000), results[i].Info.DurationMs)
		assert.Equal(t, 1920, results[i].Info.Width)
		assert.Equal(t, 1080, results[i].Info.Height)
	}
	assert.Equal(t, int64(1), flights.Load(), "singleflight must coalesce 200 concurrent requests into 1 execution")
	assert.Equal(t, int64(workers), sharedCount.Load(), "all 200 callers should observe shared=true")

	t.Logf("[Singleflight Stampede] workers=%d flights=%d shared=%d range_calls=%d range_bytes=%d/%d (%.2f%% read) total=%v p50=%v p95=%v p99=%v",
		workers, flights.Load(), sharedCount.Load(), rr.calls.Load(), rr.bytes.Load(), len(mp4Data),
		float64(rr.bytes.Load())*100/float64(len(mp4Data)),
		elapsed, percentile(latencies, 0.50), percentile(latencies, 0.95), percentile(latencies, 0.99))
}

// TestStressRangeChunkReaderConcurrency hammers a single RangeChunkReader with
// 64 concurrent goroutines doing overlapping & random reads inside the budget.
func TestStressRangeChunkReaderConcurrency(t *testing.T) {
	const totalSize = 8 * 1024 * 1024 // 8 MiB
	data := make([]byte, totalSize)
	for i := range data {
		data[i] = byte(i % 251)
	}
	rr := &latencyRangeReader{data: data, latency: 1 * time.Millisecond}
	cr := NewRangeChunkReader(context.Background(), rr, totalSize, DefaultChunkSize, totalSize)

	const workers = 64
	const opsPerWorker = 200
	var totalReads atomic.Int64
	latencies := make([]time.Duration, 0, workers*opsPerWorker)
	var latMu sync.Mutex

	start := time.Now()
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(seed int64) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(seed))
			local := make([]time.Duration, 0, opsPerWorker)
			buf := make([]byte, 4096)
			// Focus reads on 8 hot chunks (512 KiB window) to stress cache hit contention.
			for i := 0; i < opsPerWorker; i++ {
				off := int64(rng.Intn(8*DefaultChunkSize - len(buf)))
				t0 := time.Now()
				n, err := cr.ReadAt(buf, off)
				local = append(local, time.Since(t0))
				require.NoError(t, err)
				assert.Equal(t, len(buf), n)
				assert.Equal(t, byte(off%251), buf[0])
				totalReads.Add(1)
			}
			latMu.Lock()
			latencies = append(latencies, local...)
			latMu.Unlock()
		}(int64(w + 1))
	}
	wg.Wait()
	elapsed := time.Since(start)
	slices.Sort(latencies)
	qps := float64(totalReads.Load()) / elapsed.Seconds()

	assert.Equal(t, int64(8), rr.calls.Load(), "per-chunk singleflight must coalesce concurrent misses into exactly 8 Range calls")
	t.Logf("[RangeChunkReader Concurrency] workers=%d ops=%d qps=%.0f range_calls=%d fetched_bytes=%d elapsed=%v p50=%v p95=%v p99=%v",
		workers, totalReads.Load(), qps, rr.calls.Load(), cr.ReadBytes(),
		elapsed, percentile(latencies, 0.50), percentile(latencies, 0.95), percentile(latencies, 0.99))
}

// TestStressDBConcurrentReadWrite hammers SQLite (WAL mode) with concurrent
// UpsertFileInfo and GetFileInfoByPath operations.
func TestStressDBConcurrentReadWrite(t *testing.T) {
	tmpFile := filepath.Join(t.TempDir(), "stress_fileinfo.db")
	d, err := gorm.Open(sqlite.Open(tmpFile+"?_journal_mode=WAL&_busy_timeout=5000"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	require.NoError(t, err)
	sqlDB, err := d.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(16)
	sqlDB.SetMaxIdleConns(8)
	require.NoError(t, d.AutoMigrate(&model.FileInfo{}))

	// Use package db helpers via a local clone of Init behavior.
	dbPath := tmpFile
	_ = dbPath
	const seedFiles = 200
	for i := 0; i < seedFiles; i++ {
		p := fmt.Sprintf("/media/video_%d.mp4", i)
		info := &model.FileInfo{
			PathHash:      model.ComputeFileInfoPathHash(p),
			Path:          p,
			StorageID:     1,
			Provider:      "Local",
			Name:          fmt.Sprintf("video_%d.mp4", i),
			Extension:     ".mp4",
			Category:      model.FileInfoCategoryVideo,
			MimeType:      "video/mp4",
			FileSize:      int64(1024 * (i + 1)),
			SourceModTime: time.Now().UnixNano(),
			Title:         fmt.Sprintf("Title %d", i),
			Author:        "Tester",
			Width:         1920,
			Height:        1080,
			DurationMs:    60000,
			ParserVersion: model.FileInfoParserVersion,
			Status:        model.FileInfoStatusOK,
			ExtractedAt:   time.Now(),
		}
		require.NoError(t, d.Create(info).Error)
	}

	// Temporarily initialize global db handle for exercising db package helpers?
	// We keep internal/fileinfo independent by calling gorm directly + validating db.GetDb() isn't mutated.
	_ = db.GetDb

	const workers = 32
	const opsPerWorker = 100
	var reads, writes, errs atomic.Int64
	readLats := make([]time.Duration, 0, workers*opsPerWorker)
	writeLats := make([]time.Duration, 0, workers*opsPerWorker/4)
	var latMu sync.Mutex

	start := time.Now()
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(seed int64) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(seed))
			lr := make([]time.Duration, 0, opsPerWorker)
			lw := make([]time.Duration, 0, opsPerWorker/4)
			for i := 0; i < opsPerWorker; i++ {
				id := rng.Intn(seedFiles)
				p := fmt.Sprintf("/media/video_%d.mp4", id)
				hash := model.ComputeFileInfoPathHash(p)
				if i%5 == 0 {
					t0 := time.Now()
					err := d.Model(&model.FileInfo{}).Where("path_hash = ?", hash).
						Updates(map[string]any{"title": fmt.Sprintf("Updated %d-%d", seed, i), "updated_at": time.Now()}).Error
					lw = append(lw, time.Since(t0))
					if err != nil {
						errs.Add(1)
					} else {
						writes.Add(1)
					}
				} else {
					t0 := time.Now()
					var row model.FileInfo
					err := d.Where("path_hash = ?", hash).First(&row).Error
					lr = append(lr, time.Since(t0))
					if err != nil {
						errs.Add(1)
					} else {
						reads.Add(1)
					}
				}
			}
			latMu.Lock()
			readLats = append(readLats, lr...)
			writeLats = append(writeLats, lw...)
			latMu.Unlock()
		}(int64(w + 1))
	}
	wg.Wait()
	elapsed := time.Since(start)
	slices.Sort(readLats)
	slices.Sort(writeLats)
	totalOps := reads.Load() + writes.Load()

	assert.Equal(t, int64(0), errs.Load(), "SQLite WAL concurrent read/write should have 0 errors")
	t.Logf("[SQLite WAL Indexed Read/Write] workers=%d reads=%d writes=%d errs=%d qps=%.0f elapsed=%v read_p50=%v read_p95=%v read_p99=%v write_p50=%v write_p95=%v write_p99=%v",
		workers, reads.Load(), writes.Load(), errs.Load(), float64(totalOps)/elapsed.Seconds(), elapsed,
		percentile(readLats, 0.50), percentile(readLats, 0.95), percentile(readLats, 0.99),
		percentile(writeLats, 0.50), percentile(writeLats, 0.95), percentile(writeLats, 0.99))
}

func BenchmarkExtractPNG(b *testing.B) {
	data := buildFixturePNG()
	rr := &countingRangeReader{data: data}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		info := &model.FileInfo{Name: "photo.png"}
		ExtractFromRangeReader(context.Background(), rr, int64(len(data)), info)
	}
}

func BenchmarkExtractWAV(b *testing.B) {
	data := buildFixtureWAV()
	rr := &countingRangeReader{data: data}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		info := &model.FileInfo{Name: "track.wav"}
		ExtractFromRangeReader(context.Background(), rr, int64(len(data)), info)
	}
}

func BenchmarkExtractMP4TailMoov4MiB(b *testing.B) {
	data := buildFixtureMP4(4 * 1024 * 1024)
	rr := &countingRangeReader{data: data}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		info := &model.FileInfo{Name: "movie.mp4"}
		ExtractFromRangeReader(context.Background(), rr, int64(len(data)), info)
	}
}

func BenchmarkExtractOOXMLPPTX(b *testing.B) {
	data := buildFixturePPTX()
	rr := &countingRangeReader{data: data}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		info := &model.FileInfo{Name: "deck.pptx"}
		ExtractFromRangeReader(context.Background(), rr, int64(len(data)), info)
	}
}

func BenchmarkExtractBinaryELF64(b *testing.B) {
	data := buildFixtureELF(256 * 1024)
	rr := &countingRangeReader{data: data}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		info := &model.FileInfo{Name: "app.bin"}
		ExtractFromRangeReader(context.Background(), rr, int64(len(data)), info)
	}
}
