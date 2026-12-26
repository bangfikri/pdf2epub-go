package epub

import (
	"archive/zip"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"pdf2epub-go/internal/config"
	"pdf2epub-go/internal/models"
)

func TestParagraphReflowAndContentImage(t *testing.T) {
	doc := &models.DocumentData{
		Metadata: models.DocumentMetadata{
			Title:    "Reflow Test",
			Language: "id",
		},
		Stats: map[string]any{},
		Pages: []models.PageData{
			{
				PageNumber: 1,
				Width:      600,
				Height:     900,
				Lines: []models.TextLine{
					{
						Text:     "Ini adalah kalimat pertama yang terpo-",
						BBox:     models.BBox{X0: 50, Y0: 100, X1: 500, Y1: 115},
						FontSize: 12,
						Spans: []models.TextSpan{
							{Text: "Ini adalah kalimat pertama yang terpo-", FontSize: 12},
						},
					},
					{
						Text:     "tong ke baris berikutnya dengan rapi.",
						BBox:     models.BBox{X0: 50, Y0: 120, X1: 420, Y1: 135},
						FontSize: 12,
						Spans: []models.TextSpan{
							{Text: "tong ke baris berikutnya dengan ", FontSize: 12},
							{Text: "rapi", FontSize: 12, Italic: true},
							{Text: ".", FontSize: 12},
						},
					},
					{
						Source:      "image",
						ImageID:     "img_p1_1",
						BlockKind:   "content_image",
						InlineImage: true,
						BBox:        models.BBox{X0: 80, Y0: 200, X1: 500, Y1: 400},
					},
					{
						Text:     "Paragraf kedua setelah gambar.",
						BBox:     models.BBox{X0: 50, Y0: 430, X1: 300, Y1: 445},
						FontSize: 12,
					},
				},
				Images: []models.ImageAsset{
					{
						ID:        "img_p1_1",
						Filename:  "img_p1_1.jpg",
						MediaType: "image/jpeg",
						Data:      []byte{0xFF, 0xD8, 0xFF, 0xE0},
						Alt:       "Gambar halaman 1",
						Inline:    true,
					},
				},
			},
		},
	}

	outPath := filepath.Join(t.TempDir(), "reflow.epub")
	opts := config.DefaultOptions()
	if err := Build(doc, opts, outPath); err != nil {
		t.Fatalf("Build failed: %v", err)
	}

	zr, err := zip.OpenReader(outPath)
	if err != nil {
		t.Fatalf("OpenReader failed: %v", err)
	}
	defer zr.Close()

	var content string
	hasImg := false
	for _, f := range zr.File {
		if f.Name == "OEBPS/images/img_p1_1.jpg" {
			hasImg = true
		}
		if f.Name == "OEBPS/content.xhtml" {
			rc, err := f.Open()
			if err != nil {
				t.Fatalf("open content.xhtml: %v", err)
			}
			b, _ := io.ReadAll(rc)
			rc.Close()
			content = string(b)
		}
	}
	if !hasImg {
		t.Fatalf("expected OEBPS/images/img_p1_1.jpg in EPUB")
	}
	if !strings.Contains(content, "terpotong ke baris berikutnya dengan <em>rapi</em>.") {
		t.Fatalf("expected hyphenation repair and inline italic, got:\n%s", content)
	}
	if !strings.Contains(content, `class="content-image"`) {
		t.Fatalf("expected content-image class in content.xhtml, got:\n%s", content)
	}
}
