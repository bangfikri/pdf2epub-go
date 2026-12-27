package pdf

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"

	"pdf2epub-go/internal/models"
)

func makeTestJPEG(c color.RGBA) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 80, 120))
	for y := 0; y < 120; y++ {
		for x := 0; x < 80; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	_ = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85})
	return buf.Bytes()
}

func TestNaturalLess(t *testing.T) {
	if !naturalLess("page2.jpg", "page10.jpg") {
		t.Fatal("expected page2.jpg < page10.jpg")
	}
	if !naturalLess("ch1_01.png", "ch1_002.png") {
		t.Fatal("expected ch1_01.png < ch1_002.png")
	}
	if naturalLess("page10.jpg", "page2.jpg") {
		t.Fatal("expected page10.jpg not < page2.jpg")
	}
}

func TestCBZAndCBTInspectAnalyze(t *testing.T) {
	dir := t.TempDir()
	imgBytes := makeTestJPEG(color.RGBA{200, 120, 60, 255})

	// Build CBZ
	cbzPath := filepath.Join(dir, "manga.cbz")
	cf, err := os.Create(cbzPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(cf)
	for _, name := range []string{"page10.jpg", "page2.jpg", "page1.jpg", "__MACOSX/._page1.jpg", "info.txt"} {
		w, _ := zw.Create(name)
		if name == "info.txt" {
			_, _ = w.Write([]byte("ignore me"))
		} else {
			_, _ = w.Write(imgBytes)
		}
	}
	_ = zw.Close()
	_ = cf.Close()

	info, err := InspectComic(cbzPath)
	if err != nil {
		t.Fatalf("InspectComic CBZ failed: %v", err)
	}
	if info.PageCount != 3 || info.Format != "cbz" {
		t.Fatalf("expected 3 cbz pages, got %+v", info)
	}

	opts := models.ConvertOptions{
		CoverFromFirstPage: true,
		ImageQuality:       80,
		Workers:            2,
		ExcludePages:       "3",
	}
	doc, err := AnalyzeComic(cbzPath, opts, nil, nil)
	if err != nil {
		t.Fatalf("AnalyzeComic CBZ failed: %v", err)
	}
	if doc.Cover == nil {
		t.Fatal("expected cover from first page")
	}
	if len(doc.Pages) != 1 {
		t.Fatalf("expected 1 body page after cover+exclude, got %d", len(doc.Pages))
	}

	// Build CBT
	cbtPath := filepath.Join(dir, "comic.cbt")
	tf, err := os.Create(cbtPath)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(tf)
	for _, name := range []string{"01.jpg", "02.jpg"} {
		_ = tw.WriteHeader(&tar.Header{Name: name, Mode: 0644, Size: int64(len(imgBytes))})
		_, _ = tw.Write(imgBytes)
	}
	_ = tw.Close()
	_ = tf.Close()

	tInfo, err := InspectComic(cbtPath)
	if err != nil {
		t.Fatalf("InspectComic CBT failed: %v", err)
	}
	if tInfo.PageCount != 2 || tInfo.Format != "cbt" {
		t.Fatalf("expected 2 cbt pages, got %+v", tInfo)
	}
}
