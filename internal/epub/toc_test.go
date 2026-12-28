package epub

import (
	"archive/zip"
	"encoding/xml"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"pdf2epub-go/internal/models"
)

func TestBuildEPUBWithOutlineTOC(t *testing.T) {
	outPath := filepath.Join(t.TempDir(), "with_toc.epub")
	doc := &models.DocumentData{
		Metadata: models.DocumentMetadata{
			Title:    "Buku Uji TOC",
			Language: "id",
		},
		Pages: []models.PageData{
			{PageNumber: 1, Lines: []models.TextLine{{Text: "Paragraf halaman 1."}}},
			{PageNumber: 2, Blank: true},
			{PageNumber: 3, Lines: []models.TextLine{{Text: "Paragraf halaman 3."}}},
		},
		TOC: []models.HeadingEntry{
			{Title: "Bab 1: Awal", Level: 1, Page: 1},
			{Title: "Subbab 1.1: Kosong", Level: 2, Page: 2},
			{Title: "Bab 2: Akhir", Level: 1, Page: 3},
		},
		Stats: map[string]any{},
	}

	if err := Build(doc, models.ConvertOptions{TocFromMetadataOnly: true}, outPath); err != nil {
		t.Fatalf("Build failed: %v", err)
	}

	// Verify nav.xhtml is well-formed XML and contains real chapters.
	zr, err := zip.OpenReader(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()

	var navXML, contentXML string
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		switch f.Name {
		case "OEBPS/nav.xhtml":
			navXML = string(b)
		case "OEBPS/content.xhtml":
			contentXML = string(b)
		}
	}
	var sink any
	if err := xml.Unmarshal([]byte(navXML), &sink); err != nil {
		t.Fatalf("nav.xhtml is not valid XML: %v\n%s", err, navXML)
	}
	if strings.Contains(navXML, "Mulai Membaca") {
		t.Fatalf("expected real TOC chapters, got fallback in nav.xhtml:\n%s", navXML)
	}
	for _, id := range []string{`id="ch-1"`, `id="ch-2"`, `id="ch-3"`} {
		if !strings.Contains(contentXML, id) {
			t.Fatalf("expected anchor %s in content.xhtml:\n%s", id, contentXML)
		}
	}

	info, err := Inspect(outPath)
	if err != nil {
		t.Fatalf("Inspect failed: %v", err)
	}
	if len(info.Chapters) != 3 {
		t.Fatalf("expected 3 chapters from Inspect, got %d: %+v", len(info.Chapters), info.Chapters)
	}
	if info.Chapters[0].Title != "Bab 1: Awal" || info.Chapters[0].Href != "content.xhtml#ch-1" {
		t.Fatalf("unexpected chapter[0]: %+v", info.Chapters[0])
	}
	if info.Chapters[1].Title != "Subbab 1.1: Kosong" || info.Chapters[1].Href != "content.xhtml#ch-2" {
		t.Fatalf("unexpected chapter[1]: %+v", info.Chapters[1])
	}
	if info.Chapters[2].Title != "Bab 2: Akhir" || info.Chapters[2].Href != "content.xhtml#ch-3" {
		t.Fatalf("unexpected chapter[2]: %+v", info.Chapters[2])
	}
}

func TestBuildEPUBFallbackTOCEmpty(t *testing.T) {
	outPath := filepath.Join(t.TempDir(), "no_toc.epub")
	doc := &models.DocumentData{
		Metadata: models.DocumentMetadata{Title: "Tanpa TOC", Language: "id"},
		Pages:    []models.PageData{{PageNumber: 1, Lines: []models.TextLine{{Text: "Isi."}}}},
		Stats:    map[string]any{},
	}
	if err := Build(doc, models.ConvertOptions{}, outPath); err != nil {
		t.Fatalf("Build failed: %v", err)
	}
	info, err := Inspect(outPath)
	if err != nil {
		t.Fatalf("Inspect failed: %v", err)
	}
	if len(info.Chapters) != 1 || info.Chapters[0].Title != "Mulai Membaca" {
		t.Fatalf("expected fallback Mulai Membaca chapter, got: %+v", info.Chapters)
	}
}
