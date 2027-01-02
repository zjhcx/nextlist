package fileinfo

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

func parseDocument(r *RangeChunkReader, ext string, info *model.FileInfo, extra map[string]any) {
	switch ext {
	case ".docx", ".pptx", ".xlsx", ".docm", ".pptm", ".xlsm":
		if err := parseOOXML(r, ext, info, extra); err != nil {
			info.Status = model.FileInfoStatusPartial
			info.ErrorMsg = err.Error()
		}
	case ".odt", ".odp", ".ods":
		if err := parseODF(r, info, extra); err != nil {
			info.Status = model.FileInfoStatusPartial
			info.ErrorMsg = err.Error()
		}
	case ".pdf":
		parsePDF(r, info, extra)
	case ".txt", ".md", ".markdown", ".json", ".xml", ".csv", ".yaml", ".yml", ".log", ".ini", ".toml", ".html", ".htm", ".rtf":
		parsePlainDocument(r, info, extra)
	default:
		// Legacy binary office formats (.doc/.ppt/.xls) fall back to limited binary inspection.
		parseBinary(r, info, extra)
	}
}

type ooxmlCoreProps struct {
	Title          string `xml:"title"`
	Subject        string `xml:"subject"`
	Creator        string `xml:"creator"`
	Keywords       string `xml:"keywords"`
	Description    string `xml:"description"`
	Rights         string `xml:"rights"`
	LastModifiedBy string `xml:"lastModifiedBy"`
	Revision       string `xml:"revision"`
	Created        string `xml:"created"`
	Modified       string `xml:"modified"`
}

type ooxmlAppProps struct {
	Application string `xml:"Application"`
	AppVersion  string `xml:"AppVersion"`
	Company     string `xml:"Company"`
	Pages       int    `xml:"Pages"`
	Slides      int    `xml:"Slides"`
	Words       int    `xml:"Words"`
	Characters  int    `xml:"Characters"`
	Paragraphs  int    `xml:"Paragraphs"`
	Notes       int    `xml:"Notes"`
}

func parseOOXML(r *RangeChunkReader, ext string, info *model.FileInfo, extra map[string]any) error {
	zr, err := zip.NewReader(r, r.Size())
	if err != nil {
		return err
	}
	info.Container = strings.TrimPrefix(strings.ToUpper(ext), ".")
	extra["zip_entries"] = len(zr.File)

	for _, f := range zr.File {
		switch f.Name {
		case "docProps/core.xml":
			data, err := readZipEntryLimited(f, 256*1024)
			if err != nil {
				continue
			}
			var core ooxmlCoreProps
			if err := xml.Unmarshal(data, &core); err != nil {
				continue
			}
			if core.Title != "" {
				info.Title = strings.TrimSpace(core.Title)
			}
			if core.Creator != "" {
				info.Author = strings.TrimSpace(core.Creator)
			}
			if core.Description != "" {
				info.Description = strings.TrimSpace(core.Description)
			} else if core.Subject != "" {
				info.Description = strings.TrimSpace(core.Subject)
			}
			if core.Subject != "" {
				extra["subject"] = strings.TrimSpace(core.Subject)
			}
			if core.Keywords != "" {
				extra["keywords"] = strings.TrimSpace(core.Keywords)
			}
			if core.Rights != "" {
				setCopyrightIfEmpty(extra, core.Rights)
			}
			if core.LastModifiedBy != "" {
				extra["last_modified_by"] = strings.TrimSpace(core.LastModifiedBy)
			}
			if core.Revision != "" {
				extra["revision"] = strings.TrimSpace(core.Revision)
			}
			if ts := parseISOTime(core.Created); ts > 0 {
				info.DocCreatedAt = ts
			}
			if ts := parseISOTime(core.Modified); ts > 0 {
				info.DocModifiedAt = ts
			}

		case "docProps/app.xml":
			data, err := readZipEntryLimited(f, 256*1024)
			if err != nil {
				continue
			}
			var app ooxmlAppProps
			if err := xml.Unmarshal(data, &app); err != nil {
				continue
			}
			if app.Slides > 0 {
				info.PageCount = app.Slides
				extra["slides"] = app.Slides
			} else if app.Pages > 0 {
				info.PageCount = app.Pages
			}
			if app.Words > 0 {
				info.WordCount = app.Words
			}
			if app.Characters > 0 {
				extra["characters"] = app.Characters
			}
			if app.Paragraphs > 0 {
				extra["paragraphs"] = app.Paragraphs
			}
			if app.Notes > 0 {
				extra["notes"] = app.Notes
			}
			if app.Application != "" {
				extra["application"] = strings.TrimSpace(app.Application)
			}
			if app.AppVersion != "" {
				extra["app_version"] = strings.TrimSpace(app.AppVersion)
			}
			if app.Company != "" {
				extra["company"] = strings.TrimSpace(app.Company)
			}
		}
	}
	return nil
}

type odfMetaDoc struct {
	Meta struct {
		Title        string `xml:"title"`
		Description  string `xml:"description"`
		Subject      string `xml:"subject"`
		Creator      string `xml:"creator"`
		InitialCreat string `xml:"initial-creator"`
		Rights       string `xml:"rights"`
		CreationDate string `xml:"creation-date"`
		Date         string `xml:"date"`
		Generator    string `xml:"generator"`
		Stat         struct {
			PageCount int `xml:"page-count,attr"`
			WordCount int `xml:"word-count,attr"`
		} `xml:"document-statistic"`
	} `xml:"meta"`
}

func parseODF(r *RangeChunkReader, info *model.FileInfo, extra map[string]any) error {
	zr, err := zip.NewReader(r, r.Size())
	if err != nil {
		return err
	}
	info.Container = "ODF"
	extra["zip_entries"] = len(zr.File)

	for _, f := range zr.File {
		if f.Name != "meta.xml" {
			continue
		}
		data, err := readZipEntryLimited(f, 256*1024)
		if err != nil {
			return err
		}
		var doc odfMetaDoc
		if err := xml.Unmarshal(data, &doc); err != nil {
			return err
		}
		m := doc.Meta
		info.Title = strings.TrimSpace(m.Title)
		if m.Creator != "" {
			info.Author = strings.TrimSpace(m.Creator)
		} else {
			info.Author = strings.TrimSpace(m.InitialCreat)
		}
		if m.Description != "" {
			info.Description = strings.TrimSpace(m.Description)
		} else if m.Subject != "" {
			info.Description = strings.TrimSpace(m.Subject)
		}
		if m.Rights != "" {
			setCopyrightIfEmpty(extra, m.Rights)
		}
		if m.Generator != "" {
			extra["generator"] = strings.TrimSpace(m.Generator)
		}
		if ts := parseISOTime(m.CreationDate); ts > 0 {
			info.DocCreatedAt = ts
		}
		if ts := parseISOTime(m.Date); ts > 0 {
			info.DocModifiedAt = ts
		}
		if m.Stat.PageCount > 0 {
			info.PageCount = m.Stat.PageCount
		}
		if m.Stat.WordCount > 0 {
			info.WordCount = m.Stat.WordCount
		}
		break
	}
	return nil
}

func readZipEntryLimited(f *zip.File, limit int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, limit))
}

var (
	pdfVersionRe = regexp.MustCompile(`%PDF-(\d+\.\d+)`)
	pdfCountRe   = regexp.MustCompile(`/Count\s+(\d+)`)
)

func parsePDF(r *RangeChunkReader, info *model.FileInfo, extra map[string]any) {
	info.Container = "PDF"
	const scanWindow = 128 * 1024
	head, err := r.ReadSlice(0, min(r.Size(), scanWindow))
	if err != nil {
		info.Status = model.FileInfoStatusPartial
		info.ErrorMsg = err.Error()
		return
	}
	var tail []byte
	if r.Size() > scanWindow {
		tailStart := max(int64(scanWindow), r.Size()-scanWindow)
		tail, _ = r.ReadSlice(tailStart, r.Size()-tailStart)
	}

	if m := pdfVersionRe.FindSubmatch(head); len(m) == 2 {
		extra["pdf_version"] = string(m[1])
	}

	combined := make([]byte, 0, len(head)+len(tail))
	combined = append(combined, head...)
	combined = append(combined, tail...)

	if v := extractPDFInfoField(combined, "Title"); v != "" {
		info.Title = v
	}
	if v := extractPDFInfoField(combined, "Author"); v != "" {
		info.Author = v
	}
	if v := extractPDFInfoField(combined, "Subject"); v != "" {
		info.Description = v
		extra["subject"] = v
	}
	if v := extractPDFInfoField(combined, "Keywords"); v != "" {
		extra["keywords"] = v
	}
	if v := extractPDFInfoField(combined, "Creator"); v != "" {
		extra["creator"] = v
	}
	if v := extractPDFInfoField(combined, "Producer"); v != "" {
		extra["producer"] = v
	}
	if v := extractPDFInfoField(combined, "CreationDate"); v != "" {
		if ts := parsePDFDate(v); ts > 0 {
			info.DocCreatedAt = ts
		}
	}
	if v := extractPDFInfoField(combined, "ModDate"); v != "" {
		if ts := parsePDFDate(v); ts > 0 {
			info.DocModifiedAt = ts
		}
	}

	maxCount := 0
	for _, m := range pdfCountRe.FindAllSubmatch(combined, -1) {
		if len(m) == 2 {
			if c, err := strconv.Atoi(string(m[1])); err == nil && c > maxCount && c < 100000 {
				maxCount = c
			}
		}
	}
	if maxCount > 0 {
		info.PageCount = maxCount
	}

	parseXMP(combined, extra)
}

func extractPDFInfoField(data []byte, key string) string {
	token := []byte("/" + key)
	idx := bytes.Index(data, token)
	if idx < 0 {
		return ""
	}
	rest := data[idx+len(token):]
	rest = bytes.TrimLeft(rest, " \t\r\n")
	if len(rest) == 0 || rest[0] != '(' {
		return ""
	}
	var out []byte
	escaped := false
	depth := 0
	for i := 1; i < len(rest) && i < 2048; i++ {
		c := rest[i]
		if escaped {
			out = append(out, c)
			escaped = false
			continue
		}
		if c == '\\' {
			escaped = true
			continue
		}
		if c == '(' {
			depth++
			out = append(out, c)
			continue
		}
		if c == ')' {
			if depth == 0 {
				break
			}
			depth--
			out = append(out, c)
			continue
		}
		out = append(out, c)
	}
	return strings.TrimSpace(string(out))
}

func parsePDFDate(raw string) int64 {
	raw = strings.TrimPrefix(raw, "D:")
	raw = strings.TrimSpace(raw)
	if len(raw) < 8 {
		return 0
	}
	layouts := []string{
		"20060102150405Z07'00'",
		"20060102150405-07'00'",
		"20060102150405Z",
		"20060102150405",
		"20060102",
	}
	for _, layout := range layouts {
		if len(raw) >= len(layout) {
			if t, err := time.Parse(layout, raw[:len(layout)]); err == nil {
				return t.UnixNano()
			}
		}
	}
	return 0
}

func parsePlainDocument(r *RangeChunkReader, info *model.FileInfo, extra map[string]any) {
	sampleLen := min(r.Size(), 64*1024)
	if sampleLen <= 0 {
		return
	}
	data, err := r.ReadSlice(0, sampleLen)
	if err != nil {
		info.Status = model.FileInfoStatusPartial
		info.ErrorMsg = err.Error()
		return
	}
	text := string(data)
	lines := strings.Count(text, "\n") + 1
	words := len(strings.Fields(text))
	info.SampleSize = int64(len(data))
	info.WordCount = words
	extra["sampled_lines"] = lines

	snippet := strings.TrimSpace(text)
	if len(snippet) > 200 {
		snippet = strings.TrimSpace(snippet[:200]) + "..."
	}
	info.Description = snippet
}

func parseISOTime(raw string) int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UnixNano()
		}
	}
	return 0
}
