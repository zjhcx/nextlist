package fileinfo

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExtractXMPCopyrightVariants(t *testing.T) {
	tests := []struct {
		name string
		xmp  string
		want string
	}{
		{
			name: "dc:rights prefers x-default over earlier language",
			xmp: `<?xpacket begin="" id="W5M0MpCehiHzreSzNTczkc9d"?>
<x:xmpmeta xmlns:x="adobe:ns:meta/">
  <rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#">
    <rdf:Description xmlns:dc="http://purl.org/dc/elements/1.1/">
      <dc:rights>
        <rdf:Alt>
          <rdf:li xml:lang="zh-CN">版权所有 2026 示例</rdf:li>
          <rdf:li xml:lang="x-default">© 2026 Example Studio</rdf:li>
        </rdf:Alt>
      </dc:rights>
    </rdf:Description>
  </rdf:RDF>
</x:xmpmeta>
<?xpacket end="w"?>`,
			want: "© 2026 Example Studio",
		},
		{
			name: "dc:rights falls back to first non-empty language entry",
			xmp: `<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns:dc="http://purl.org/dc/elements/1.1/">
  <rdf:Description>
    <dc:rights>
      <rdf:Alt>
        <rdf:li xml:lang="ja">著作権 2026</rdf:li>
      </rdf:Alt>
    </dc:rights>
  </rdf:Description>
</rdf:RDF>`,
			want: "著作権 2026",
		},
		{
			name: "dc:rights attribute on rdf:Description",
			xmp: `<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns:dc="http://purl.org/dc/elements/1.1/">
  <rdf:Description dc:rights="Copyright (c) 2026 Attr" />
</rdf:RDF>`,
			want: "Copyright (c) 2026 Attr",
		},
		{
			name: "dc:rights plain element text",
			xmp: `<x:xmpmeta xmlns:x="adobe:ns:meta/">
  <rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns:dc="http://purl.org/dc/elements/1.1/">
    <rdf:Description>
      <dc:rights>© 2026 Plain</dc:rights>
    </rdf:Description>
  </rdf:RDF>
</x:xmpmeta>`,
			want: "© 2026 Plain",
		},
		{
			name: "tiff:Copyright used when dc:rights absent",
			xmp: `<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns:tiff="http://ns.adobe.com/tiff/1.0/">
  <rdf:Description>
    <tiff:Copyright>
      <rdf:Alt>
        <rdf:li xml:lang="x-default">© 2026 TIFF Rights</rdf:li>
      </rdf:Alt>
    </tiff:Copyright>
  </rdf:Description>
</rdf:RDF>`,
			want: "© 2026 TIFF Rights",
		},
		{
			name: "xmpRights:UsageTerms fallback",
			xmp: `<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns:xmpRights="http://ns.adobe.com/xap/1.0/rights/">
  <rdf:Description>
    <xmpRights:UsageTerms>
      <rdf:Alt>
        <rdf:li xml:lang="x-default">CC BY-NC 4.0</rdf:li>
      </rdf:Alt>
    </xmpRights:UsageTerms>
  </rdf:Description>
</rdf:RDF>`,
			want: "CC BY-NC 4.0",
		},
		{
			name: "dc:rights takes precedence over tiff:Copyright and UsageTerms",
			xmp: `<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#"
  xmlns:dc="http://purl.org/dc/elements/1.1/"
  xmlns:tiff="http://ns.adobe.com/tiff/1.0/"
  xmlns:xmpRights="http://ns.adobe.com/xap/1.0/rights/">
  <rdf:Description tiff:Copyright="TIFF Copy" xmpRights:UsageTerms="All Rights">
    <dc:rights>
      <rdf:Alt>
        <rdf:li xml:lang="x-default">DC Rights Wins</rdf:li>
      </rdf:Alt>
    </dc:rights>
  </rdf:Description>
</rdf:RDF>`,
			want: "DC Rights Wins",
		},
		{
			name: "non-XML buffer returns empty",
			xmp:  "not an xml packet at all",
			want: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, extractXMPCopyright([]byte(tc.xmp)))
		})
	}
}

func TestParseXMPDoesNotOverwriteExistingCopyright(t *testing.T) {
	extra := map[string]any{"copyright": "EXIF Copyright"}
	xmp := []byte(`<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns:dc="http://purl.org/dc/elements/1.1/">
  <rdf:Description dc:rights="XMP Copyright" />
</rdf:RDF>`)
	parseXMP(xmp, extra)
	assert.Equal(t, "EXIF Copyright", extra["copyright"])
}

func TestExtractJPEGXMPCopyrightAfterExif(t *testing.T) {
	// Build a minimal TIFF/EXIF payload with Artist ("Bob") and no Copyright.
	var tiff bytes.Buffer
	tiff.WriteString("II")
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(42))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(8))
	// IFD0: 1 entry (0x013b Artist)
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(1))
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(0x013b))
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(2)) // ASCII
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(4)) // "Bob\x00"
	tiff.Write([]byte("Bob\x00"))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(0)) // next IFD

	exifPayload := append([]byte("Exif\x00\x00"), tiff.Bytes()...)
	xmpXML := `<x:xmpmeta xmlns:x="adobe:ns:meta/">
  <rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns:dc="http://purl.org/dc/elements/1.1/">
    <rdf:Description>
      <dc:rights>
        <rdf:Alt>
          <rdf:li xml:lang="x-default">© 2026 JPEG XMP</rdf:li>
        </rdf:Alt>
      </dc:rights>
    </rdf:Description>
  </rdf:RDF>
</x:xmpmeta>`
	xmpPayload := append([]byte("http://ns.adobe.com/xap/1.0/\x00"), []byte(xmpXML)...)

	var jpeg bytes.Buffer
	jpeg.Write([]byte{0xff, 0xd8}) // SOI
	// APP1 EXIF
	jpeg.Write([]byte{0xff, 0xe1})
	_ = binary.Write(&jpeg, binary.BigEndian, uint16(2+len(exifPayload)))
	jpeg.Write(exifPayload)
	// APP1 XMP
	jpeg.Write([]byte{0xff, 0xe1})
	_ = binary.Write(&jpeg, binary.BigEndian, uint16(2+len(xmpPayload)))
	jpeg.Write(xmpPayload)
	jpeg.Write([]byte{0xff, 0xd9}) // EOI

	info := &model.FileInfo{}
	extra := map[string]any{}
	parseJPEGMetadata(jpeg.Bytes(), info, extra)

	assert.Equal(t, "Bob", info.Author)
	assert.Equal(t, "© 2026 JPEG XMP", extra["copyright"])
}

func TestExtractPNGXMPCopyright(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	img.Set(0, 0, color.RGBA{0, 128, 255, 255})
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))

	xmpXML := `<x:xmpmeta xmlns:x="adobe:ns:meta/">
  <rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns:dc="http://purl.org/dc/elements/1.1/">
    <rdf:Description>
      <dc:rights>
        <rdf:Alt>
          <rdf:li xml:lang="x-default">© 2026 PNG XMP</rdf:li>
        </rdf:Alt>
      </dc:rights>
    </rdf:Description>
  </rdf:RDF>
</x:xmpmeta>`

	// iTXt: keyword\0 + compressionFlag(0) + compressionMethod(0) + lang\0 + translated\0 + text
	var itxtPayload bytes.Buffer
	itxtPayload.WriteString("XML:com.adobe.xmp\x00")
	itxtPayload.Write([]byte{0, 0, 0, 0})
	itxtPayload.WriteString(xmpXML)

	raw := buf.Bytes()
	iendIdx := bytes.Index(raw, []byte("IEND")) - 4
	require.Greater(t, iendIdx, 8)

	var chunk bytes.Buffer
	_ = binary.Write(&chunk, binary.BigEndian, uint32(itxtPayload.Len()))
	chunk.WriteString("iTXt")
	chunk.Write(itxtPayload.Bytes())
	chunk.Write([]byte{0, 0, 0, 0})

	var withXMP bytes.Buffer
	withXMP.Write(raw[:iendIdx])
	withXMP.Write(chunk.Bytes())
	withXMP.Write(raw[iendIdx:])

	info := &model.FileInfo{Name: "xmp.png"}
	rr := &countingRangeReader{data: withXMP.Bytes()}
	ExtractFromRangeReader(context.Background(), rr, int64(withXMP.Len()), info)

	var extra map[string]any
	require.NoError(t, json.Unmarshal([]byte(info.ExtraJSON), &extra))
	assert.Equal(t, "© 2026 PNG XMP", extra["copyright"])
	_, hasRaw := extra["png_xml:com.adobe.xmp"]
	assert.False(t, hasRaw)
}

func TestExtractWebPXMPCopyright(t *testing.T) {
	xmpXML := `<x:xmpmeta xmlns:x="adobe:ns:meta/">
  <rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns:dc="http://purl.org/dc/elements/1.1/">
    <rdf:Description dc:rights="© 2026 WebP XMP" />
  </rdf:RDF>
</x:xmpmeta>`
	xmpBytes := []byte(xmpXML)
	var body bytes.Buffer
	body.WriteString("WEBP")
	body.WriteString("XMP ")
	_ = binary.Write(&body, binary.LittleEndian, uint32(len(xmpBytes)))
	body.Write(xmpBytes)
	if len(xmpBytes)%2 == 1 {
		body.WriteByte(0)
	}

	var riff bytes.Buffer
	riff.WriteString("RIFF")
	_ = binary.Write(&riff, binary.LittleEndian, uint32(body.Len()))
	riff.Write(body.Bytes())

	extra := map[string]any{}
	parseWebPXMP(riff.Bytes(), extra)
	assert.Equal(t, "© 2026 WebP XMP", extra["copyright"])
}

func TestExtractTIFFXMPCopyright(t *testing.T) {
	xmpBytes := []byte(`<rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns:dc="http://purl.org/dc/elements/1.1/">
  <rdf:Description dc:rights="© 2026 TIFF XMP" />
</rdf:RDF>`)

	// Header(8) + numEntries(2) + entry(12) + nextIFD(4) = 26
	xmpOffset := uint32(26)
	var tiff bytes.Buffer
	tiff.WriteString("II")
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(42))
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(8))
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(1))
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(0x02bc)) // XMLPacket
	_ = binary.Write(&tiff, binary.LittleEndian, uint16(1))      // BYTE
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(len(xmpBytes)))
	_ = binary.Write(&tiff, binary.LittleEndian, xmpOffset)
	_ = binary.Write(&tiff, binary.LittleEndian, uint32(0))
	tiff.Write(xmpBytes)

	info := &model.FileInfo{}
	extra := map[string]any{}
	parseTIFFEXIF(tiff.Bytes(), info, extra)
	assert.Equal(t, "© 2026 TIFF XMP", extra["copyright"])
}

func TestExtractPDFXMPCopyright(t *testing.T) {
	pdf := `%PDF-1.7
1 0 obj << /Type /Catalog >> endobj
2 0 obj << /Type /Metadata /Subtype /XML >> stream
<?xpacket begin="" id="W5M0MpCehiHzreSzNTczkc9d"?>
<x:xmpmeta xmlns:x="adobe:ns:meta/">
  <rdf:RDF xmlns:rdf="http://www.w3.org/1999/02/22-rdf-syntax-ns#" xmlns:dc="http://purl.org/dc/elements/1.1/">
    <rdf:Description>
      <dc:rights>
        <rdf:Alt>
          <rdf:li xml:lang="x-default">© 2026 PDF XMP</rdf:li>
        </rdf:Alt>
      </dc:rights>
    </rdf:Description>
  </rdf:RDF>
</x:xmpmeta>
<?xpacket end="w"?>
endstream endobj
%%EOF`

	info := &model.FileInfo{Name: "doc.pdf"}
	rr := &countingRangeReader{data: []byte(pdf)}
	ExtractFromRangeReader(context.Background(), rr, int64(len(pdf)), info)

	var extra map[string]any
	require.NoError(t, json.Unmarshal([]byte(info.ExtraJSON), &extra))
	assert.Equal(t, "© 2026 PDF XMP", extra["copyright"])
}
