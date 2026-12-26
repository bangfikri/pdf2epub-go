package epub

import (
	"archive/zip"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"os"
	"path"
	"regexp"
	"strings"
)

// InspectInfo matches the payload expected by #editEpubModal in app.js.
type InspectInfo struct {
	Supported bool              `json:"supported"`
	Title     string            `json:"title"`
	Author    string            `json:"author"`
	Language  string            `json:"language"`
	Publisher string            `json:"publisher"`
	HasCover  bool              `json:"has_cover"`
	Chapters  []ChapterInfo     `json:"chapters"`
	Metadata  map[string]string `json:"metadata"`
	Fonts     map[string]any    `json:"fonts"`
}

// ChapterInfo describes a single TOC item.
type ChapterInfo struct {
	Title string `json:"title"`
	Href  string `json:"href"`
	Depth int    `json:"depth"`
}

// FontUpdate holds CSS typography overrides from the EPUB editor modal.
type FontUpdate struct {
	FontFamily string  `json:"font_family"`
	FontSizeEm float64 `json:"font_size_em"`
	LineHeight float64 `json:"line_height"`
	TextAlign  string  `json:"text_align"`
}

// UpdateRequest matches the JSON payload posted to /api/jobs/{id}/edit/{filename}.
type UpdateRequest struct {
	Metadata map[string]string `json:"metadata"`
	Chapters []ChapterInfo     `json:"chapters"`
	Font     FontUpdate        `json:"font"`
}

type opfPackage struct {
	Metadata struct {
		Title       string `xml:"title"`
		Creator     string `xml:"creator"`
		Language    string `xml:"language"`
		Publisher   string `xml:"publisher"`
		Subject     string `xml:"subject"`
		Date        string `xml:"date"`
		Description string `xml:"description"`
	} `xml:"metadata"`
	Manifest struct {
		Items []struct {
			ID         string `xml:"id,attr"`
			Href       string `xml:"href,attr"`
			MediaType  string `xml:"media-type,attr"`
			Properties string `xml:"properties,attr"`
		} `xml:"item"`
	} `xml:"manifest"`
}

var (
	dcTagRe       = func(tag string) *regexp.Regexp { return regexp.MustCompile(`(?s)<dc:` + tag + `[^>]*>.*?</dc:` + tag + `>`) }
	customStyleRe = regexp.MustCompile(`(?s)/\* pdf2epub-editor-start \*/.*?/\* pdf2epub-editor-end \*/\s*`)
	safeFontRe    = regexp.MustCompile(`^[A-Za-z0-9 ,'\"_\-]+$`)
)

// Inspect reads basic metadata and cover availability from an EPUB file.
func Inspect(epubPath string) (*InspectInfo, error) {
	zr, err := zip.OpenReader(epubPath)
	if err != nil {
		return nil, err
	}
	defer zr.Close()

	info := &InspectInfo{
		Supported: true,
		Chapters:  []ChapterInfo{{Title: "Mulai Membaca", Href: "content.xhtml", Depth: 0}},
		Metadata:  map[string]string{},
		Fonts:     map[string]any{"font_family": "", "font_size_em": 1.0, "line_height": 1.55, "text_align": "justify"},
	}

	var opfFile *zip.File
	for _, f := range zr.File {
		if strings.HasSuffix(strings.ToLower(f.Name), ".opf") {
			opfFile = f
			break
		}
	}
	if opfFile == nil {
		return info, nil
	}
	raw, err := readZipFile(opfFile)
	if err != nil {
		return info, nil
	}
	var pkg opfPackage
	if err := xml.Unmarshal(raw, &pkg); err == nil {
		info.Title = pkg.Metadata.Title
		info.Author = pkg.Metadata.Creator
		info.Language = pkg.Metadata.Language
		info.Publisher = pkg.Metadata.Publisher
		info.Metadata = map[string]string{
			"title":       pkg.Metadata.Title,
			"creator":     pkg.Metadata.Creator,
			"author":      pkg.Metadata.Creator,
			"language":    pkg.Metadata.Language,
			"publisher":   pkg.Metadata.Publisher,
			"subject":     pkg.Metadata.Subject,
			"date":        pkg.Metadata.Date,
			"description": pkg.Metadata.Description,
		}
		for _, item := range pkg.Manifest.Items {
			if strings.Contains(item.Properties, "cover-image") {
				info.HasCover = true
				break
			}
		}
	}
	return info, nil
}

// ExtractCover returns the cover image bytes and media type from an EPUB file.
func ExtractCover(epubPath string) ([]byte, string, error) {
	zr, err := zip.OpenReader(epubPath)
	if err != nil {
		return nil, "", err
	}
	defer zr.Close()

	var opfFile *zip.File
	for _, f := range zr.File {
		if strings.HasSuffix(strings.ToLower(f.Name), ".opf") {
			opfFile = f
			break
		}
	}
	if opfFile == nil {
		return nil, "", fmt.Errorf("OPF tidak ditemukan di dalam EPUB")
	}
	raw, err := readZipFile(opfFile)
	if err != nil {
		return nil, "", err
	}
	var pkg opfPackage
	if err := xml.Unmarshal(raw, &pkg); err != nil {
		return nil, "", err
	}
	opfDir := path.Dir(opfFile.Name)
	for _, item := range pkg.Manifest.Items {
		if strings.Contains(item.Properties, "cover-image") {
			target := path.Clean(path.Join(opfDir, item.Href))
			for _, f := range zr.File {
				if f.Name == target {
					data, err := readZipFile(f)
					return data, item.MediaType, err
				}
			}
		}
	}
	return nil, "", fmt.Errorf("cover tidak ditemukan")
}

// Update rewrites an EPUB file atomically with updated metadata, TOC titles, CSS fonts, and optional cover.
func Update(epubPath string, req UpdateRequest, coverData []byte, coverMediaType string) error {
	zr, err := zip.OpenReader(epubPath)
	if err != nil {
		return err
	}
	defer zr.Close()

	var opfName, cssName, navName, coverEntryPath string
	for _, f := range zr.File {
		low := strings.ToLower(f.Name)
		if strings.HasSuffix(low, ".opf") && opfName == "" {
			opfName = f.Name
		} else if strings.HasSuffix(low, "styles.css") && cssName == "" {
			cssName = f.Name
		} else if strings.HasSuffix(low, "nav.xhtml") && navName == "" {
			navName = f.Name
		}
	}

	if opfName != "" && len(coverData) > 0 {
		if opfFile := findZip(zr.File, opfName); opfFile != nil {
			if raw, err := readZipFile(opfFile); err == nil {
				var pkg opfPackage
				if xml.Unmarshal(raw, &pkg) == nil {
					opfDir := path.Dir(opfName)
					for _, it := range pkg.Manifest.Items {
						if strings.Contains(it.Properties, "cover-image") {
							coverEntryPath = path.Clean(path.Join(opfDir, it.Href))
							break
						}
					}
				}
			}
		}
	}

	tmpPath := epubPath + ".tmp"
	out, err := os.Create(tmpPath)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(out)

	// Always write mimetype first and uncompressed
	mh := &zip.FileHeader{Name: "mimetype", Method: zip.Store}
	mw, err := zw.CreateHeader(mh)
	if err != nil {
		_ = zw.Close()
		_ = out.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	_, _ = mw.Write([]byte("application/epub+zip"))

	for _, f := range zr.File {
		if f.Name == "mimetype" {
			continue
		}
		data, err := readZipFile(f)
		if err != nil {
			continue
		}
		switch f.Name {
		case opfName:
			data = []byte(patchOPFMetadata(string(data), req.Metadata))
		case cssName:
			data = []byte(patchCSSFonts(string(data), req.Font))
		case navName:
			if len(req.Chapters) > 0 {
				data = []byte(buildNavXHTML(req.Metadata["language"], req.Chapters))
			}
		case coverEntryPath:
			if len(coverData) > 0 {
				data = coverData
			}
		}
		w, err := zw.Create(f.Name)
		if err != nil {
			continue
		}
		_, _ = w.Write(data)
	}

	if err := zw.Close(); err != nil {
		_ = out.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	_ = coverMediaType // reserved when creating brand-new cover item
	return os.Rename(tmpPath, epubPath)
}

func patchOPFMetadata(opf string, meta map[string]string) string {
	for _, field := range []string{"title", "creator", "language", "publisher", "subject", "date", "description"} {
		val := strings.TrimSpace(meta[field])
		if val == "" {
			continue
		}
		re := dcTagRe(field)
		repl := fmt.Sprintf("<dc:%s>%s</dc:%s>", field, html.EscapeString(val), field)
		if re.MatchString(opf) {
			opf = re.ReplaceAllLiteralString(opf, repl)
		} else {
			opf = strings.Replace(opf, "</metadata>", "    "+repl+"\n  </metadata>", 1)
		}
	}
	return opf
}

func patchCSSFonts(css string, font FontUpdate) string {
	css = customStyleRe.ReplaceAllString(css, "")
	var rules []string
	if ff := strings.TrimSpace(font.FontFamily); ff != "" && len(ff) <= 120 && safeFontRe.MatchString(ff) {
		rules = append(rules, fmt.Sprintf("  font-family: %s;", ff))
	}
	if font.FontSizeEm >= 0.6 && font.FontSizeEm <= 2.5 {
		rules = append(rules, fmt.Sprintf("  font-size: %.2fem;", font.FontSizeEm))
	}
	if font.LineHeight >= 1.0 && font.LineHeight <= 3.0 {
		rules = append(rules, fmt.Sprintf("  line-height: %.2f;", font.LineHeight))
	}
	block := "/* pdf2epub-editor-start */\n"
	if len(rules) > 0 {
		block += "body {\n" + strings.Join(rules, "\n") + "\n}\n"
	}
	switch strings.TrimSpace(font.TextAlign) {
	case "left", "right", "center", "justify":
		block += fmt.Sprintf("p { text-align: %s; }\n", strings.TrimSpace(font.TextAlign))
	}
	block += "/* pdf2epub-editor-end */\n"
	return strings.TrimRight(css, "\n") + "\n\n" + block
}

func buildNavXHTML(lang string, chapters []ChapterInfo) string {
	var items strings.Builder
	for _, ch := range chapters {
		t := strings.TrimSpace(ch.Title)
		if t == "" {
			continue
		}
		href := sanitizeChapterHref(ch.Href)
		items.WriteString(fmt.Sprintf(`      <li><a href="%s">%s</a></li>`+"\n", html.EscapeString(href), html.EscapeString(t)))
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE html>
<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops" lang="%s">
<head>
  <meta charset="utf-8"/>
  <title>Daftar Isi</title>
</head>
<body>
  <nav epub:type="toc" id="toc">
    <h1>Daftar Isi</h1>
    <ol>
%s    </ol>
  </nav>
</body>
</html>
`, html.EscapeString(langOrDefault(lang)), items.String())
}

func findZip(files []*zip.File, name string) *zip.File {
	for _, f := range files {
		if f.Name == name {
			return f
		}
	}
	return nil
}

func readZipFile(f *zip.File) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

func sanitizeChapterHref(raw string) string {
	h := strings.TrimSpace(raw)
	if h == "" {
		return "content.xhtml"
	}
	low := strings.ToLower(h)
	if strings.HasPrefix(low, "javascript:") || strings.HasPrefix(low, "data:") ||
		strings.HasPrefix(low, "http:") || strings.HasPrefix(low, "https:") ||
		strings.HasPrefix(h, "//") || strings.HasPrefix(h, "/") ||
		strings.Contains(h, "..") || strings.Contains(h, "\\") {
		return "content.xhtml"
	}
	return h
}
