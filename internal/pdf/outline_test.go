package pdf

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestParseOutlineFromPDFToHTMLXML(t *testing.T) {
	xmlData := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<pdf2xml producer="poppler" version="22.12.0">
<page number="1" width="612" height="792"></page>
<outline>
  <item page="1">Bab 1: Pendahuluan &amp; Konteks</item>
  <outline>
    <item page="2">Subbab 1.1:   Latar
Belakang</item>
    <item page="2">Subbab 1.1: Latar Belakang</item>
    <item page="99">Halaman Invalid</item>
  </outline>
  <item page="3">Bab 2: Penutup</item>
</outline>
</pdf2xml>`)

	got := parseOutlineFromPDFToHTMLXML(xmlData, 5)
	if len(got) != 3 {
		t.Fatalf("expected 3 outline entries, got %d: %+v", len(got), got)
	}
	if got[0].Title != "Bab 1: Pendahuluan & Konteks" || got[0].Level != 1 || got[0].Page != 1 {
		t.Fatalf("unexpected entry[0]: %+v", got[0])
	}
	if got[1].Title != "Subbab 1.1: Latar Belakang" || got[1].Level != 2 || got[1].Page != 2 {
		t.Fatalf("unexpected entry[1]: %+v", got[1])
	}
	if got[2].Title != "Bab 2: Penutup" || got[2].Level != 1 || got[2].Page != 3 {
		t.Fatalf("unexpected entry[2]: %+v", got[2])
	}
}

func TestParseOutlineFromMutool(t *testing.T) {
	raw := []byte(`-	"Bab 1: Pendahuluan"	#page=1&zoom=100,0,0
|		"Subbab 1.1: Latar Belakang"	#page=2&zoom=100,0,0
|	"Bab 2: Penutup"	#page=3&zoom=100,0,0
|	"Out of Range"	#page=50&zoom=100,0,0
`)
	got := parseOutlineFromMutool(raw, 3)
	if len(got) != 3 {
		t.Fatalf("expected 3 outline entries, got %d: %+v", len(got), got)
	}
	if got[0].Level != 1 || got[0].Page != 1 || got[0].Title != "Bab 1: Pendahuluan" {
		t.Fatalf("unexpected entry[0]: %+v", got[0])
	}
	if got[1].Level != 2 || got[1].Page != 2 || got[1].Title != "Subbab 1.1: Latar Belakang" {
		t.Fatalf("unexpected entry[1]: %+v", got[1])
	}
	if got[2].Level != 1 || got[2].Page != 3 || got[2].Title != "Bab 2: Penutup" {
		t.Fatalf("unexpected entry[2]: %+v", got[2])
	}
}

func TestExtractOutlineEndToEnd(t *testing.T) {
	if !hasBin("pdftohtml") && !hasBin("mutool") {
		t.Skip("neither pdftohtml nor mutool available")
	}
	pdfPath := filepath.Join(t.TempDir(), "outlined.pdf")
	if err := os.WriteFile(pdfPath, buildMinimalOutlinedPDF(), 0o644); err != nil {
		t.Fatal(err)
	}
	got := ExtractOutline(pdfPath, 3)
	if len(got) != 3 {
		t.Fatalf("expected 3 outline entries, got %d: %+v", len(got), got)
	}
	if got[0].Title != "Bab 1: Pendahuluan" || got[0].Page != 1 || got[0].Level != 1 {
		t.Fatalf("unexpected entry[0]: %+v", got[0])
	}
	if got[1].Title != "Subbab 1.1: Latar Belakang" || got[1].Page != 2 || got[1].Level != 2 {
		t.Fatalf("unexpected entry[1]: %+v", got[1])
	}
	if got[2].Title != "Bab 2: Penutup" || got[2].Page != 3 || got[2].Level != 1 {
		t.Fatalf("unexpected entry[2]: %+v", got[2])
	}
}

func buildMinimalOutlinedPDF() []byte {
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R /Outlines 10 0 R >>",
		"<< /Type /Pages /Kids [3 0 R 4 0 R 5 0 R] /Count 3 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 6 0 R >> >> /Contents 7 0 R >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 6 0 R >> >> /Contents 8 0 R >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 6 0 R >> >> /Contents 9 0 R >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	}
	for _, txt := range []string{"Chapter One", "Section 1.1", "Chapter Two"} {
		stream := fmt.Sprintf("BT /F1 18 Tf 72 720 Td (%s) Tj ET", txt)
		objs = append(objs, fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream))
	}
	objs = append(objs,
		"<< /Type /Outlines /First 11 0 R /Last 13 0 R /Count 3 >>",
		"<< /Title (Bab 1: Pendahuluan) /Parent 10 0 R /Next 13 0 R /First 12 0 R /Last 12 0 R /Count 1 /Dest [3 0 R /XYZ 0 792 0] >>",
		"<< /Title (Subbab 1.1: Latar Belakang) /Parent 11 0 R /Dest [4 0 R /XYZ 0 792 0] >>",
		"<< /Title (Bab 2: Penutup) /Parent 10 0 R /Prev 11 0 R /Dest [5 0 R /XYZ 0 792 0] >>",
	)
	var out bytes.Buffer
	out.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs)+1)
	for i, o := range objs {
		offsets[i+1] = out.Len()
		fmt.Fprintf(&out, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xrefPos := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for i := 1; i <= len(objs); i++ {
		fmt.Fprintf(&out, "%010d 00000 n \n", offsets[i])
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xrefPos)
	return out.Bytes()
}
