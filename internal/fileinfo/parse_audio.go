package fileinfo

import (
	"bytes"
	"encoding/binary"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/dhowden/tag"
)

func parseAudio(r *RangeChunkReader, ext string, info *model.FileInfo, extra map[string]any) {
	// Extract tags via github.com/dhowden/tag directly over RangeChunkReader.
	// Skip WAV since dhowden/tag does not support RIFF/WAVE and would waste reads/allocs.
	if ext != ".wav" && ext != ".wave" {
		if _, err := r.Seek(0, 0); err == nil {
			if m, err := tag.ReadFrom(r); err == nil && m != nil {
				if t := strings.TrimSpace(m.Title()); t != "" {
					info.Title = t
				}
				if a := strings.TrimSpace(m.Artist()); a != "" {
					info.Author = a
				}
				if al := strings.TrimSpace(m.Album()); al != "" {
					info.Album = al
				}
				if g := strings.TrimSpace(m.Genre()); g != "" {
					info.Genre = g
				}
				if y := m.Year(); y > 0 {
					info.Year = y
				}
				if tr, total := m.Track(); tr > 0 {
					info.Track = tr
					if total > 0 {
						extra["track_total"] = total
					}
				}
				if c := strings.TrimSpace(m.Comment()); c != "" {
					info.Description = c
				}
				if comp := strings.TrimSpace(m.Composer()); comp != "" {
					extra["composer"] = comp
				}
				if aa := strings.TrimSpace(m.AlbumArtist()); aa != "" {
					extra["album_artist"] = aa
				}
				if f := m.Format(); f != "" {
					extra["tag_format"] = string(f)
				}
				if raw := m.Raw(); raw != nil {
					for _, key := range []string{"TCOP", "TCR"} {
						if s, ok := raw[key].(string); ok {
							setCopyrightIfEmpty(extra, s)
							if _, exists := extra["copyright"]; exists {
								break
							}
						}
					}
				}
			}
		}
	}

	// Next extract technical audio properties (duration, sample rate, channels, bitrate, codec).
	switch ext {
	case ".mp3":
		parseMP3Info(r, info, extra)
	case ".flac":
		parseFLACInfo(r, info)
	case ".wav", ".wave":
		parseWAVInfo(r, info)
	case ".ogg", ".oga", ".opus":
		parseOGGInfo(r, info)
	case ".m4a", ".m4b", ".aac", ".alac":
		parseMP4(r, info, extra)
	default:
		// Sniff container from first bytes.
		if head, err := r.ReadSlice(0, min(r.Size(), 16)); err == nil {
			switch {
			case bytes.HasPrefix(head, []byte("fLaC")):
				parseFLACInfo(r, info)
			case bytes.HasPrefix(head, []byte("RIFF")):
				parseWAVInfo(r, info)
			case bytes.HasPrefix(head, []byte("OggS")):
				parseOGGInfo(r, info)
			case len(head) >= 8 && bytes.Equal(head[4:8], []byte("ftyp")):
				parseMP4(r, info, extra)
			case bytes.HasPrefix(head, []byte("ID3")) || (len(head) >= 2 && head[0] == 0xff && (head[1]&0xe0) == 0xe0):
				parseMP3Info(r, info, extra)
			}
		}
	}
}

func parseFLACInfo(r *RangeChunkReader, info *model.FileInfo) {
	head, err := r.ReadSlice(0, min(r.Size(), 64))
	if err != nil || len(head) < 42 || !bytes.HasPrefix(head, []byte("fLaC")) {
		return
	}
	info.Container = "FLAC"
	info.Codec = "FLAC"
	// Block header: byte 4 (last-flag + type=0 for STREAMINFO), bytes 5..7 length (34).
	blockType := head[4] & 0x7f
	blockLen := int(head[5])<<16 | int(head[6])<<8 | int(head[7])
	if blockType != 0 || blockLen < 34 || 8+34 > len(head) {
		return
	}
	si := head[8 : 8+34]
	// Bytes 10..17 contain sample rate (20 bits), channels-1 (3 bits), bps-1 (5 bits), total samples (36 bits).
	sampleRate := int(si[10])<<12 | int(si[11])<<4 | int(si[12]>>4)
	channels := int((si[12]>>1)&0x07) + 1
	totalSamples := int64(si[13]&0x0f)<<32 |
		int64(si[14])<<24 |
		int64(si[15])<<16 |
		int64(si[16])<<8 |
		int64(si[17])

	info.SampleRate = sampleRate
	info.Channels = channels
	if sampleRate > 0 && totalSamples > 0 {
		info.DurationMs = (totalSamples * 1000) / int64(sampleRate)
		if info.DurationMs > 0 {
			info.Bitrate = int((r.Size() * 8 * 1000) / info.DurationMs)
		}
	}
}

func parseWAVInfo(r *RangeChunkReader, info *model.FileInfo) {
	head, err := r.ReadSlice(0, min(r.Size(), 64*1024))
	if err != nil || len(head) < 44 || !bytes.HasPrefix(head, []byte("RIFF")) || !bytes.Equal(head[8:12], []byte("WAVE")) {
		return
	}
	info.Container = "WAV"
	info.Codec = "PCM"
	pos := 12
	var byteRate int
	var dataSize int64
	for pos+8 <= len(head) {
		id := string(head[pos : pos+4])
		size := int64(binary.LittleEndian.Uint32(head[pos+4 : pos+8]))
		pos += 8
		if id == "fmt " && size >= 16 && pos+16 <= len(head) {
			info.Channels = int(binary.LittleEndian.Uint16(head[pos+2 : pos+4]))
			info.SampleRate = int(binary.LittleEndian.Uint32(head[pos+4 : pos+8]))
			byteRate = int(binary.LittleEndian.Uint32(head[pos+8 : pos+12]))
			info.Bitrate = byteRate * 8
		} else if id == "data" {
			dataSize = size
			break
		}
		if size%2 == 1 {
			size++
		}
		pos += int(size)
	}
	if byteRate > 0 && dataSize > 0 {
		info.DurationMs = (dataSize * 1000) / int64(byteRate)
	}
}

var mpeg1L3Bitrates = [16]int{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 0}
var mpeg2L3Bitrates = [16]int{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160, 0}
var mpeg1SampleRates = [4]int{44100, 48000, 32000, 0}
var mpeg2SampleRates = [4]int{22050, 24000, 16000, 0}
var mpeg25SampleRates = [4]int{11025, 12000, 8000, 0}

func parseMP3Info(r *RangeChunkReader, info *model.FileInfo, extra map[string]any) {
	info.Container = "MP3"
	info.Codec = "MP3"

	var startOff int64
	if head, err := r.ReadSlice(0, min(r.Size(), 10)); err == nil && len(head) == 10 && bytes.HasPrefix(head, []byte("ID3")) {
		tagSize := int64(head[6]&0x7f)<<21 | int64(head[7]&0x7f)<<14 | int64(head[8]&0x7f)<<7 | int64(head[9]&0x7f)
		startOff = 10 + tagSize
	}

	scanLen := min(r.Size()-startOff, 128*1024)
	if scanLen < 4 {
		return
	}
	data, err := r.ReadSlice(startOff, scanLen)
	if err != nil {
		return
	}

	for i := 0; i+4 <= len(data); i++ {
		if data[i] != 0xff || (data[i+1]&0xe0) != 0xe0 {
			continue
		}
		versionBits := (data[i+1] >> 3) & 0x03 // 3=MPEG1, 2=MPEG2, 0=MPEG2.5
		layerBits := (data[i+1] >> 1) & 0x03   // 1=Layer III
		bitrateIdx := (data[i+2] >> 4) & 0x0f
		srIdx := (data[i+2] >> 2) & 0x03
		chanMode := (data[i+3] >> 6) & 0x03

		if versionBits == 1 || layerBits != 1 || bitrateIdx == 0 || bitrateIdx == 15 || srIdx == 3 {
			continue
		}

		var bitrateKbps, sampleRate, samplesPerFrame int
		var sideInfo int
		if versionBits == 3 {
			bitrateKbps = mpeg1L3Bitrates[bitrateIdx]
			sampleRate = mpeg1SampleRates[srIdx]
			samplesPerFrame = 1152
			if chanMode == 3 {
				sideInfo = 17
			} else {
				sideInfo = 32
			}
		} else {
			bitrateKbps = mpeg2L3Bitrates[bitrateIdx]
			if versionBits == 2 {
				sampleRate = mpeg2SampleRates[srIdx]
			} else {
				sampleRate = mpeg25SampleRates[srIdx]
			}
			samplesPerFrame = 576
			if chanMode == 3 {
				sideInfo = 9
			} else {
				sideInfo = 17
			}
		}
		if bitrateKbps <= 0 || sampleRate <= 0 {
			continue
		}

		info.SampleRate = sampleRate
		info.Bitrate = bitrateKbps * 1000
		if chanMode == 3 {
			info.Channels = 1
		} else {
			info.Channels = 2
		}

		// Check Xing/Info header for exact VBR frame count.
		xingOff := i + 4 + sideInfo
		if xingOff+12 <= len(data) && (bytes.Equal(data[xingOff:xingOff+4], []byte("Xing")) || bytes.Equal(data[xingOff:xingOff+4], []byte("Info"))) {
			flags := binary.BigEndian.Uint32(data[xingOff+4 : xingOff+8])
			if (flags&0x01) != 0 && xingOff+12 <= len(data) {
				frames := int64(binary.BigEndian.Uint32(data[xingOff+8 : xingOff+12]))
				if frames > 0 {
					info.DurationMs = (frames * int64(samplesPerFrame) * 1000) / int64(sampleRate)
					audioBytes := r.Size() - startOff
					if info.DurationMs > 0 && audioBytes > 0 {
						info.Bitrate = int((audioBytes * 8 * 1000) / info.DurationMs)
					}
					extra["vbr"] = bytes.Equal(data[xingOff:xingOff+4], []byte("Xing"))
					return
				}
			}
		}

		// Fallback: estimate CBR duration from remaining audio byte size.
		audioBytes := r.Size() - (startOff + int64(i))
		if audioBytes > 0 {
			info.DurationMs = (audioBytes * 8) / int64(bitrateKbps)
		}
		return
	}
}

func parseOGGInfo(r *RangeChunkReader, info *model.FileInfo) {
	info.Container = "OGG"
	head, err := r.ReadSlice(0, min(r.Size(), 64*1024))
	if err != nil || len(head) < 28 || !bytes.HasPrefix(head, []byte("OggS")) {
		return
	}

	pageSegs := int(head[26])
	payloadOff := 27 + pageSegs
	if payloadOff+8 > len(head) {
		return
	}
	payload := head[payloadOff:]
	var sampleRate int
	if bytes.HasPrefix(payload, []byte("\x01vorbis")) && len(payload) >= 16 {
		info.Codec = "Vorbis"
		info.Channels = int(payload[11])
		sampleRate = int(binary.LittleEndian.Uint32(payload[12:16]))
	} else if bytes.HasPrefix(payload, []byte("OpusHead")) && len(payload) >= 16 {
		info.Codec = "Opus"
		info.Channels = int(payload[9])
		sampleRate = 48000 // Opus granule position is always at 48 kHz
	}
	info.SampleRate = sampleRate

	// Seek to tail to read the last OggS page's granule position for exact duration.
	tailLen := min(r.Size(), 64*1024)
	tailStart := max(int64(0), r.Size()-tailLen)
	tail, err := r.ReadSlice(tailStart, tailLen)
	if err != nil {
		return
	}
	idx := bytes.LastIndex(tail, []byte("OggS"))
	if idx >= 0 && idx+14 <= len(tail) && sampleRate > 0 {
		granule := int64(binary.LittleEndian.Uint64(tail[idx+6 : idx+14]))
		if granule > 0 {
			info.DurationMs = (granule * 1000) / int64(sampleRate)
			if info.DurationMs > 0 {
				info.Bitrate = int((r.Size() * 8 * 1000) / info.DurationMs)
			}
		}
	}
}
