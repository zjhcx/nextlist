package fileinfo

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

const binarySampleMaxBytes = 64 * 1024

func parseBinary(r *RangeChunkReader, info *model.FileInfo, extra map[string]any) {
	sampleLen := min(r.Size(), binarySampleMaxBytes)
	if sampleLen <= 0 {
		info.Description = "Empty file (0 bytes)"
		return
	}
	sample, err := r.ReadSlice(0, sampleLen)
	if err != nil || len(sample) == 0 {
		if err != nil {
			info.Status = model.FileInfoStatusPartial
			info.ErrorMsg = err.Error()
		}
		return
	}

	info.SampleSize = int64(len(sample))
	info.Entropy = roundFloat(shannonEntropy(sample), 4)

	headLen := min(len(sample), 32)
	info.HeaderHex = strings.ToUpper(hex.EncodeToString(sample[:headLen]))

	if info.MimeType == "" || info.MimeType == "application/octet-stream" {
		detected := http.DetectContentType(sample)
		if detected != "" {
			info.MimeType = detected
		}
	}

	magic, detail := detectBinaryMagic(sample)
	if magic != "" {
		extra["magic_format"] = magic
		info.Container = magic
	}
	for k, v := range detail {
		extra[k] = v
	}

	preview := asciiPreview(sample[:min(len(sample), 256)])
	if preview != "" {
		extra["ascii_preview"] = preview
	}

	if magic != "" {
		info.Description = fmt.Sprintf("%s (sampled %d bytes, entropy %.2f)", magic, info.SampleSize, info.Entropy)
	} else if isLikelyText(sample) {
		extra["encoding"] = "utf-8/ascii"
		info.Description = fmt.Sprintf("Text-like data (sampled %d bytes, entropy %.2f)", info.SampleSize, info.Entropy)
	} else {
		info.Description = fmt.Sprintf("Binary data (sampled %d bytes, entropy %.2f)", info.SampleSize, info.Entropy)
	}
}

func shannonEntropy(data []byte) float64 {
	if len(data) == 0 {
		return 0
	}
	var counts [256]uint32
	i := 0
	for ; i+3 < len(data); i += 4 {
		counts[data[i]]++
		counts[data[i+1]]++
		counts[data[i+2]]++
		counts[data[i+3]]++
	}
	for ; i < len(data); i++ {
		counts[data[i]]++
	}
	invN := 1.0 / float64(len(data))
	var entropy float64
	for _, c := range counts {
		if c == 0 {
			continue
		}
		p := float64(c) * invN
		entropy -= p * math.Log2(p)
	}
	return entropy
}

func roundFloat(v float64, places int) float64 {
	pow := math.Pow(10, float64(places))
	return math.Round(v*pow) / pow
}

func detectBinaryMagic(data []byte) (string, map[string]any) {
	detail := map[string]any{}
	switch {
	case len(data) >= 20 && bytes.HasPrefix(data, []byte{0x7f, 'E', 'L', 'F'}):
		class := "unknown"
		if data[4] == 1 {
			class = "32-bit"
		} else if data[4] == 2 {
			class = "64-bit"
		}
		endian := "little-endian"
		var bo binary.ByteOrder = binary.LittleEndian
		if data[5] == 2 {
			endian = "big-endian"
			bo = binary.BigEndian
		}
		machine := bo.Uint16(data[18:20])
		detail["elf_class"] = class
		detail["endianness"] = endian
		detail["architecture"] = elfMachineName(machine)
		return fmt.Sprintf("ELF %s (%s)", class, elfMachineName(machine)), detail

	case len(data) >= 64 && data[0] == 'M' && data[1] == 'Z':
		peOff := int(binary.LittleEndian.Uint32(data[60:64]))
		if peOff > 0 && peOff+6 <= len(data) && bytes.Equal(data[peOff:peOff+4], []byte{'P', 'E', 0, 0}) {
			machine := binary.LittleEndian.Uint16(data[peOff+4 : peOff+6])
			detail["architecture"] = peMachineName(machine)
			return fmt.Sprintf("PE Executable (%s)", peMachineName(machine)), detail
		}
		return "DOS/PE Executable", detail

	case len(data) >= 4 && (bytes.HasPrefix(data, []byte{0xfe, 0xed, 0xfa, 0xce}) ||
		bytes.HasPrefix(data, []byte{0xfe, 0xed, 0xfa, 0xcf}) ||
		bytes.HasPrefix(data, []byte{0xce, 0xfa, 0xed, 0xfe}) ||
		bytes.HasPrefix(data, []byte{0xcf, 0xfa, 0xed, 0xfe})):
		return "Mach-O Executable", detail

	case bytes.HasPrefix(data, []byte{0x00, 'a', 's', 'm'}):
		return "WebAssembly", detail
	case bytes.HasPrefix(data, []byte{'S', 'Q', 'L', 'i', 't', 'e', ' ', 'f', 'o', 'r', 'm', 'a', 't', ' ', '3', 0}):
		return "SQLite 3 Database", detail
	case bytes.HasPrefix(data, []byte{'P', 'K', 0x03, 0x04}), bytes.HasPrefix(data, []byte{'P', 'K', 0x05, 0x06}):
		return "ZIP Archive", detail
	case bytes.HasPrefix(data, []byte{0x1f, 0x8b}):
		return "GZIP Archive", detail
	case bytes.HasPrefix(data, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		return "Zstandard Archive", detail
	case bytes.HasPrefix(data, []byte{'7', 'z', 0xbc, 0xaf, 0x27, 0x1c}):
		return "7-Zip Archive", detail
	case bytes.HasPrefix(data, []byte{'R', 'a', 'r', '!', 0x1a, 0x07}):
		return "RAR Archive", detail
	case bytes.HasPrefix(data, []byte{0xfd, '7', 'z', 'X', 'Z', 0x00}):
		return "XZ Archive", detail
	case bytes.HasPrefix(data, []byte{'B', 'Z', 'h'}):
		return "BZIP2 Archive", detail
	case len(data) > 262 && bytes.Equal(data[257:262], []byte("ustar")):
		return "TAR Archive", detail
	case bytes.HasPrefix(data, []byte("%PDF-")):
		return "PDF Document", detail
	case bytes.HasPrefix(data, []byte{0xca, 0xfe, 0xba, 0xbe}):
		return "Java Class / Universal Mach-O", detail
	case bytes.HasPrefix(data, []byte{0xd0, 0xcf, 0x11, 0xe0, 0xa1, 0xb1, 0x1a, 0xe1}):
		return "OLE2 Compound Document", detail
	}
	return "", detail
}

func elfMachineName(m uint16) string {
	switch m {
	case 0x03:
		return "x86"
	case 0x28:
		return "ARM"
	case 0x3e:
		return "x86_64"
	case 0xb7:
		return "ARM64"
	case 0xf3:
		return "RISC-V"
	default:
		return fmt.Sprintf("0x%x", m)
	}
}

func peMachineName(m uint16) string {
	switch m {
	case 0x014c:
		return "x86"
	case 0x8664:
		return "x86_64"
	case 0xaa64:
		return "ARM64"
	default:
		return fmt.Sprintf("0x%x", m)
	}
}

func asciiPreview(data []byte) string {
	var b strings.Builder
	for _, c := range data {
		if c >= 0x20 && c <= 0x7e {
			b.WriteByte(c)
		} else {
			b.WriteByte('.')
		}
	}
	return strings.TrimRight(b.String(), ".")
}

func isLikelyText(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return false
	}
	if !utf8.Valid(data) {
		return false
	}
	printable := 0
	total := 0
	for _, r := range string(data) {
		total++
		if unicode.IsPrint(r) || unicode.IsSpace(r) {
			printable++
		}
	}
	return total > 0 && float64(printable)/float64(total) >= 0.9
}
