package fileinfo

import (
	"bytes"
	"encoding/binary"
	"strings"
)

var (
	photoshopHeader = []byte("Photoshop 3.0\x00")
	bimSignature    = []byte("8BIM")
)

const (
	iptcResourceID        = 0x0404
	iptcTagMarker         = 0x1c
	iptcRecordApplication = 2
	iptcDatasetCopyright  = 116 // 0x74 Copyright Notice
	iptcMaxDatasetLength  = 64 * 1024
)

func setCopyrightIfEmpty(extra map[string]any, val string) {
	if extra == nil {
		return
	}
	val = strings.TrimSpace(strings.TrimRight(val, "\x00"))
	if val == "" {
		return
	}
	if existing, ok := extra["copyright"].(string); ok && strings.TrimSpace(existing) != "" {
		return
	}
	extra["copyright"] = val
}

// parsePhotoshopIPTC parses JPEG APP13 ("Photoshop 3.0\x00") 8BIM image
// resource blocks and extracts the IPTC-IIM Copyright Notice (resource 0x0404).
func parsePhotoshopIPTC(data []byte, extra map[string]any) {
	if extra == nil || !bytes.HasPrefix(data, photoshopHeader) {
		return
	}
	pos := len(photoshopHeader)
	for pos+12 <= len(data) {
		if !bytes.Equal(data[pos:pos+4], bimSignature) {
			break
		}
		pos += 4
		resID := binary.BigEndian.Uint16(data[pos : pos+2])
		pos += 2

		// Pascal string name, padded so (1 + nameLen) is even.
		nameLen := int(data[pos])
		paddedName := 1 + nameLen
		if paddedName%2 == 1 {
			paddedName++
		}
		if pos+paddedName+4 > len(data) {
			break
		}
		pos += paddedName

		resSize := int(binary.BigEndian.Uint32(data[pos : pos+4]))
		pos += 4
		if resSize < 0 || pos+resSize > len(data) {
			break
		}
		if resID == iptcResourceID {
			parseIPTC(data[pos:pos+resSize], extra)
			return
		}
		pos += resSize + (resSize & 1)
	}
}

// parseIPTC extracts IPTC-IIM Copyright Notice (record 2, dataset 116) from
// raw IPTC bytes and writes it to extra["copyright"] when not already set.
func parseIPTC(data []byte, extra map[string]any) {
	if extra == nil || len(data) < 5 {
		return
	}
	if existing, ok := extra["copyright"].(string); ok && strings.TrimSpace(existing) != "" {
		return
	}
	if c := extractIPTCCopyright(data); c != "" {
		extra["copyright"] = c
	}
}

func extractIPTCCopyright(data []byte) string {
	pos := 0
	for pos+5 <= len(data) {
		idx := bytes.IndexByte(data[pos:], iptcTagMarker)
		if idx < 0 {
			break
		}
		pos += idx
		if pos+5 > len(data) {
			break
		}
		record := data[pos+1]
		dataset := data[pos+2]
		rawLen := binary.BigEndian.Uint16(data[pos+3 : pos+5])
		pos += 5

		var dsLen int
		if rawLen&0x8000 == 0 {
			dsLen = int(rawLen)
		} else {
			lenBytes := int(rawLen & 0x7fff)
			if lenBytes <= 0 || lenBytes > 4 || pos+lenBytes > len(data) {
				break
			}
			for i := 0; i < lenBytes; i++ {
				dsLen = (dsLen << 8) | int(data[pos+i])
			}
			pos += lenBytes
		}

		if dsLen < 0 || dsLen > iptcMaxDatasetLength || pos+dsLen > len(data) {
			break
		}
		if record == iptcRecordApplication && dataset == iptcDatasetCopyright {
			raw := bytes.TrimRight(data[pos:pos+dsLen], "\x00")
			if s := strings.TrimSpace(string(raw)); s != "" {
				return s
			}
		}
		pos += dsLen
	}
	return ""
}
