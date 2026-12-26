package epub

import (
	"archive/zip"
	"path/filepath"
	"strings"
	"testing"

	"pdf2epub-go/internal/config"
	"pdf2epub-go/internal/models"
)

func TestBuildAndInspectEPUB3(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "sample.epub")

	doc := &models.DocumentData{
		Metadata: models.DocumentMetadata{
			Title:    "Buku Uji Go",
			Author:   "Penulis Uji",
			Language: "id",
		},
		Stats: map[string]any{},
		Pages: []models.PageData{
			{
				PageNumber: 1,
				Width:      595,
				Height:     842,
				Lines: []models.TextLine{
					{Text: "Paragraf pembuka untuk uji EPUB 3 murni Go.", Source: "digital"},
					{Text: "Budi : Halo, ini dialog.", Source: "digital"},
				},
				Footnotes: []models.Footnote{
					{ID: "fn_1", Marker: "1", Text: "Catatan kaki pertama.", Page: 1},
				},
			},
		},
	}

	opts := config.DefaultOptions()
	opts.FormatDialogue = true
	if err := Build(doc, opts, out); err != nil {
		t.Fatalf("Build failed: %v", err)
	}

	zr, err := zip.OpenReader(out)
	if err != nil {
		t.Fatalf("OpenReader failed: %v", err)
	}
	defer zr.Close()

	if len(zr.File) == 0 || zr.File[0].Name != "mimetype" {
		t.Fatalf("first zip entry must be mimetype, got %v", zr.File[0].Name)
	}
	if zr.File[0].Method != zip.Store {
		t.Fatalf("mimetype must be stored uncompressed (ZIP_STORED)")
	}

	info, err := Inspect(out)
	if err != nil {
		t.Fatalf("Inspect failed: %v", err)
	}
	if info.Title != "Buku Uji Go" || info.Author != "Penulis Uji" {
		t.Fatalf("unexpected metadata: %+v", info)
	}
}

func TestUpdateEPUB(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "editable.epub")

	doc := &models.DocumentData{
		Metadata: models.DocumentMetadata{
			Title:    "Judul Awal",
			Author:   "Penulis Awal",
			Language: "id",
		},
		Stats: map[string]any{},
		Pages: []models.PageData{
			{
				PageNumber: 1,
				Width:      595,
				Height:     842,
				Lines: []models.TextLine{
					{Text: "Isi buku singkat.", Source: "digital"},
				},
			},
		},
	}
	if err := Build(doc, config.DefaultOptions(), out); err != nil {
		t.Fatalf("Build failed: %v", err)
	}

	req := UpdateRequest{
		Metadata: map[string]string{
			"title":     "Judul Baru",
			"creator":   "Penulis Baru",
			"language":  "en",
			"publisher": "Penerbit Uji",
		},
		Chapters: []ChapterInfo{
			{Title: "Bab Satu Baru", Href: "content.xhtml", Depth: 0},
		},
		Font: FontUpdate{
			FontFamily: "Georgia, serif",
			FontSizeEm: 1.15,
			LineHeight: 1.70,
			TextAlign:  "left",
		},
	}
	if err := Update(out, req, nil, ""); err != nil {
		t.Fatalf("Update failed: %v", err)
	}

	zr, err := zip.OpenReader(out)
	if err != nil {
		t.Fatalf("OpenReader failed: %v", err)
	}
	defer zr.Close()

	if len(zr.File) == 0 || zr.File[0].Name != "mimetype" || zr.File[0].Method != zip.Store {
		t.Fatalf("mimetype entry invalid after Update")
	}

	var cssContent, navContent string
	for _, f := range zr.File {
		if strings.HasSuffix(f.Name, "styles.css") {
			b, _ := readZipFile(f)
			cssContent = string(b)
		} else if strings.HasSuffix(f.Name, "nav.xhtml") {
			b, _ := readZipFile(f)
			navContent = string(b)
		}
	}
	if !strings.Contains(cssContent, "Georgia, serif") || !strings.Contains(cssContent, "1.15em") {
		t.Fatalf("CSS font overrides missing: %s", cssContent)
	}
	if !strings.Contains(navContent, "Bab Satu Baru") {
		t.Fatalf("updated TOC chapter missing: %s", navContent)
	}

	info, err := Inspect(out)
	if err != nil {
		t.Fatalf("Inspect after Update failed: %v", err)
	}
	if info.Title != "Judul Baru" || info.Author != "Penulis Baru" || info.Language != "en" || info.Publisher != "Penerbit Uji" {
		t.Fatalf("unexpected updated metadata: %+v", info)
	}
}

func TestEPUBUpdateSanitization(t *testing.T) {
	css := patchCSSFonts("body { color: #000; }", FontUpdate{
		FontFamily: "Arial; } body { background: url(http://evil)",
		FontSizeEm: 1.0,
		LineHeight: 1.5,
		TextAlign:  "justify",
	})
	if strings.Contains(css, "evil") || strings.Contains(css, "url(") {
		t.Fatalf("CSS injection was not blocked: %s", css)
	}
	if got := sanitizeChapterHref("javascript:alert(1)"); got != "content.xhtml" {
		t.Fatalf("expected javascript href sanitized, got %q", got)
	}
	if got := sanitizeChapterHref("../secret.xhtml"); got != "content.xhtml" {
		t.Fatalf("expected traversal href sanitized, got %q", got)
	}
	if got := sanitizeChapterHref("chapter_1.xhtml"); got != "chapter_1.xhtml" {
		t.Fatalf("expected valid local href kept, got %q", got)
	}
}

func TestPatchOPFMetadataLiteralDollar(t *testing.T) {
	opf := `<package><metadata><dc:title>Old</dc:title></metadata></package>`
	out := patchOPFMetadata(opf, map[string]string{"title": "Harga $100 $0 $1"})
	if !strings.Contains(out, "Harga $100 $0 $1") {
		t.Fatalf("expected literal dollar preserved, got: %s", out)
	}
}
