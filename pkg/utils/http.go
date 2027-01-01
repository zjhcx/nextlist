package utils

import (
	"strings"
)

const upperHex = "0123456789ABCDEF"

func isRFC5987Unreserved(c byte) bool {
	return (c >= 'a' && c <= 'z') ||
		(c >= 'A' && c <= 'Z') ||
		(c >= '0' && c <= '9') ||
		c == '-' || c == '.' || c == '_' || c == '~'
}

// GenerateContentDisposition 生成符合RFC 5987标准的Content-Disposition头部
func GenerateContentDisposition(fileName string) string {
	const prefix = `attachment; filename="`
	const middle = `"; filename*=utf-8''`

	escapedCount := 0
	for i := 0; i < len(fileName); i++ {
		if !isRFC5987Unreserved(fileName[i]) {
			escapedCount++
		}
	}

	encodedLen := len(fileName) + escapedCount*2
	var b strings.Builder
	b.Grow(len(prefix) + encodedLen + len(middle) + encodedLen)
	b.WriteString(prefix)
	if escapedCount == 0 {
		b.WriteString(fileName)
		b.WriteString(middle)
		b.WriteString(fileName)
		return b.String()
	}
	writeRFC5987(&b, fileName)
	b.WriteString(middle)
	writeRFC5987(&b, fileName)
	return b.String()
}

func writeRFC5987(b *strings.Builder, s string) {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isRFC5987Unreserved(c) {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(upperHex[c>>4])
			b.WriteByte(upperHex[c&0x0F])
		}
	}
}
