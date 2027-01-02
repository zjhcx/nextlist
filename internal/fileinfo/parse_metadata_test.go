package fileinfo

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func buildIPTCDataset(record, dataset byte, value []byte) []byte {
	var b bytes.Buffer
	b.WriteByte(0x1c)
	b.WriteByte(record)
	b.WriteByte(dataset)
	_ = binary.Write(&b, binary.BigEndian, uint16(len(value)))
	b.Write(value)
	return b.Bytes()
}

func buildID3v23Frame(id string, text string) []byte {
	// Encoding 0x03 = UTF-8
	payload := append([]byte{0x03}, []byte(text)...)
	var frame bytes.Buffer
	frame.WriteString(id)
	_ = binary.Write(&frame, binary.BigEndian, uint32(len(payload)))
	frame.Write([]byte{0x00, 0x00}) // flags
	frame.Write(payload)
	return frame.Bytes()
}

func buildID3v23Tag(frames []byte) []byte {
	size := len(frames)
	syncsafe := []byte{
		byte((size >> 21) & 0x7f),
		byte((size >> 14) & 0x7f),
		byte((size >> 7) & 0x7f),
		byte(size & 0x7f),
	}
	var out bytes.Buffer
	out.WriteString("ID3")
	out.Write([]byte{0x03, 0x00, 0x00}) // v2.3.0, no flags
	out.Write(syncsafe)
	out.Write(frames)
	return out.Bytes()
}

func buildID3v22Tag(id string, text string) []byte {
	payload := append([]byte{0x00}, []byte(text)...) // ISO-8859-1
	n := len(payload)
	var frame bytes.Buffer
	frame.WriteString(id)
	frame.Write([]byte{byte(n >> 16), byte(n >> 8), byte(n)})
	frame.Write(payload)

	size := frame.Len()
	syncsafe := []byte{
		byte((size >> 21) & 0x7f),
		byte((size >> 14) & 0x7f),
		byte((size >> 7) & 0x7f),
		byte(size & 0x7f),
	}
	var out bytes.Buffer
	out.WriteString("ID3")
	out.Write([]byte{0x02, 0x00, 0x00}) // v2.2.0, no flags
	out.Write(syncsafe)
	out.Write(frame.Bytes())
	return out.Bytes()
}

func TestExtractJPEGIPTCCopyright(t *testing.T) {
	iptc := append(
		buildIPTCDataset(2, 5, []byte("Title")),
		buildIPTCDataset(2, 116, []byte("© 2026 IPTC JPEG"))...,
	)

	// Build APP13 Photoshop 3.0 payload with an unrelated 8BIM block followed by 0x0404.
	var app13 bytes.Buffer
	app13.WriteString("Photoshop 3.0\x00")
	// Unrelated block 0x040c with 3-byte name ("abc" -> length 3 + 3 = 6, already even)
	app13.WriteString("8BIM")
	_ = binary.Write(&app13, binary.BigEndian, uint16(0x040c))
	app13.Write([]byte{3, 'a', 'b', 'c'})
	_ = binary.Write(&app13, binary.BigEndian, uint32(3))
	app13.Write([]byte{1, 2, 3, 0}) // padded to even
	// IPTC block 0x0404 with empty Pascal name (1 byte len=0, padded to 2 bytes)
	app13.WriteString("8BIM")
	_ = binary.Write(&app13, binary.BigEndian, uint16(0x0404))
	app13.Write([]byte{0, 0})
	_ = binary.Write(&app13, binary.BigEndian, uint32(len(iptc)))
	app13.Write(iptc)
	if len(iptc)%2 == 1 {
		app13.WriteByte(0)
	}

	var jpeg bytes.Buffer
	jpeg.Write([]byte{0xff, 0xd8}) // SOI
	jpeg.Write([]byte{0xff, 0xed}) // APP13
	_ = binary.Write(&jpeg, binary.BigEndian, uint16(2+app13.Len()))
	jpeg.Write(app13.Bytes())
	jpeg.Write([]byte{0xff, 0xd9}) // EOI

	info := &model.FileInfo{}
	extra := map[string]any{}
	parseJPEGMetadata(jpeg.Bytes(), info, extra)

	assert.Equal(t, "© 2026 IPTC JPEG", extra["copyright"])
}

func TestExtractTIFFIPTCCopyright(t *testing.T) {
	iptc := buildIPTCDataset(2, 116, []byte("© 2026 IPTC TIFF"))
	iptcOffset := uint32(26)

	var tiff bytes.Buffer
	tiff.WriteString("II")
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(42))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(8))
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(1))
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(0x83bb)) // IPTC-NAA
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(1))      // BYTE
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(len(iptc)))
	_ = binary.Write(&tiff, binary.LittleEndian, iptcOffset)
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(0))
	tiff.Write(iptc)

	info := &model.FileInfo{}
	extra := map[string]any{}
	parseTIFFEXIF(tiff.Bytes(), info, extra)

	assert.Equal(t, "© 2026 IPTC TIFF", extra["copyright"])
}

func TestExtractDublinCoreRights(t *testing.T) {
	t.Run("dcterms:rights in RDF", func(t *testing.T) {
		xmlData := `<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns:dcterms="http://purl.org/dc/terms/">
  <rdf:Description>
    <dcterms:rights>© 2026 DC Terms</dcterms:rights>
  </rdf:Description>
</rdf:RDF>`
		assert.Equal(t, "© 2026 DC Terms", extractXMPCopyright([]byte(xmlData)))
	})

	t.Run("OOXML docProps/core.xml dc:rights", func(t *testing.T) {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		coreXML := `<?xml version="1.0" encoding="UTF-8"?>
<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties"
  xmlns:dc="http://purl.org/dc/elements/1.1/">
  <dc:title>Report</dc:title>
  <dc:rights>© 2026 OOXML Rights</dc:rights>
</cp:coreProperties>`
		w, err := zw.Create("docProps/core.xml")
		require.NoError(t, err)
		_, err = w.Write([]byte(coreXML))
		require.NoError(t, err)
		require.NoError(t, zw.Close())

		info := &model.FileInfo{Name: "report.docx"}
		rr := &countingRangeReader{data: buf.Bytes()}
		ExtractFromRangeReader(context.Background(), rr, int64(buf.Len()), info)

		var extra map[string]any
		require.NoError(t, json.Unmarshal([]byte(info.ExtraJSON), &extra))
		assert.Equal(t, "© 2026 OOXML Rights", extra["copyright"])
	})

	t.Run("ODF meta.xml dc:rights", func(t *testing.T) {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		metaXML := `<?xml version="1.0" encoding="UTF-8"?>
<office:document-meta xmlns:office="urn:oasis:names:tc:opendocument:xmlns:office:1.0"
  xmlns:dc="http://purl.org/dc/elements/1.1/">
  <office:meta>
    <dc:title>Doc</dc:title>
    <dc:rights>© 2026 ODF Rights</dc:rights>
  </office:meta>
</office:document-meta>`
		w, err := zw.Create("meta.xml")
		require.NoError(t, err)
		_, err = w.Write([]byte(metaXML))
		require.NoError(t, err)
		require.NoError(t, zw.Close())

		info := &model.FileInfo{Name: "doc.odt"}
		rr := &countingRangeReader{data: buf.Bytes()}
		ExtractFromRangeReader(context.Background(), rr, int64(buf.Len()), info)

		var extra map[string]any
		require.NoError(t, json.Unmarshal([]byte(info.ExtraJSON), &extra))
		assert.Equal(t, "© 2026 ODF Rights", extra["copyright"])
	})
}

func TestExtractID3Copyright(t *testing.T) {
	t.Run("ID3v2.3 TCOP", func(t *testing.T) {
		frames := append(
			buildID3v23Frame("TIT2", "Track One"),
			buildID3v23Frame("TCOP", "© 2026 ID3v2.3 Studio")...,
		)
		mp3 := append(buildID3v23Tag(frames), make([]byte, 32)...)

		info := &model.FileInfo{Name: "track.mp3"}
		rr := &countingRangeReader{data: mp3}
		ExtractFromRangeReader(context.Background(), rr, int64(len(mp3)), info)

		assert.Equal(t, "Track One", info.Title)
		var extra map[string]any
		require.NoError(t, json.Unmarshal([]byte(info.ExtraJSON), &extra))
		assert.Equal(t, "© 2026 ID3v2.3 Studio", extra["copyright"])
	})

	t.Run("ID3v2.2 TCR", func(t *testing.T) {
		mp3 := append(buildID3v22Tag("TCR", "(C) 2026 ID3v2.2"), make([]byte, 32)...)

		info := &model.FileInfo{Name: "legacy.mp3"}
		rr := &countingRangeReader{data: mp3}
		ExtractFromRangeReader(context.Background(), rr, int64(len(mp3)), info)

		var extra map[string]any
		require.NoError(t, json.Unmarshal([]byte(info.ExtraJSON), &extra))
		assert.Equal(t, "(C) 2026 ID3v2.2", extra["copyright"])
	})
}

func buildLargeXMPPacket(withCopyright bool) []byte {
	var b bytes.Buffer
	b.WriteString(`<x:xmpmeta xmlns:x="adobe:ns:meta/">
  <rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"
    xmlns:dc="http://purl.org/dc/elements/1.1/"
    xmlns:xmp="http://ns.adobe.com/xap/1.0/"
    xmlns:photoshop="http://ns.adobe.com/photoshop/1.0/">
    <rdf:Description xmp:CreatorTool="Adobe Photoshop 26.0" photoshop:ColorMode="3">`)
	if withCopyright {
		b.WriteString(`
      <dc:rights><rdf:Alt><rdf:li xml:lang="x-default">© 2026 Benchmark Studio</rdf:li></rdf:Alt></dc:rights>`)
	}
	b.WriteString(`
      <photoshop:DocumentAncestors><rdf:Bag>`)
	for i := 0; i < 120; i++ {
		b.WriteString(`<rdf:li>xmp.did:00000000-1111-2222-3333-444444444444</rdf:li>`)
	}
	b.WriteString(`
      </rdf:Bag></photoshop:DocumentAncestors>
    </rdf:Description>
  </rdf:RDF>
</x:xmpmeta>`)
	return b.Bytes()
}

func BenchmarkExtractXMPCopyrightHitEarly(b *testing.B) {
	packet := buildLargeXMPPacket(true)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = extractXMPCopyright(packet)
	}
}

func BenchmarkExtractXMPCopyrightMiss(b *testing.B) {
	packet := buildLargeXMPPacket(false)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = extractXMPCopyright(packet)
	}
}

func BenchmarkExtractJPEGIPTCCopyright(b *testing.B) {
	iptc := append(
		buildIPTCDataset(2, 5, []byte("Title")),
		buildIPTCDataset(2, 116, []byte("© 2026 IPTC JPEG"))...,
	)
	var app13 bytes.Buffer
	app13.WriteString("Photoshop 3.0\x00")
	app13.WriteString("8BIM")
	_ = binary.Write(&app13, binary.BigEndian, uint16(0x0404))
	app13.Write([]byte{0, 0})
	_ = binary.Write(&app13, binary.BigEndian, uint32(len(iptc)))
	app13.Write(iptc)
	if len(iptc)%2 == 1 {
		app13.WriteByte(0)
	}
	var jpeg bytes.Buffer
	jpeg.Write([]byte{0xff, 0xd8, 0xff, 0xed})
	_ = binary.Write(&jpeg, binary.BigEndian, uint16(2+app13.Len()))
	jpeg.Write(app13.Bytes())
	jpeg.Write([]byte{0xff, 0xd9})
	data := jpeg.Bytes()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		info := &model.FileInfo{}
		extra := map[string]any{}
		parseJPEGMetadata(data, info, extra)
	}
}

func BenchmarkExtractIPTCMiss(b *testing.B) {
	data := bytes.Repeat([]byte{0x41, 0x42, 0x43, 0x44}, 1024)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = extractIPTCCopyright(data)
	}
}

func BenchmarkExtractID3Copyright(b *testing.B) {
	frames := append(
		buildID3v23Frame("TIT2", "Track One"),
		buildID3v23Frame("TCOP", "© 2026 ID3v2.3 Studio")...,
	)
	mp3 := append(buildID3v23Tag(frames), make([]byte, 32)...)
	rr := &countingRangeReader{data: mp3}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		info := &model.FileInfo{Name: "track.mp3"}
		ExtractFromRangeReader(context.Background(), rr, int64(len(mp3)), info)
	}
}
