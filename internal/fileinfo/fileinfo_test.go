package fileinfo

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/http_range"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type countingRangeReader struct {
	data  []byte
	calls atomic.Int64
	bytes atomic.Int64
}

func (c *countingRangeReader) RangeRead(ctx context.Context, r http_range.Range) (io.ReadCloser, error) {
	c.calls.Add(1)
	start := r.Start
	if start < 0 {
		start = 0
	}
	if start >= int64(len(c.data)) {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	end := int64(len(c.data))
	if r.Length >= 0 && start+r.Length < end {
		end = start + r.Length
	}
	slice := c.data[start:end]
	c.bytes.Add(int64(len(slice)))
	return io.NopCloser(bytes.NewReader(slice)), nil
}

func TestRangeChunkReaderCachingAndBudget(t *testing.T) {
	data := bytes.Repeat([]byte("ABCDEFGH"), 16*1024) // 128 KiB
	rr := &countingRangeReader{data: data}
	cr := NewRangeChunkReader(context.Background(), rr, int64(len(data)), 16*1024, 32*1024)

	buf1, err := cr.ReadSlice(0, 100)
	require.NoError(t, err)
	assert.Equal(t, data[:100], buf1)
	assert.Equal(t, int64(1), rr.calls.Load())

	// Reading again inside the same chunk must hit cache without another RangeRead.
	buf2, err := cr.ReadSlice(50, 200)
	require.NoError(t, err)
	assert.Equal(t, data[50:250], buf2)
	assert.Equal(t, int64(1), rr.calls.Load())

	// Second chunk uses remaining 16 KiB budget.
	_, err = cr.ReadSlice(16*1024, 16)
	require.NoError(t, err)
	assert.Equal(t, int64(2), rr.calls.Load())
	assert.Equal(t, int64(32*1024), cr.ReadBytes())

	// Third chunk exceeds budget and must fail without fetching.
	_, err = cr.ReadSlice(32*1024, 16)
	assert.ErrorIs(t, err, ErrBudgetExceeded)
	assert.Equal(t, int64(2), rr.calls.Load())
}

func TestExtractPNGImage(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 320, 240))
	img.Set(0, 0, color.RGBA{255, 0, 0, 255})
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))

	// Inject a tEXt chunk right before IEND.
	raw := buf.Bytes()
	iendIdx := bytes.Index(raw, []byte("IEND")) - 4
	require.Greater(t, iendIdx, 8)
	textPayload := []byte("Author\x00Alice")
	var chunk bytes.Buffer
	_ = binary.Write(&chunk, binary.BigEndian, uint32(len(textPayload)))
	chunk.WriteString("tEXt")
	chunk.Write(textPayload)
	chunk.Write([]byte{0, 0, 0, 0}) // dummy CRC

	var withText bytes.Buffer
	withText.Write(raw[:iendIdx])
	withText.Write(chunk.Bytes())
	withText.Write(raw[iendIdx:])

	info := &model.FileInfo{Name: "photo.png"}
	rr := &countingRangeReader{data: withText.Bytes()}
	ExtractFromRangeReader(context.Background(), rr, int64(withText.Len()), info)

	assert.Equal(t, model.FileInfoCategoryImage, info.Category)
	assert.Equal(t, 320, info.Width)
	assert.Equal(t, 240, info.Height)
	assert.Equal(t, "Alice", info.Author)
	assert.Equal(t, "PNG", info.Container)
	assert.Equal(t, model.FileInfoStatusOK, info.Status)
}

func TestExtractWAVAudio(t *testing.T) {
	var buf bytes.Buffer
	sampleRate := uint32(44100)
	channels := uint16(2)
	bitsPerSample := uint16(16)
	byteRate := sampleRate * uint32(channels) * uint32(bitsPerSample/8)
	dataSize := byteRate * 5 // 5 seconds

	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(36+dataSize))
	buf.WriteString("WAVE")
	buf.WriteString("fmt ")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1)) // PCM
	_ = binary.Write(&buf, binary.LittleEndian, channels)
	_ = binary.Write(&buf, binary.LittleEndian, sampleRate)
	_ = binary.Write(&buf, binary.LittleEndian, byteRate)
	_ = binary.Write(&buf, binary.LittleEndian, uint16(channels*bitsPerSample/8))
	_ = binary.Write(&buf, binary.LittleEndian, bitsPerSample)
	buf.WriteString("data")
	_ = binary.Write(&buf, binary.LittleEndian, dataSize)

	info := &model.FileInfo{Name: "track.wav"}
	rr := &countingRangeReader{data: buf.Bytes()}
	ExtractFromRangeReader(context.Background(), rr, int64(buf.Len()), info)

	assert.Equal(t, model.FileInfoCategoryAudio, info.Category)
	assert.Equal(t, "WAV", info.Container)
	assert.Equal(t, 44100, info.SampleRate)
	assert.Equal(t, 2, info.Channels)
	assert.Equal(t, int64(5000), info.DurationMs)
	assert.Equal(t, int(byteRate*8), info.Bitrate)
}

func mp4Box(typ string, payload []byte) []byte {
	var b bytes.Buffer
	_ = binary.Write(&b, binary.BigEndian, uint32(8+len(payload)))
	b.WriteString(typ)
	b.Write(payload)
	return b.Bytes()
}

func TestExtractMP4VideoTailMoov(t *testing.T) {
	// ftyp
	ftyp := mp4Box("ftyp", []byte("isom\x00\x00\x02\x00isommp42"))
	// mdat (large dummy region that parser must seek past!)
	mdatPayload := make([]byte, 256*1024)
	mdat := mp4Box("mdat", mdatPayload)

	// mvhd (version 0): 10 seconds at timescale 1000
	createdSec := uint32(time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC).Sub(mp4Epoch).Seconds())
	var mvhd bytes.Buffer
	mvhd.Write([]byte{0, 0, 0, 0})
	_ = binary.Write(&mvhd, binary.BigEndian, createdSec)
	_ = binary.Write(&mvhd, binary.BigEndian, createdSec+60)
	_ = binary.Write(&mvhd, binary.BigEndian, uint32(1000))
	_ = binary.Write(&mvhd, binary.BigEndian, uint32(10000))
	mvhd.Write(make([]byte, 80))

	// tkhd (version 0): 1920x1080
	tkhd := make([]byte, 84)
	binary.BigEndian.PutUint32(tkhd[76:80], 1920<<16)
	binary.BigEndian.PutUint32(tkhd[80:84], 1080<<16)

	// mdhd (version 0): timescale 1000, duration 10000
	mdhd := make([]byte, 20)
	binary.BigEndian.PutUint32(mdhd[12:16], 1000)
	binary.BigEndian.PutUint32(mdhd[16:20], 10000)

	// hdlr: vide
	hdlr := make([]byte, 12)
	copy(hdlr[8:12], "vide")

	// stsd: avc1
	stsd := make([]byte, 16)
	copy(stsd[12:16], "avc1")

	// stts: 300 frames -> 30 fps
	stts := make([]byte, 16)
	binary.BigEndian.PutUint32(stts[4:8], 1)
	binary.BigEndian.PutUint32(stts[8:12], 300)
	binary.BigEndian.PutUint32(stts[12:16], 33)

	stbl := append(mp4Box("stsd", stsd), mp4Box("stts", stts)...)
	minf := mp4Box("stbl", stbl)
	mdia := append(mp4Box("mdhd", mdhd), mp4Box("hdlr", hdlr)...)
	mdia = append(mdia, mp4Box("minf", minf)...)
	trak := append(mp4Box("tkhd", tkhd), mp4Box("mdia", mdia)...)

	// udta/meta/ilst with title & artist
	titleData := mp4Box("data", append(make([]byte, 8), []byte("Sample Movie")...))
	artistData := mp4Box("data", append(make([]byte, 8), []byte("Director Bob")...))
	ilst := append(mp4Box("\xa9nam", titleData), mp4Box("\xa9ART", artistData)...)
	meta := mp4Box("meta", append(make([]byte, 4), mp4Box("ilst", ilst)...))
	udta := mp4Box("udta", meta)

	moov := append(mp4Box("mvhd", mvhd.Bytes()), mp4Box("trak", trak)...)
	moov = append(moov, udta...)

	var file bytes.Buffer
	file.Write(ftyp)
	file.Write(mdat)
	file.Write(mp4Box("moov", moov))

	info := &model.FileInfo{Name: "movie.mp4"}
	rr := &countingRangeReader{data: file.Bytes()}
	ExtractFromRangeReader(context.Background(), rr, int64(file.Len()), info)

	assert.Equal(t, model.FileInfoCategoryVideo, info.Category)
	assert.Equal(t, int64(10000), info.DurationMs)
	assert.Equal(t, 1920, info.Width)
	assert.Equal(t, 1080, info.Height)
	assert.Equal(t, "H.264", info.Codec)
	assert.Equal(t, 30.0, info.FrameRate)
	assert.Equal(t, "Sample Movie", info.Title)
	assert.Equal(t, "Director Bob", info.Author)
	assert.Greater(t, info.DocCreatedAt, int64(0))
	// Must have skipped mdat, reading far fewer bytes than total file size.
	assert.Less(t, info.ReadBytes, int64(file.Len()))
}

func TestExtractOOXMLDocument(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	coreXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties"
  xmlns:dc="http://purl.org/dc/elements/1.1/"
  xmlns:dcterms="http://purl.org/dc/terms/">
  <dc:title>Q4 Deck</dc:title>
  <dc:creator>Carol</dc:creator>
  <dc:description>Quarterly product review</dc:description>
  <dcterms:created>2026-01-10T08:00:00Z</dcterms:created>
  <dcterms:modified>2026-02-15T09:30:00Z</dcterms:modified>
</cp:coreProperties>`
	appXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Properties xmlns="http://schemas.openxmlformats.org/officeDocument/2006/extended-properties">
  <Application>Microsoft PowerPoint</Application>
  <Slides>18</Slides>
  <Words>420</Words>
</Properties>`

	w1, err := zw.Create("docProps/core.xml")
	require.NoError(t, err)
	_, err = w1.Write([]byte(coreXML))
	require.NoError(t, err)

	w2, err := zw.Create("docProps/app.xml")
	require.NoError(t, err)
	_, err = w2.Write([]byte(appXML))
	require.NoError(t, err)

	require.NoError(t, zw.Close())

	info := &model.FileInfo{Name: "review.pptx"}
	rr := &countingRangeReader{data: buf.Bytes()}
	ExtractFromRangeReader(context.Background(), rr, int64(buf.Len()), info)

	assert.Equal(t, model.FileInfoCategoryDocument, info.Category)
	assert.Equal(t, "PPTX", info.Container)
	assert.Equal(t, "Q4 Deck", info.Title)
	assert.Equal(t, "Carol", info.Author)
	assert.Equal(t, "Quarterly product review", info.Description)
	assert.Equal(t, 18, info.PageCount)
	assert.Equal(t, 420, info.WordCount)
	assert.Greater(t, info.DocCreatedAt, int64(0))
	assert.Greater(t, info.DocModifiedAt, int64(0))
}

func TestExtractBinaryLimitedData(t *testing.T) {
	// Fake 64-bit x86_64 ELF binary header padded to 128 KiB.
	data := make([]byte, 128*1024)
	copy(data[0:4], []byte{0x7f, 'E', 'L', 'F'})
	data[4] = 2 // 64-bit
	data[5] = 1 // little-endian
	binary.LittleEndian.PutUint16(data[18:20], 0x3e)

	info := &model.FileInfo{Name: "app.bin"}
	rr := &countingRangeReader{data: data}
	ExtractFromRangeReader(context.Background(), rr, int64(len(data)), info)

	assert.Equal(t, model.FileInfoCategoryBinary, info.Category)
	assert.Equal(t, int64(binarySampleMaxBytes), info.SampleSize)
	assert.Equal(t, int64(binarySampleMaxBytes), info.ReadBytes)
	assert.Contains(t, info.HeaderHex, "7F454C46")
	assert.Contains(t, info.Description, "ELF 64-bit (x86_64)")

	var extra map[string]any
	require.NoError(t, json.Unmarshal([]byte(info.ExtraJSON), &extra))
	assert.Equal(t, "x86_64", extra["architecture"])
}
