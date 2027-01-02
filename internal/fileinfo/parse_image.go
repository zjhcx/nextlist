package fileinfo

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"strconv"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

func parseImage(r *RangeChunkReader, ext string, info *model.FileInfo, extra map[string]any) {
	if _, err := r.Seek(0, 0); err == nil {
		if cfg, format, err := image.DecodeConfig(r); err == nil {
			info.Width = cfg.Width
			info.Height = cfg.Height
			if format != "" {
				info.Container = strings.ToUpper(format)
				if info.MimeType == "" || info.MimeType == "application/octet-stream" {
					info.MimeType = "image/" + strings.ToLower(format)
				}
			}
		}
	}

	// Read a bounded header slice for container metadata (EXIF / XMP / PNG text chunks).
	headLen := min(r.Size(), 256*1024)
	head, err := r.ReadSlice(0, headLen)
	if err != nil || len(head) < 8 {
		return
	}

	switch {
	case bytes.HasPrefix(head, []byte{0xff, 0xd8}):
		parseJPEGMetadata(head, info, extra)
	case bytes.HasPrefix(head, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		parsePNGTextChunks(head, info, extra)
	case bytes.HasPrefix(head, []byte{'I', 'I', 0x2a, 0x00}) || bytes.HasPrefix(head, []byte{'M', 'M', 0x00, 0x2a}):
		parseTIFFEXIF(head, info, extra)
	case len(head) >= 12 && string(head[0:4]) == "RIFF" && string(head[8:12]) == "WEBP":
		parseWebPXMP(head, extra)
	}
}

var (
	jpegExifHeader = []byte("Exif\x00\x00")
	jpegXMPHeader  = []byte("http://ns.adobe.com/xap/1.0/\x00")
)

func parseJPEGMetadata(data []byte, info *model.FileInfo, extra map[string]any) {
	exifParsed := false
	xmpParsed := false
	iptcParsed := false
	i := 2
	for i+4 <= len(data) {
		if data[i] != 0xff {
			i++
			continue
		}
		marker := data[i+1]
		if marker == 0xd9 || marker == 0xda {
			break
		}
		if marker == 0xd8 || marker == 0x01 || (marker >= 0xd0 && marker <= 0xd7) {
			i += 2
			continue
		}
		segLen := int(binary.BigEndian.Uint16(data[i+2 : i+4]))
		if segLen < 2 || i+2+segLen > len(data) {
			break
		}
		payload := data[i+4 : i+2+segLen]
		if marker == 0xe1 && segLen > 8 {
			if !exifParsed && bytes.HasPrefix(payload, jpegExifHeader) {
				parseTIFFEXIF(payload[len(jpegExifHeader):], info, extra)
				exifParsed = true
			} else if !xmpParsed && bytes.HasPrefix(payload, jpegXMPHeader) {
				parseXMP(payload[len(jpegXMPHeader):], extra)
				xmpParsed = true
			}
		} else if marker == 0xed && segLen > len(photoshopHeader)+2 && !iptcParsed {
			parsePhotoshopIPTC(payload, extra)
			iptcParsed = true
		}
		if exifParsed && xmpParsed && iptcParsed {
			return
		}
		i += 2 + segLen
	}
}

var webpXMPChunkID = []byte("XMP ")

func parseWebPXMP(data []byte, extra map[string]any) {
	pos := 12
	for pos+8 <= len(data) {
		size := int(binary.LittleEndian.Uint32(data[pos+4 : pos+8]))
		if size < 0 || pos+8+size > len(data) {
			break
		}
		if bytes.Equal(data[pos:pos+4], webpXMPChunkID) {
			parseXMP(data[pos+8:pos+8+size], extra)
			return
		}
		pos += 8 + size + (size & 1)
	}
}

func parseTIFFEXIF(tiff []byte, info *model.FileInfo, extra map[string]any) {
	if len(tiff) < 8 {
		return
	}
	var bo binary.ByteOrder
	switch {
	case tiff[0] == 'I' && tiff[1] == 'I':
		bo = binary.LittleEndian
	case tiff[0] == 'M' && tiff[1] == 'M':
		bo = binary.BigEndian
	default:
		return
	}
	if bo.Uint16(tiff[2:4]) != 42 {
		return
	}
	ifdOff := int(bo.Uint32(tiff[4:8]))
	parseIFD(tiff, bo, ifdOff, info, extra, 0)
}

func parseIFD(tiff []byte, bo binary.ByteOrder, offset int, info *model.FileInfo, extra map[string]any, depth int) {
	if depth > 2 || offset < 0 || offset+2 > len(tiff) {
		return
	}
	numEntries := int(bo.Uint16(tiff[offset : offset+2]))
	if numEntries <= 0 || numEntries > 256 {
		return
	}
	pos := offset + 2
	for i := 0; i < numEntries; i++ {
		if pos+12 > len(tiff) {
			break
		}
		tag := bo.Uint16(tiff[pos : pos+2])
		typ := bo.Uint16(tiff[pos+2 : pos+4])
		count := bo.Uint32(tiff[pos+4 : pos+8])
		valBytes := tiff[pos+8 : pos+12]
		pos += 12

		switch tag {
		case 0x010e: // ImageDescription
			if s := readTIFFASCII(tiff, bo, typ, count, valBytes); s != "" && info.Description == "" {
				info.Description = s
			}
		case 0x010f: // Make
			if s := readTIFFASCII(tiff, bo, typ, count, valBytes); s != "" {
				extra["camera_make"] = s
			}
		case 0x0110: // Model
			if s := readTIFFASCII(tiff, bo, typ, count, valBytes); s != "" {
				extra["camera_model"] = s
			}
		case 0x0112: // Orientation
			if typ == 3 && count == 1 {
				extra["orientation"] = int(bo.Uint16(valBytes[:2]))
			}
		case 0x0131: // Software
			if s := readTIFFASCII(tiff, bo, typ, count, valBytes); s != "" {
				extra["software"] = s
			}
		case 0x0132: // DateTime (modified)
			if s := readTIFFASCII(tiff, bo, typ, count, valBytes); s != "" {
				if ts := parseEXIFTime(s); ts > 0 && info.DocModifiedAt == 0 {
					info.DocModifiedAt = ts
				}
			}
		case 0x013b: // Artist / Author
			if s := readTIFFASCII(tiff, bo, typ, count, valBytes); s != "" && info.Author == "" {
				info.Author = s
			}
		case 0x02bc: // XMLPacket (XMP)
			if (typ == 1 || typ == 7) && count > 0 && count <= xmpMaxBytes {
				if count <= 4 {
					parseXMP(valBytes[:count], extra)
				} else {
					off := int(bo.Uint32(valBytes))
					if off >= 0 && off+int(count) <= len(tiff) {
						parseXMP(tiff[off:off+int(count)], extra)
					}
				}
			}
		case 0x8298: // Copyright
			if s := readTIFFASCII(tiff, bo, typ, count, valBytes); s != "" {
				extra["copyright"] = s
			}
		case 0x83bb: // IPTC-NAA
			if (typ == 1 || typ == 4 || typ == 7) && count > 0 {
				byteCount := int(count)
				if typ == 4 {
					byteCount = int(count) * 4
				}
				if byteCount > 0 && byteCount <= xmpMaxBytes {
					if byteCount <= 4 {
						parseIPTC(valBytes[:byteCount], extra)
					} else {
						off := int(bo.Uint32(valBytes))
						if off >= 0 && off+byteCount <= len(tiff) {
							parseIPTC(tiff[off:off+byteCount], extra)
						}
					}
				}
			}
		case 0x8769: // ExifIFD pointer
			subOff := int(bo.Uint32(valBytes))
			parseIFD(tiff, bo, subOff, info, extra, depth+1)
		case 0x9003: // DateTimeOriginal
			if s := readTIFFASCII(tiff, bo, typ, count, valBytes); s != "" {
				if ts := parseEXIFTime(s); ts > 0 {
					info.DocCreatedAt = ts
				}
			}
		case 0x9004: // DateTimeDigitized / CreateDate
			if s := readTIFFASCII(tiff, bo, typ, count, valBytes); s != "" {
				if ts := parseEXIFTime(s); ts > 0 && info.DocCreatedAt == 0 {
					info.DocCreatedAt = ts
				}
			}
		case 0x8827: // ISOSpeedRatings
			if typ == 3 && count >= 1 {
				extra["iso"] = int(bo.Uint16(valBytes[:2]))
			}
		case 0x829a: // ExposureTime (rational)
			if num, den, ok := readTIFFRational(tiff, bo, typ, count, valBytes); ok && den > 0 {
				if num < den && num > 0 {
					extra["exposure_time"] = fmt.Sprintf("1/%d s", den/num)
				} else {
					extra["exposure_time"] = fmt.Sprintf("%.3f s", float64(num)/float64(den))
				}
			}
		case 0x829d: // FNumber (rational)
			if num, den, ok := readTIFFRational(tiff, bo, typ, count, valBytes); ok && den > 0 {
				extra["f_number"] = fmt.Sprintf("f/%.1f", float64(num)/float64(den))
			}
		case 0x920a: // FocalLength (rational)
			if num, den, ok := readTIFFRational(tiff, bo, typ, count, valBytes); ok && den > 0 {
				extra["focal_length"] = fmt.Sprintf("%.1f mm", float64(num)/float64(den))
			}
		case 0xa002: // PixelXDimension
			if info.Width == 0 {
				info.Width = readTIFFInt(bo, typ, valBytes)
			}
		case 0xa003: // PixelYDimension
			if info.Height == 0 {
				info.Height = readTIFFInt(bo, typ, valBytes)
			}
		}
	}
}

func readTIFFASCII(tiff []byte, bo binary.ByteOrder, typ uint16, count uint32, valBytes []byte) string {
	if typ != 2 || count == 0 || count > 4096 {
		return ""
	}
	var raw []byte
	if count <= 4 {
		raw = valBytes[:count]
	} else {
		off := int(bo.Uint32(valBytes))
		if off < 0 || off+int(count) > len(tiff) {
			return ""
		}
		raw = tiff[off : off+int(count)]
	}
	raw = bytes.TrimRight(raw, "\x00")
	return strings.TrimSpace(string(raw))
}

func readTIFFRational(tiff []byte, bo binary.ByteOrder, typ uint16, count uint32, valBytes []byte) (uint32, uint32, bool) {
	if typ != 5 || count < 1 {
		return 0, 0, false
	}
	off := int(bo.Uint32(valBytes))
	if off < 0 || off+8 > len(tiff) {
		return 0, 0, false
	}
	return bo.Uint32(tiff[off : off+4]), bo.Uint32(tiff[off+4 : off+8]), true
}

func readTIFFInt(bo binary.ByteOrder, typ uint16, valBytes []byte) int {
	switch typ {
	case 3:
		return int(bo.Uint16(valBytes[:2]))
	case 4:
		return int(bo.Uint32(valBytes[:4]))
	default:
		return 0
	}
}

func parseEXIFTime(raw string) int64 {
	raw = strings.TrimSpace(raw)
	if len(raw) < 19 || strings.HasPrefix(raw, "0000") {
		return 0
	}
	if t, err := time.Parse("2006:01:02 15:04:05", raw[:19]); err == nil {
		return t.UnixNano()
	}
	return parseISOTime(raw)
}

func parsePNGTextChunks(data []byte, info *model.FileInfo, extra map[string]any) {
	pos := 8
	for pos+12 <= len(data) {
		length := int(binary.BigEndian.Uint32(data[pos : pos+4]))
		chunkType := string(data[pos+4 : pos+8])
		pos += 8
		if length < 0 || pos+length+4 > len(data) {
			break
		}
		payload := data[pos : pos+length]
		pos += length + 4

		if chunkType == "IEND" {
			break
		}
		if chunkType == "IDAT" {
			continue
		}
		if chunkType == "tEXt" || chunkType == "iTXt" {
			nul := bytes.IndexByte(payload, 0)
			if nul <= 0 {
				continue
			}
			key := strings.TrimSpace(string(payload[:nul]))
			valRaw := payload[nul+1:]
			if chunkType == "iTXt" {
				// Skip compression flag (1), method (1), language\0, translated\0
				if len(valRaw) < 2 || valRaw[0] != 0 {
					continue
				}
				valRaw = valRaw[2:]
				if idx := bytes.IndexByte(valRaw, 0); idx >= 0 {
					valRaw = valRaw[idx+1:]
				}
				if idx := bytes.IndexByte(valRaw, 0); idx >= 0 {
					valRaw = valRaw[idx+1:]
				}
				if strings.EqualFold(key, "XML:com.adobe.xmp") {
					parseXMP(valRaw, extra)
					continue
				}
			}
			val := strings.TrimSpace(string(valRaw))
			if val == "" {
				continue
			}
			switch strings.ToLower(key) {
			case "title":
				if info.Title == "" {
					info.Title = val
				}
			case "author":
				if info.Author == "" {
					info.Author = val
				}
			case "description", "comment":
				if info.Description == "" {
					info.Description = val
				}
			case "creation time":
				if ts := parseISOTime(val); ts > 0 && info.DocCreatedAt == 0 {
					info.DocCreatedAt = ts
				}
			case "software":
				extra["software"] = val
			case "copyright":
				extra["copyright"] = val
			default:
				if len(val) <= 256 {
					extra["png_"+strings.ToLower(key)] = val
				}
			}
		} else if chunkType == "pHYs" && length == 9 {
			ppuX := binary.BigEndian.Uint32(payload[0:4])
			ppuY := binary.BigEndian.Uint32(payload[4:8])
			if payload[8] == 1 && ppuX > 0 && ppuY > 0 {
				extra["dpi_x"] = strconv.Itoa(int(float64(ppuX)*0.0254 + 0.5))
				extra["dpi_y"] = strconv.Itoa(int(float64(ppuY)*0.0254 + 0.5))
			}
		}
	}
}
