package fileinfo

import (
	"bytes"
	"encoding/xml"
	"io"
	"strings"
)

const (
	xmpMaxBytes = 512 * 1024

	nsDC        = "http://purl.org/dc/elements/1.1/"
	nsDCTerms   = "http://purl.org/dc/terms/"
	nsTIFF      = "http://ns.adobe.com/tiff/1.0/"
	nsXMPRights = "http://ns.adobe.com/xap/1.0/rights/"
	nsRDF       = "http://www.w3.org/1999/02/22-rdf-syntax-ns#"
	nsXML       = "http://www.w3.org/XML/1998/namespace"
)

const (
	xmpFieldNone = iota
	xmpFieldDCRights
	xmpFieldTIFFCopyright
	xmpFieldUsageTerms
)

type xmpLangValue struct {
	defaultVal string
	firstVal   string
}

func (v *xmpLangValue) set(val string, isDefault bool) {
	val = strings.TrimSpace(val)
	if val == "" {
		return
	}
	if isDefault {
		if v.defaultVal == "" {
			v.defaultVal = val
		}
		return
	}
	if v.firstVal == "" {
		v.firstVal = val
	}
}

func (v xmpLangValue) value() string {
	if v.defaultVal != "" {
		return v.defaultVal
	}
	return v.firstVal
}

// parseXMP extracts copyright information from an XMP packet and writes it to
// extra["copyright"] when not already populated.
func parseXMP(data []byte, extra map[string]any) {
	if extra == nil || len(data) == 0 {
		return
	}
	if existing, ok := extra["copyright"].(string); ok && strings.TrimSpace(existing) != "" {
		return
	}
	setCopyrightIfEmpty(extra, extractXMPCopyright(data))
}

var (
	xmpMetaOpen       = []byte("<x:xmpmeta")
	xmpMetaClose      = []byte("</x:xmpmeta>")
	xmpRDFOpen        = []byte("<rdf:RDF")
	xmpRDFClose       = []byte("</rdf:RDF>")
	xmpHintRights     = []byte("rights")
	xmpHintCopyright  = []byte("Copyright")
	xmpHintUsageTerms = []byte("UsageTerms")
)

func hasXMPCopyrightHint(packet []byte) bool {
	return bytes.Contains(packet, xmpHintRights) ||
		bytes.Contains(packet, xmpHintCopyright) ||
		bytes.Contains(packet, xmpHintUsageTerms)
}

// extractXMPCopyright parses an XMP/RDF XML packet (or locates one inside a
// larger container buffer) and returns the best copyright string found using
// the priority order: dc:rights > tiff:Copyright > xmpRights:UsageTerms.
func extractXMPCopyright(data []byte) string {
	packet := extractXMPPacket(data)
	if len(packet) == 0 {
		return ""
	}
	if len(packet) > xmpMaxBytes {
		packet = packet[:xmpMaxBytes]
	}
	if !hasXMPCopyrightHint(packet) {
		return ""
	}

	var (
		dcRights      xmpLangValue
		tiffCopyright xmpLangValue
		usageTerms    xmpLangValue

		currentField int
		fieldDepth   int
		inLI         bool
		liIsDefault  bool
		textBuf      strings.Builder
		br           bytes.Reader
	)

	record := func(field int, val string, isDefault bool) {
		switch field {
		case xmpFieldDCRights:
			dcRights.set(val, isDefault)
		case xmpFieldTIFFCopyright:
			tiffCopyright.set(val, isDefault)
		case xmpFieldUsageTerms:
			usageTerms.set(val, isDefault)
		}
	}

	br.Reset(packet)
	dec := xml.NewDecoder(&br)
	dec.Strict = false

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			break
		}

		switch t := tok.(type) {
		case xml.StartElement:
			// Check attributes on any element (typically rdf:Description).
			for _, attr := range t.Attr {
				if f := matchXMPCopyrightField(attr.Name); f != xmpFieldNone {
					record(f, attr.Value, true)
					if dcRights.defaultVal != "" {
						return dcRights.defaultVal
					}
				}
			}

			if currentField == xmpFieldNone {
				if f := matchXMPCopyrightField(t.Name); f != xmpFieldNone {
					currentField = f
					fieldDepth = 1
					inLI = false
					liIsDefault = false
					textBuf.Reset()
				}
				continue
			}

			fieldDepth++
			if !inLI && isXMPElement(t.Name, nsRDF, "rdf", "li") {
				inLI = true
				liIsDefault = false
				textBuf.Reset()
				for _, attr := range t.Attr {
					if attr.Name.Local == "lang" && (attr.Name.Space == nsXML || attr.Name.Space == "xml" || attr.Name.Space == "") {
						if strings.EqualFold(strings.TrimSpace(attr.Value), "x-default") {
							liIsDefault = true
						}
					}
				}
			}

		case xml.CharData:
			if currentField != xmpFieldNone && (inLI || fieldDepth == 1) {
				textBuf.Write(t)
			}

		case xml.EndElement:
			if currentField == xmpFieldNone {
				continue
			}
			if inLI && isXMPElement(t.Name, nsRDF, "rdf", "li") {
				record(currentField, textBuf.String(), liIsDefault)
				inLI = false
				liIsDefault = false
				textBuf.Reset()
				if dcRights.defaultVal != "" {
					return dcRights.defaultVal
				}
			}
			fieldDepth--
			if fieldDepth == 0 {
				if txt := textBuf.String(); txt != "" {
					record(currentField, txt, true)
					if dcRights.defaultVal != "" {
						return dcRights.defaultVal
					}
				}
				currentField = xmpFieldNone
				textBuf.Reset()
			}
		}
	}

	if v := dcRights.value(); v != "" {
		return v
	}
	if v := tiffCopyright.value(); v != "" {
		return v
	}
	return usageTerms.value()
}

func extractXMPPacket(data []byte) []byte {
	if start := bytes.Index(data, xmpMetaOpen); start >= 0 {
		rest := data[start:]
		if end := bytes.Index(rest, xmpMetaClose); end >= 0 {
			return rest[:end+len(xmpMetaClose)]
		}
		return rest
	}
	if start := bytes.Index(data, xmpRDFOpen); start >= 0 {
		rest := data[start:]
		if end := bytes.Index(rest, xmpRDFClose); end >= 0 {
			return rest[:end+len(xmpRDFClose)]
		}
		return rest
	}
	trimmed := bytes.Trim(data, "\x00 \t\r\n")
	if len(trimmed) > 0 && trimmed[0] == '<' {
		return trimmed
	}
	return nil
}

func matchXMPCopyrightField(name xml.Name) int {
	switch {
	case isXMPElement(name, nsDC, "dc", "rights"), isXMPElement(name, nsDCTerms, "dcterms", "rights"):
		return xmpFieldDCRights
	case isXMPElement(name, nsTIFF, "tiff", "Copyright"):
		return xmpFieldTIFFCopyright
	case isXMPElement(name, nsXMPRights, "xmpRights", "UsageTerms"):
		return xmpFieldUsageTerms
	default:
		return xmpFieldNone
	}
}

func isXMPElement(name xml.Name, nsURI, prefix, local string) bool {
	return name.Local == local && (name.Space == nsURI || name.Space == prefix)
}
