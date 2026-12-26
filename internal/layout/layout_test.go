package layout

import (
	"image"
	"image/color"
	"testing"

	"pdf2epub-go/internal/models"
)

func TestParsePageSelection(t *testing.T) {
	got := ParsePageSelection("1, 3-5, 10, 99", 12)
	want := []int{1, 3, 4, 5, 10}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for _, p := range want {
		if !got[p] {
			t.Fatalf("expected page %d in selection", p)
		}
	}
}

func TestIsBlankImage(t *testing.T) {
	white := image.NewGray(image.Rect(0, 0, 200, 200))
	for i := range white.Pix {
		white.Pix[i] = 255
	}
	if !IsBlankImage(white) {
		t.Fatal("expected solid white image to be blank")
	}

	black := image.NewGray(image.Rect(0, 0, 200, 200))
	if !IsBlankImage(black) {
		t.Fatal("expected solid black image to be blank")
	}

	mixed := image.NewGray(image.Rect(0, 0, 200, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 200; x++ {
			if (x/10+y/10)%2 == 0 {
				mixed.SetGray(x, y, color.Gray{Y: 255})
			}
		}
	}
	if IsBlankImage(mixed) {
		t.Fatal("expected patterned image not to be blank")
	}
}

func TestNonLatinAndGarbledOCR(t *testing.T) {
	if !HasNonLatinScript("بِسْمِ اللَّهِ") {
		t.Fatal("expected Arabic text to be detected as non-Latin")
	}
	if HasNonLatinScript("Halo dunia") {
		t.Fatal("expected plain Latin text not to be flagged")
	}
	if !HasNonLatinFont([]string{"KFGQPCUthmanTahaNaskh"}) {
		t.Fatal("expected Quran font to be detected")
	}
	garbled := models.TextLine{Text: "sus - 330 BN Sona 5h5", Source: "ocr", Confidence: 42.0}
	if !IsGarbledOCRLine(garbled) {
		t.Fatal("expected low-confidence OCR line to be flagged as garbled")
	}
	clean := models.TextLine{Text: "Sesungguhnya Allah Maha Pengampun", Source: "ocr", Confidence: 94.0}
	if IsGarbledOCRLine(clean) {
		t.Fatal("expected high-confidence Latin OCR line to pass")
	}
}

func TestExpandCropBoxToInk(t *testing.T) {
	gray := image.NewGray(image.Rect(0, 0, 200, 120))
	for i := range gray.Pix {
		gray.Pix[i] = 255
	}
	// Draw ink extending above and below the initial tight OCR box
	for y := 25; y < 85; y++ {
		for x := 40; x < 150; x++ {
			gray.SetGray(x, y, color.Gray{Y: 10})
		}
	}
	// Draw neighboring Latin line at y=10..15 (should not be absorbed)
	for y := 10; y < 15; y++ {
		for x := 20; x < 180; x++ {
			gray.SetGray(x, y, color.Gray{Y: 0})
		}
	}

	raw := image.Rect(50, 40, 130, 65)
	got := ExpandCropBoxToInk(gray, raw, 215, 6, 6, 4, 18, 120)
	if got.Min.Y > 25 || got.Max.Y < 85 {
		t.Fatalf("expected expanded Y to include [25,85], got %v", got)
	}
	if got.Min.Y < 18 {
		t.Fatalf("expected minYLimit=18 to prevent absorbing neighbor Latin line, got %v", got)
	}
	if got.Min.X > 40 || got.Max.X < 150 {
		t.Fatalf("expected expanded X to include [40,150], got %v", got)
	}
}
