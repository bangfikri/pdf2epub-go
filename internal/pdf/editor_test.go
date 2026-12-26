package pdf

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEditPDFWithCrop(t *testing.T) {
	sample := "/working_dir/c_04d62c48224e1678/user_uploaded_files/ttl=63d/user_uploaded/Dzikir Pagi  Petang dan Setelah Shalat Fardhu ( etc.) (z-library.sk, 1lib.sk, z-lib.sk).pdf"
	if _, err := os.Stat(sample); err != nil {
		t.Skipf("sample PDF not available: %v", err)
	}
	if !hasBin("qpdf") || !hasBin("pdfinfo") {
		t.Skip("qpdf or pdfinfo not installed")
	}

	origInfo, err := InspectPDF(sample)
	if err != nil {
		t.Fatalf("InspectPDF(orig) failed: %v", err)
	}
	if origInfo.PageCount < 3 || origInfo.FirstPageSize == nil || len(origInfo.PageSizes) != origInfo.PageCount {
		t.Fatalf("unexpected origInfo: %+v", origInfo)
	}

	crop := CropOptions{
		Scope:  "all",
		Unit:   "percent",
		Top:    10,
		Right:  10,
		Bottom: 10,
		Left:   10,
	}
	edited, summary, err := EditPDFWithCrop(sample, "2", crop)
	if err != nil {
		t.Fatalf("EditPDFWithCrop failed: %v", err)
	}
	if summary.DeletedCount != 1 {
		t.Fatalf("expected DeletedCount=1, got %d", summary.DeletedCount)
	}
	if summary.OutputPages != origInfo.PageCount-1 {
		t.Fatalf("expected OutputPages=%d, got %d", origInfo.PageCount-1, summary.OutputPages)
	}
	if summary.CroppedCount != origInfo.PageCount-1 {
		t.Fatalf("expected CroppedCount=%d, got %d", origInfo.PageCount-1, summary.CroppedCount)
	}

	outPath := filepath.Join(t.TempDir(), "edited.pdf")
	if err := os.WriteFile(outPath, edited, 0o600); err != nil {
		t.Fatalf("write edited failed: %v", err)
	}
	newInfo, err := InspectPDF(outPath)
	if err != nil {
		t.Fatalf("InspectPDF(edited) failed: %v", err)
	}
	if newInfo.PageCount != origInfo.PageCount-1 {
		t.Fatalf("expected %d pages, got %d", origInfo.PageCount-1, newInfo.PageCount)
	}
	if newInfo.FirstPageSize == nil {
		t.Fatalf("missing FirstPageSize on edited PDF")
	}
	if newInfo.FirstPageSize.WidthPt >= origInfo.FirstPageSize.WidthPt {
		t.Fatalf("expected cropped width < %.1f, got %.1f", origInfo.FirstPageSize.WidthPt, newInfo.FirstPageSize.WidthPt)
	}
	if newInfo.FirstPageSize.HeightPt >= origInfo.FirstPageSize.HeightPt {
		t.Fatalf("expected cropped height < %.1f, got %.1f", origInfo.FirstPageSize.HeightPt, newInfo.FirstPageSize.HeightPt)
	}
}
