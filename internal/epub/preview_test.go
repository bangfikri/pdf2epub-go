package epub

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPreviewManifestAndAsset(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sample.epub")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	write := func(name, content string, store bool) {
		var h *zip.FileHeader
		if store {
			h = &zip.FileHeader{Name: name, Method: zip.Store}
		} else {
			h = &zip.FileHeader{Name: name, Method: zip.Deflate}
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(content))
	}
	write("mimetype", "application/epub+zip", true)
	write("OEBPS/content.opf", `<?xml version="1.0" encoding="utf-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>Uji Preview</dc:title>
    <dc:creator>Fikri</dc:creator>
    <dc:language>id</dc:language>
  </metadata>
  <manifest>
    <item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>
    <item id="c1" href="chap1.xhtml" media-type="application/xhtml+xml"/>
  </manifest>
  <spine><itemref idref="c1"/></spine>
</package>`, false)
	write("OEBPS/nav.xhtml", `<html><body><nav epub:type="toc"><ol><li><a href="chap1.xhtml">Bab Satu</a></li><li><a href="chap1.xhtml#s2">Subbab Dua</a></li></ol></nav></body></html>`, false)
	write("OEBPS/chap1.xhtml", `<html><body><h1>Bab Satu</h1><p>Halo dunia.</p></body></html>`, false)
	_ = zw.Close()
	_ = f.Close()

	pm, err := GetPreviewManifest(p)
	if err != nil {
		t.Fatalf("GetPreviewManifest failed: %v", err)
	}
	if pm.Title != "Uji Preview" || len(pm.Chapters) != 2 || pm.Chapters[0].Title != "Bab Satu" {
		t.Fatalf("unexpected manifest: %+v", pm)
	}
	if len(pm.Spine) != 1 || pm.Spine[0] != "chap1.xhtml" {
		t.Fatalf("unexpected spine: %+v", pm.Spine)
	}

	data, mt, err := ReadAsset(p, "chap1.xhtml")
	if err != nil {
		t.Fatalf("ReadAsset failed: %v", err)
	}
	if !strings.HasPrefix(mt, "text/html") || !strings.Contains(string(data), "Halo dunia.") {
		t.Fatalf("unexpected asset mt=%q body=%q", mt, string(data))
	}
	if _, _, err := ReadAsset(p, "../secret.txt"); err == nil {
		t.Fatal("expected traversal path to be rejected")
	}
}
