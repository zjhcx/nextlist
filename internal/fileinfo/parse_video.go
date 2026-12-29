package fileinfo

import (
	"bytes"
	"encoding/binary"
	"math"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

func parseVideo(r *RangeChunkReader, ext string, info *model.FileInfo, extra map[string]any) {
	switch ext {
	case ".mp4", ".m4v", ".mov", ".3gp", ".3g2", ".f4v":
		parseMP4(r, info, extra)
	case ".mkv", ".webm", ".mka":
		parseMKV(r, info, extra)
	case ".avi":
		parseAVI(r, info, extra)
	case ".flv":
		parseFLV(r, info, extra)
	default:
		head, err := r.ReadSlice(0, min(r.Size(), 16))
		if err != nil {
			return
		}
		switch {
		case len(head) >= 8 && bytes.Equal(head[4:8], []byte("ftyp")):
			parseMP4(r, info, extra)
		case bytes.HasPrefix(head, []byte{0x1a, 0x45, 0xdf, 0xa3}):
			parseMKV(r, info, extra)
		case bytes.HasPrefix(head, []byte("RIFF")) && len(head) >= 12 && bytes.Equal(head[8:12], []byte("AVI ")):
			parseAVI(r, info, extra)
		case bytes.HasPrefix(head, []byte("FLV")):
			parseFLV(r, info, extra)
		}
	}
}

// ---------- MP4 / MOV / M4A (ISOBMFF) ----------

var mp4Epoch = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)

func parseMP4(r *RangeChunkReader, info *model.FileInfo, extra map[string]any) {
	var offset int64
	size := r.Size()
	for offset+8 <= size {
		hdr, err := r.ReadSlice(offset, min(int64(16), size-offset))
		if err != nil || len(hdr) < 8 {
			break
		}
		boxSize := int64(binary.BigEndian.Uint32(hdr[0:4]))
		boxType := string(hdr[4:8])
		hdrLen := int64(8)
		if boxSize == 1 && len(hdr) >= 16 {
			boxSize = int64(binary.BigEndian.Uint64(hdr[8:16]))
			hdrLen = 16
		} else if boxSize == 0 {
			boxSize = size - offset
		}
		if boxSize < hdrLen || offset+boxSize > size {
			break
		}

		switch boxType {
		case "ftyp":
			data, err := r.ReadSlice(offset+hdrLen, min(boxSize-hdrLen, 64))
			if err == nil && len(data) >= 4 {
				info.Container = strings.TrimSpace(string(data[:4]))
			}
		case "moov":
			// Only read moov if within a safe cap (4 MiB).
			moovLen := boxSize - hdrLen
			if moovLen > 0 && moovLen <= 4*1024*1024 {
				moov, err := r.ReadSlice(offset+hdrLen, moovLen)
				if err == nil {
					parseMP4Moov(moov, info, extra)
				}
			}
			if info.DurationMs > 0 && info.Bitrate == 0 {
				info.Bitrate = int((size * 8 * 1000) / info.DurationMs)
			}
			return
		}
		offset += boxSize
	}
}

func walkMP4Boxes(data []byte, fn func(typ string, payload []byte)) {
	var pos int
	for pos+8 <= len(data) {
		boxSize := int(binary.BigEndian.Uint32(data[pos : pos+4]))
		boxType := string(data[pos+4 : pos+8])
		hdrLen := 8
		if boxSize == 1 && pos+16 <= len(data) {
			boxSize = int(binary.BigEndian.Uint64(data[pos+8 : pos+16]))
			hdrLen = 16
		} else if boxSize == 0 {
			boxSize = len(data) - pos
		}
		if boxSize < hdrLen || pos+boxSize > len(data) {
			break
		}
		fn(boxType, data[pos+hdrLen:pos+boxSize])
		pos += boxSize
	}
}

func parseMP4Moov(moov []byte, info *model.FileInfo, extra map[string]any) {
	walkMP4Boxes(moov, func(typ string, payload []byte) {
		switch typ {
		case "mvhd":
			parseMP4Mvhd(payload, info)
		case "trak":
			parseMP4Trak(payload, info, extra)
		case "udta":
			walkMP4Boxes(payload, func(t string, p []byte) {
				if t == "meta" && len(p) > 4 {
					// meta is a FullBox (4-byte version+flags)
					walkMP4Boxes(p[4:], func(mt string, mp []byte) {
						if mt == "ilst" {
							parseMP4Ilst(mp, info)
						}
					})
				}
			})
		}
	})
}

func parseMP4Mvhd(p []byte, info *model.FileInfo) {
	if len(p) < 20 {
		return
	}
	version := p[0]
	var created, modified uint64
	var timescale uint32
	var duration uint64
	if version == 0 && len(p) >= 20 {
		created = uint64(binary.BigEndian.Uint32(p[4:8]))
		modified = uint64(binary.BigEndian.Uint32(p[8:12]))
		timescale = binary.BigEndian.Uint32(p[12:16])
		duration = uint64(binary.BigEndian.Uint32(p[16:20]))
	} else if version == 1 && len(p) >= 32 {
		created = binary.BigEndian.Uint64(p[4:12])
		modified = binary.BigEndian.Uint64(p[12:20])
		timescale = binary.BigEndian.Uint32(p[20:24])
		duration = binary.BigEndian.Uint64(p[24:32])
	}
	if timescale > 0 && duration > 0 {
		info.DurationMs = int64((duration * 1000) / uint64(timescale))
	}
	if created > 0 {
		t := mp4Epoch.Add(time.Duration(created) * time.Second)
		if t.Year() >= 1970 && t.Year() <= 2100 {
			info.DocCreatedAt = t.UnixNano()
		}
	}
	if modified > 0 {
		t := mp4Epoch.Add(time.Duration(modified) * time.Second)
		if t.Year() >= 1970 && t.Year() <= 2100 {
			info.DocModifiedAt = t.UnixNano()
		}
	}
}

func parseMP4Trak(trak []byte, info *model.FileInfo, extra map[string]any) {
	var tkWidth, tkHeight int
	var handler string
	var mdTimescale uint32
	var mdDuration uint64
	var codec string
	var sampleRate, channels int
	var sampleCount uint64

	walkMP4Boxes(trak, func(typ string, p []byte) {
		switch typ {
		case "tkhd":
			if len(p) >= 84 && p[0] == 0 {
				tkWidth = int(binary.BigEndian.Uint32(p[76:80]) >> 16)
				tkHeight = int(binary.BigEndian.Uint32(p[80:84]) >> 16)
			} else if len(p) >= 96 && p[0] == 1 {
				tkWidth = int(binary.BigEndian.Uint32(p[88:92]) >> 16)
				tkHeight = int(binary.BigEndian.Uint32(p[92:96]) >> 16)
			}
		case "mdia":
			walkMP4Boxes(p, func(mt string, mp []byte) {
				switch mt {
				case "mdhd":
					if len(mp) >= 20 && mp[0] == 0 {
						mdTimescale = binary.BigEndian.Uint32(mp[12:16])
						mdDuration = uint64(binary.BigEndian.Uint32(mp[16:20]))
					} else if len(mp) >= 32 && mp[0] == 1 {
						mdTimescale = binary.BigEndian.Uint32(mp[20:24])
						mdDuration = binary.BigEndian.Uint64(mp[24:32])
					}
				case "hdlr":
					if len(mp) >= 12 {
						handler = string(mp[8:12])
					}
				case "minf":
					walkMP4Boxes(mp, func(st string, sp []byte) {
						if st != "stbl" {
							return
						}
						walkMP4Boxes(sp, func(bt string, bp []byte) {
							switch bt {
							case "stsd":
								if len(bp) >= 16 {
									codec = strings.TrimSpace(string(bp[12:16]))
									if handler == "soun" && len(bp) >= 42 {
										channels = int(binary.BigEndian.Uint16(bp[32:34]))
										sampleRate = int(binary.BigEndian.Uint32(bp[38:42]) >> 16)
									}
								}
							case "stts":
								if len(bp) >= 8 {
									entries := int(binary.BigEndian.Uint32(bp[4:8]))
									for i := 0; i < entries && 8+i*8+8 <= len(bp); i++ {
										sampleCount += uint64(binary.BigEndian.Uint32(bp[8+i*8 : 12+i*8]))
									}
								}
							}
						})
					})
				}
			})
		}
	})

	if handler == "vide" {
		if tkWidth > 0 && tkHeight > 0 {
			info.Width = tkWidth
			info.Height = tkHeight
		}
		if codec != "" {
			info.Codec = normalizeCodecName(codec)
		}
		if mdTimescale > 0 && mdDuration > 0 && sampleCount > 0 {
			durSec := float64(mdDuration) / float64(mdTimescale)
			if durSec > 0 {
				info.FrameRate = roundFloat(float64(sampleCount)/durSec, 3)
			}
		}
	} else if handler == "soun" {
		if sampleRate > 0 && info.SampleRate == 0 {
			info.SampleRate = sampleRate
		}
		if channels > 0 && info.Channels == 0 {
			info.Channels = channels
		}
		if codec != "" {
			extra["audio_codec"] = normalizeCodecName(codec)
			if info.Codec == "" {
				info.Codec = normalizeCodecName(codec)
			}
		}
	}
}

func parseMP4Ilst(ilst []byte, info *model.FileInfo) {
	walkMP4Boxes(ilst, func(typ string, p []byte) {
		walkMP4Boxes(p, func(dt string, dp []byte) {
			if dt != "data" || len(dp) <= 8 {
				return
			}
			val := strings.TrimSpace(string(dp[8:]))
			if val == "" {
				return
			}
			switch typ {
			case "\xa9nam":
				if info.Title == "" {
					info.Title = val
				}
			case "\xa9ART":
				if info.Author == "" {
					info.Author = val
				}
			case "\xa9alb":
				if info.Album == "" {
					info.Album = val
				}
			case "\xa9gen":
				if info.Genre == "" {
					info.Genre = val
				}
			case "\xa9cmt", "desc":
				if info.Description == "" {
					info.Description = val
				}
			}
		})
	})
}

func normalizeCodecName(fourcc string) string {
	switch strings.ToLower(strings.TrimSpace(fourcc)) {
	case "avc1", "avc3":
		return "H.264"
	case "hvc1", "hev1":
		return "HEVC/H.265"
	case "av01":
		return "AV1"
	case "vp09":
		return "VP9"
	case "vp08":
		return "VP8"
	case "mp4v":
		return "MPEG-4"
	case "mp4a":
		return "AAC"
	case "alac":
		return "ALAC"
	case "flac":
		return "FLAC"
	case "opus":
		return "Opus"
	case "ac-3":
		return "AC-3"
	case "ec-3":
		return "E-AC-3"
	default:
		return strings.TrimSpace(fourcc)
	}
}

// ---------- MKV / WebM (EBML) ----------

func parseMKV(r *RangeChunkReader, info *model.FileInfo, extra map[string]any) {
	info.Container = "MKV/WebM"
	// Read only the header window (up to 512 KiB) where Segment Info & Tracks reside.
	data, err := r.ReadSlice(0, min(r.Size(), 512*1024))
	if err != nil || len(data) < 4 || !bytes.HasPrefix(data, []byte{0x1a, 0x45, 0xdf, 0xa3}) {
		return
	}
	var timecodeScale uint64 = 1000000 // default 1ms
	var durationFloat float64

	pos := 0
	for pos < len(data) {
		id, n1 := readEBMLID(data[pos:])
		if n1 == 0 {
			break
		}
		pos += n1
		sz, n2 := readEBMLSize(data[pos:])
		if n2 == 0 {
			break
		}
		pos += n2

		// Container elements: descend into them without skipping payload.
		if id == 0x18538067 || // Segment
			id == 0x1549a966 || // Info
			id == 0x1654ae6b || // Tracks
			id == 0xae || // TrackEntry
			id == 0xe0 || // Video
			id == 0xe1 || // Audio
			id == 0x1a45dfa3 { // EBML header
			continue
		}
		// Stop once we hit Cluster media data.
		if id == 0x1f43b675 {
			break
		}
		if sz == math.MaxUint64 || pos+int(sz) > len(data) {
			break
		}
		val := data[pos : pos+int(sz)]
		pos += int(sz)

		switch id {
		case 0x4282: // DocType
			dt := strings.TrimSpace(strings.TrimRight(string(val), "\x00"))
			if dt != "" {
				info.Container = strings.ToUpper(dt)
			}
		case 0x2ad7b1: // TimecodeScale
			timecodeScale = readEBMLUint(val)
		case 0x4489: // Duration (float32 or float64)
			if len(val) == 4 {
				durationFloat = float64(math.Float32frombits(binary.BigEndian.Uint32(val)))
			} else if len(val) == 8 {
				durationFloat = math.Float64frombits(binary.BigEndian.Uint64(val))
			}
		case 0x7ba9: // Title
			if t := strings.TrimSpace(string(val)); t != "" && info.Title == "" {
				info.Title = t
			}
		case 0x4461: // DateUTC (ns since 2001-01-01)
			if len(val) == 8 {
				ns := int64(binary.BigEndian.Uint64(val))
				t := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(ns))
				info.DocCreatedAt = t.UnixNano()
			}
		case 0x4d80: // MuxingApp
			extra["muxing_app"] = strings.TrimSpace(string(val))
		case 0x5741: // WritingApp
			extra["writing_app"] = strings.TrimSpace(string(val))
		case 0x86: // CodecID
			cid := strings.TrimSpace(string(val))
			if info.Codec == "" && cid != "" {
				info.Codec = cid
			}
		case 0xb0: // PixelWidth
			if w := int(readEBMLUint(val)); w > 0 && info.Width == 0 {
				info.Width = w
			}
		case 0xba: // PixelHeight
			if h := int(readEBMLUint(val)); h > 0 && info.Height == 0 {
				info.Height = h
			}
		case 0xb5: // SamplingFrequency
			if len(val) == 4 {
				info.SampleRate = int(math.Float32frombits(binary.BigEndian.Uint32(val)))
			} else if len(val) == 8 {
				info.SampleRate = int(math.Float64frombits(binary.BigEndian.Uint64(val)))
			}
		case 0x9f: // Channels
			if c := int(readEBMLUint(val)); c > 0 && info.Channels == 0 {
				info.Channels = c
			}
		}
	}

	if durationFloat > 0 && timecodeScale > 0 {
		info.DurationMs = int64((durationFloat * float64(timecodeScale)) / 1e6)
		if info.DurationMs > 0 {
			info.Bitrate = int((r.Size() * 8 * 1000) / info.DurationMs)
		}
	}
}

func readEBMLID(b []byte) (uint64, int) {
	if len(b) == 0 || b[0] == 0 {
		return 0, 0
	}
	mask := byte(0x80)
	length := 1
	for (b[0]&mask) == 0 && length <= 4 {
		mask >>= 1
		length++
	}
	if length > len(b) || length > 4 {
		return 0, 0
	}
	var v uint64
	for i := 0; i < length; i++ {
		v = (v << 8) | uint64(b[i])
	}
	return v, length
}

func readEBMLSize(b []byte) (uint64, int) {
	if len(b) == 0 || b[0] == 0 {
		return 0, 0
	}
	mask := byte(0x80)
	length := 1
	for (b[0]&mask) == 0 && length <= 8 {
		mask >>= 1
		length++
	}
	if length > len(b) || length > 8 {
		return 0, 0
	}
	v := uint64(b[0] & (mask - 1))
	allOnes := v == uint64(mask-1)
	for i := 1; i < length; i++ {
		v = (v << 8) | uint64(b[i])
		if b[i] != 0xff {
			allOnes = false
		}
	}
	if allOnes {
		return math.MaxUint64, length
	}
	return v, length
}

func readEBMLUint(b []byte) uint64 {
	var v uint64
	for _, x := range b {
		v = (v << 8) | uint64(x)
	}
	return v
}

// ---------- AVI (RIFF) ----------

func parseAVI(r *RangeChunkReader, info *model.FileInfo, extra map[string]any) {
	data, err := r.ReadSlice(0, min(r.Size(), 64*1024))
	if err != nil || len(data) < 64 || !bytes.HasPrefix(data, []byte("RIFF")) || !bytes.Equal(data[8:12], []byte("AVI ")) {
		return
	}
	info.Container = "AVI"
	pos := 12
	for pos+8 <= len(data) {
		id := string(data[pos : pos+4])
		sz := int(binary.LittleEndian.Uint32(data[pos+4 : pos+8]))
		pos += 8
		if id == "LIST" && pos+4 <= len(data) {
			pos += 4
			continue
		}
		if id == "avih" && sz >= 40 && pos+40 <= len(data) {
			usPerFrame := binary.LittleEndian.Uint32(data[pos : pos+4])
			totalFrames := binary.LittleEndian.Uint32(data[pos+16 : pos+20])
			w := int(binary.LittleEndian.Uint32(data[pos+32 : pos+36]))
			h := int(binary.LittleEndian.Uint32(data[pos+36 : pos+40]))
			if w > 0 && h > 0 {
				info.Width = w
				info.Height = h
			}
			if usPerFrame > 0 {
				info.FrameRate = roundFloat(1e6/float64(usPerFrame), 3)
				if totalFrames > 0 {
					info.DurationMs = (int64(totalFrames) * int64(usPerFrame)) / 1000
				}
			}
			if info.DurationMs > 0 {
				info.Bitrate = int((r.Size() * 8 * 1000) / info.DurationMs)
			}
		} else if id == "strh" && sz >= 8 && pos+8 <= len(data) {
			typ := string(data[pos : pos+4])
			handler := strings.TrimSpace(string(data[pos+4 : pos+8]))
			if typ == "vids" && handler != "" {
				info.Codec = normalizeCodecName(handler)
			}
		}
		if sz < 0 || pos+sz > len(data) {
			break
		}
		if sz%2 == 1 {
			sz++
		}
		pos += sz
	}
}

// ---------- FLV (AMF0 onMetaData) ----------

func parseFLV(r *RangeChunkReader, info *model.FileInfo, extra map[string]any) {
	data, err := r.ReadSlice(0, min(r.Size(), 64*1024))
	if err != nil || len(data) < 24 || !bytes.HasPrefix(data, []byte("FLV")) {
		return
	}
	info.Container = "FLV"
	hdrSize := int(binary.BigEndian.Uint32(data[5:9]))
	pos := hdrSize + 4 // skip PreviousTagSize0
	if pos+11 > len(data) {
		return
	}
	tagType := data[pos]
	dataSize := int(data[pos+1])<<16 | int(data[pos+2])<<8 | int(data[pos+3])
	pos += 11
	if tagType != 18 || pos+dataSize > len(data) {
		return
	}
	amf := data[pos : pos+dataSize]
	if idx := bytes.Index(amf, []byte("onMetaData")); idx >= 0 {
		amf = amf[idx+len("onMetaData"):]
		parseFLVAMF0Map(amf, info)
	}
}

func parseFLVAMF0Map(data []byte, info *model.FileInfo) {
	if len(data) < 5 {
		return
	}
	pos := 0
	typ := data[pos]
	pos++
	if typ == 8 { // ECMA array
		pos += 4
	} else if typ != 3 { // Object
		return
	}
	for pos+2 <= len(data) {
		keyLen := int(binary.BigEndian.Uint16(data[pos : pos+2]))
		pos += 2
		if keyLen == 0 {
			break
		}
		if pos+keyLen+1 > len(data) {
			break
		}
		key := string(data[pos : pos+keyLen])
		pos += keyLen
		valType := data[pos]
		pos++
		switch valType {
		case 0: // Number (float64)
			if pos+8 > len(data) {
				return
			}
			num := math.Float64frombits(binary.BigEndian.Uint64(data[pos : pos+8]))
			pos += 8
			switch key {
			case "duration":
				if num > 0 {
					info.DurationMs = int64(num * 1000)
				}
			case "width":
				if num > 0 {
					info.Width = int(num)
				}
			case "height":
				if num > 0 {
					info.Height = int(num)
				}
			case "framerate":
				if num > 0 {
					info.FrameRate = roundFloat(num, 3)
				}
			case "videodatarate":
				if num > 0 {
					info.Bitrate = int(num * 1000)
				}
			case "audiosamplerate":
				if num > 0 {
					info.SampleRate = int(num)
				}
			}
		case 1: // Boolean
			pos++
		case 2: // String
			if pos+2 > len(data) {
				return
			}
			sLen := int(binary.BigEndian.Uint16(data[pos : pos+2]))
			pos += 2
			if pos+sLen > len(data) {
				return
			}
			pos += sLen
		default:
			return
		}
	}
}
