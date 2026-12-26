package pdf

import (
	"image"
	"image/color"
	"testing"

	"pdf2epub-go/internal/models"
)

func TestExtractLinesFromXMLMergesBaselineSpans(t *testing.T) {
	xp := xmlPage{
		Number: 2,
		Width:  600,
		Height: 900,
		FontSpecs: []xmlFontSpec{
			{ID: "2", Size: 12, Family: "Serif"},
			{ID: "3", Size: 12, Family: "Serif-Bold"},
			{ID: "4", Size: 12, Family: "Serif-Italic"},
		},
		Texts: []xmlText{
			{Top: 100, Left: 50, Width: 70, Height: 14, Font: "2", Inner: "Membaca "},
			{Top: 100, Left: 122, Width: 55, Height: 14, Font: "4", Inner: "<i>Originals</i>"},
			{Top: 100, Left: 179, Width: 110, Height: 14, Font: "2", Inner: " sangat menarik."},
			{Top: 125, Left: 50, Width: 140, Height: 14, Font: "3", Inner: "<b>—Seth Godin,</b>"},
			{Top: 125, Left: 196, Width: 50, Height: 14, Font: "4", Inner: "<i>Linchpin</i>"},
		},
	}

	lines, chars := extractLinesFromXML(xp)
	if len(lines) != 2 {
		t.Fatalf("expected 2 merged lines, got %d: %+v", len(lines), lines)
	}
	if lines[0].Text != "Membaca Originals sangat menarik." {
		t.Fatalf("unexpected line 0: %q", lines[0].Text)
	}
	if len(lines[0].Spans) != 3 || !lines[0].Spans[1].Italic {
		t.Fatalf("expected 3 spans with italic middle span, got %+v", lines[0].Spans)
	}
	if lines[1].Text != "—Seth Godin, Linchpin" {
		t.Fatalf("unexpected line 1: %q", lines[1].Text)
	}
	if chars <= 0 {
		t.Fatalf("expected positive char count, got %d", chars)
	}
}

func TestClusterImageBoxesMergesTilesAndFiltersNoise(t *testing.T) {
	imgs := []xmlImage{
		// Two adjacent tiles forming one illustration
		{Top: 100, Left: 50, Width: 200, Height: 150},
		{Top: 100, Left: 252, Width: 200, Height: 150},
		// Tiny decorative noise
		{Top: 800, Left: 300, Width: 10, Height: 10},
		// Separate figure further down
		{Top: 500, Left: 80, Width: 240, Height: 180},
	}
	boxes := clusterImageBoxes(imgs, 600, 900)
	if len(boxes) != 2 {
		t.Fatalf("expected 2 clustered boxes, got %d: %+v", len(boxes), boxes)
	}
	if boxes[0].X0 != 50 || boxes[0].X1 != 452 || boxes[0].Y0 != 100 || boxes[0].Y1 != 250 {
		t.Fatalf("unexpected merged box 0: %+v", boxes[0])
	}
	if boxes[1].Y0 != 500 || boxes[1].Y1 != 680 {
		t.Fatalf("unexpected box 1: %+v", boxes[1])
	}
}

func TestExtractLinesFromXMLDropsCroppedOutText(t *testing.T) {
	xp := xmlPage{
		Number: 2,
		Width:  622,
		Height: 947,
		FontSpecs: []xmlFontSpec{
			{ID: "1", Size: 12, Family: "Serif"},
			{ID: "5", Size: 10, Family: "Sans"},
		},
		Texts: []xmlText{
			// Cropped left watermark (negative left, width 0)
			{Top: 920, Left: -1, Width: 0, Height: 11, Font: "5", Inner: "www.facebook.com/indonesiapustaka"},
			// Cropped bottom watermark (top >= page height)
			{Top: 950, Left: 14, Width: 0, Height: 11, Font: "5", Inner: "www.facebook.com/indonesiapustaka"},
			// Mostly clipped horizontal text outside left edge
			{Top: 100, Left: -80, Width: 100, Height: 14, Font: "1", Inner: "Cropped"},
			// Normal visible body line
			{Top: 100, Left: 60, Width: 400, Height: 14, Font: "1", Inner: "Kalimat isi yang tetap tampil."},
		},
	}

	lines, _ := extractLinesFromXML(xp)
	if len(lines) != 1 {
		t.Fatalf("expected 1 visible line after crop filtering, got %d: %+v", len(lines), lines)
	}
	if lines[0].Text != "Kalimat isi yang tetap tampil." {
		t.Fatalf("unexpected visible line: %q", lines[0].Text)
	}
}

func TestExpandPanelToConnectedInk(t *testing.T) {
	gray := image.NewGray(image.Rect(0, 0, 200, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 200; x++ {
			gray.SetGray(x, y, color.Gray{Y: 255})
		}
	}
	// Simulated attached dark vector sidebar on the left (x=30..80, y=50..150)
	for y := 50; y < 150; y++ {
		for x := 30; x < 150; x++ {
			gray.SetGray(x, y, color.Gray{Y: 80})
		}
	}
	// Neighboring body line separated by a white gutter
	for y := 20; y < 28; y++ {
		for x := 30; x < 150; x++ {
			gray.SetGray(x, y, color.Gray{Y: 40})
		}
	}
	// Initial raster box only covers the right half (x=80..150, y=50..150)
	got := expandPanelToConnectedInk(gray, image.Rect(80, 50, 150, 150))
	if got.Min.X > 30 || got.Max.X < 150 {
		t.Fatalf("expected panel to expand left to include vector column x=30..150, got %v", got)
	}
	if got.Min.Y < 40 {
		t.Fatalf("panel expanded across white gutter into body text at y=20..28: %v", got)
	}
}

func TestSplitSubAndFullPageImages(t *testing.T) {
	imgs := []xmlImage{
		// Full-page transparent watermark overlay
		{Top: 0, Left: 0, Width: 575, Height: 851, Src: "doc-16_1.png"},
		// Embedded house floorplan illustration
		{Top: 374, Left: 72, Width: 423, Height: 314, Src: "doc-16_2.jpg"},
	}
	sub, hasFull := splitSubAndFullPageImages(imgs, 574, 851)
	if !hasFull {
		t.Fatalf("expected hasFull=true for full-page overlay")
	}
	if len(sub) != 1 {
		t.Fatalf("expected 1 sub-page image, got %d: %+v", len(sub), sub)
	}
	if sub[0].Src != "doc-16_2.jpg" {
		t.Fatalf("expected doc-16_2.jpg, got %s", sub[0].Src)
	}
	panels := clusterImageBoxes(sub, 574, 851)
	if len(panels) != 1 {
		t.Fatalf("expected 1 clustered floorplan panel, got %d", len(panels))
	}
	if panels[0].X0 != 72 || panels[0].Y0 != 374 {
		t.Fatalf("unexpected panel coords: %+v", panels[0])
	}
}

func TestIsDarkIllustrationPage(t *testing.T) {
	// Black-background floorplan (12% white/gray lines)
	darkDiag := image.NewGray(image.Rect(0, 0, 100, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 100; x++ {
			darkDiag.SetGray(x, y, color.Gray{Y: 5})
		}
	}
	for y := 20; y < 40; y++ {
		for x := 20; x < 80; x++ {
			darkDiag.SetGray(x, y, color.Gray{Y: 220})
		}
	}
	if !isDarkIllustrationPage(darkDiag) {
		t.Fatalf("expected dark floorplan page to return true")
	}

	// Normal white page
	whitePage := image.NewGray(image.Rect(0, 0, 100, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 100; x++ {
			whitePage.SetGray(x, y, color.Gray{Y: 250})
		}
	}
	if isDarkIllustrationPage(whitePage) {
		t.Fatalf("expected white page to return false")
	}

	// Nearly solid black divider page (0.5% non-dark)
	solidBlack := image.NewGray(image.Rect(0, 0, 100, 100))
	if isDarkIllustrationPage(solidBlack) {
		t.Fatalf("expected solid black page to return false")
	}
}

func TestMergeOCRSameBaselineDialogue(t *testing.T) {
	lines := []models.TextLine{
		// Left column speaker labels emitted first by Tesseract --psm 3
		{Text: "Aku", BBox: models.BBox{X0: 128, Y0: 121, X1: 177, Y1: 142}, Source: "ocr"},
		{Text: "Kurihara", BBox: models.BBox{X0: 129, Y0: 194, X1: 234, Y1: 214}, Source: "ocr"},
		// Right column ": speech" lines emitted later in a separate block
		{Text: ": Ada dua pintu masuk.", BBox: models.BBox{X0: 257, Y0: 121, X1: 844, Y1: 148}, Source: "ocr"},
		{Text: "maksudnya pintu rangkap?", BBox: models.BBox{X0: 270, Y0: 158, X1: 654, Y1: 185}, Source: "ocr"},
		{Text: ": Itu dia.", BBox: models.BBox{X0: 257, Y0: 194, X1: 842, Y1: 221}, Source: "ocr"},
	}
	got := mergeOCRSameBaselineDialogue(lines)
	if len(got) != 3 {
		t.Fatalf("expected 3 merged lines, got %d: %+v", len(got), got)
	}
	if got[0].Text != "Aku: Ada dua pintu masuk." {
		t.Fatalf("unexpected line 0: %q", got[0].Text)
	}
	if got[1].Text != "maksudnya pintu rangkap?" {
		t.Fatalf("unexpected line 1: %q", got[1].Text)
	}
	if got[2].Text != "Kurihara: Itu dia." {
		t.Fatalf("unexpected line 2: %q", got[2].Text)
	}
}
