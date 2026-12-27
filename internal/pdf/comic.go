package pdf

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"

	"pdf2epub-go/internal/layout"
	"pdf2epub-go/internal/models"
)

const maxComicEntryBytes = 32 << 20 // 32 MB per image entry guard

// ComicInfo holds basic metadata for a comic archive upload.
type ComicInfo struct {
	PageCount int
	Format    string
}

// IsComicArchive reports whether path has a supported comic archive extension.
func IsComicArchive(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".cbz", ".cbr", ".cb7", ".cbt":
		return true
	default:
		return false
	}
}

func isComicImageName(name string) bool {
	clean := strings.ReplaceAll(name, "\\", "/")
	if strings.HasPrefix(clean, "__MACOSX/") || strings.Contains(clean, "/__MACOSX/") {
		return false
	}
	base := filepath.Base(clean)
	if base == "" || base == "." || base == ".." || strings.HasPrefix(base, ".") || strings.HasPrefix(base, "._") {
		return false
	}
	switch strings.ToLower(filepath.Ext(base)) {
	case ".jpg", ".jpeg", ".png", ".gif", ".webp", ".bmp":
		return true
	default:
		return false
	}
}

// InspectComic validates a comic archive and counts its image pages.
func InspectComic(comicPath string) (*ComicInfo, error) {
	ext := strings.ToLower(filepath.Ext(comicPath))
	switch ext {
	case ".cbz":
		zr, err := zip.OpenReader(comicPath)
		if err != nil {
			return nil, fmt.Errorf("file CBZ tidak valid: %w", err)
		}
		defer zr.Close()
		count := 0
		for _, f := range zr.File {
			if f.FileInfo().IsDir() {
				continue
			}
			if isComicImageName(f.Name) {
				count++
			}
		}
		return &ComicInfo{PageCount: count, Format: "cbz"}, nil
	case ".cbt":
		f, err := os.Open(comicPath)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		tr := tar.NewReader(f)
		count := 0
		for {
			hdr, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("file CBT tidak valid: %w", err)
			}
			if hdr.Typeflag == tar.TypeReg && isComicImageName(hdr.Name) {
				count++
			}
		}
		return &ComicInfo{PageCount: count, Format: "cbt"}, nil
	case ".cbr", ".cb7":
		tmpDir, err := os.MkdirTemp("", "pdf2epub-comic-inspect-*")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(tmpDir)
		entries, err := extractExternalComic(comicPath, tmpDir)
		if err != nil {
			return nil, err
		}
		return &ComicInfo{PageCount: len(entries), Format: strings.TrimPrefix(ext, ".")}, nil
	default:
		return nil, fmt.Errorf("format komik tidak didukung: %s", ext)
	}
}

// AnalyzeComic extracts images from a CBZ/CBR/CB7/CBT archive in natural order and
// returns a DocumentData where every page is embedded as a DisplayOnly image (no OCR).
func AnalyzeComic(
	comicPath string,
	opts models.ConvertOptions,
	progress ProgressFn,
	isCancelled IsCancelledFn,
) (*models.DocumentData, error) {
	tmpDir, err := os.MkdirTemp("", "pdf2epub-comic-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	ext := strings.ToLower(filepath.Ext(comicPath))
	var imgPaths []string
	switch ext {
	case ".cbz":
		imgPaths, err = extractCBZ(comicPath, tmpDir)
	case ".cbt":
		imgPaths, err = extractCBT(comicPath, tmpDir)
	case ".cbr", ".cb7":
		imgPaths, err = extractExternalComic(comicPath, tmpDir)
	default:
		return nil, fmt.Errorf("format komik tidak didukung: %s", ext)
	}
	if err != nil {
		return nil, err
	}
	if len(imgPaths) == 0 {
		return nil, fmt.Errorf("arsip komik tidak berisi gambar halaman yang valid")
	}

	sort.Slice(imgPaths, func(i, j int) bool {
		return naturalLess(imgPaths[i], imgPaths[j])
	})

	totalPages := len(imgPaths)
	stem := strings.TrimSuffix(filepath.Base(comicPath), filepath.Ext(comicPath))
	doc := &models.DocumentData{
		SourcePath: comicPath,
		Metadata: models.DocumentMetadata{
			Title:    stem,
			Language: "id",
		},
		Backend: "comic-" + strings.TrimPrefix(ext, "."),
		Stats: map[string]any{
			"page_count":             totalPages,
			"ocr_pages":              0,
			"ocr_failed_pages":       0,
			"removed_page_numbers":   0,
			"footnotes_count":        0,
			"headings_count":         0,
			"content_images_count":   0,
			"display_pages_count":    0,
			"non_latin_image_blocks": 0,
			"center_image_blocks":    0,
			"excluded_pages_count":   0,
			"blank_pages_count":      0,
		},
	}

	if opts.ExternalCoverPath != "" {
		if raw, err := os.ReadFile(opts.ExternalCoverPath); err == nil && len(raw) > 0 {
			mt := "image/jpeg"
			cExt := ".jpg"
			if strings.HasPrefix(strings.ToLower(opts.ExternalCoverPath), "png") || bytes.HasPrefix(raw, []byte{0x89, 0x50, 0x4E, 0x47}) {
				mt = "image/png"
				cExt = ".png"
			}
			doc.Cover = &models.ImageAsset{
				ID:        "cover",
				Filename:  "cover" + cExt,
				MediaType: mt,
				Data:      raw,
			}
		}
	}

	excludeSet := layout.ParsePageSelection(opts.ExcludePages, totalPages)
	workers := opts.Workers
	if workers < 1 {
		workers = 1
	} else if workers > 8 {
		workers = 8
	}

	type comicResult struct {
		hasPage  bool
		page     models.PageData
		excluded bool
		blank    bool
	}
	results := make([]comicResult, totalPages)
	var done int64
	var wg sync.WaitGroup
	jobs := make(chan int, totalPages)
	for i := 0; i < totalPages; i++ {
		jobs <- i
	}
	close(jobs)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if isCancelled != nil && isCancelled() {
					return
				}
				p := idx + 1
				var res comicResult
				if excludeSet[p] {
					res.excluded = true
					results[idx] = res
					cur := int(atomic.AddInt64(&done, 1))
					if progress != nil {
						progress(fmt.Sprintf("Memproses halaman komik %d/%d...", cur, totalPages), cur, totalPages)
					}
					continue
				}
				asset, isBlank, err := encodeComicPage(imgPaths[idx], p, opts, tmpDir)
				if err == nil {
					if isBlank {
						res.blank = true
					} else if asset != nil {
						res.hasPage = true
						res.page = models.PageData{
							PageNumber:  p,
							DisplayOnly: true,
							DisplayImg:  asset,
						}
					}
				}
				results[idx] = res
				cur := int(atomic.AddInt64(&done, 1))
				if progress != nil {
					progress(fmt.Sprintf("Memproses halaman komik %d/%d...", cur, totalPages), cur, totalPages)
				}
			}
		}()
	}
	wg.Wait()

	if isCancelled != nil && isCancelled() {
		return nil, fmt.Errorf("konversi dibatalkan")
	}

	var excludedCnt, blankCnt, displayCnt int
	var pages []models.PageData
	for _, res := range results {
		if res.excluded {
			excludedCnt++
			continue
		}
		if res.blank {
			blankCnt++
			continue
		}
		if res.hasPage {
			pages = append(pages, res.page)
			displayCnt++
		}
	}

	if doc.Cover == nil && opts.CoverFromFirstPage && len(pages) > 0 && pages[0].DisplayImg != nil {
		first := pages[0].DisplayImg
		doc.Cover = &models.ImageAsset{
			ID:        "cover",
			Filename:  "cover.jpg",
			MediaType: first.MediaType,
			Data:      first.Data,
			Width:     first.Width,
			Height:    first.Height,
		}
		if len(pages) > 1 {
			pages = pages[1:]
		}
	}

	doc.Pages = pages
	doc.Stats["excluded_pages_count"] = excludedCnt
	doc.Stats["blank_pages_count"] = blankCnt
	doc.Stats["display_pages_count"] = displayCnt
	return doc, nil
}

func encodeComicPage(srcPath string, pageNum int, opts models.ConvertOptions, tmpDir string) (*models.ImageAsset, bool, error) {
	img, err := decodeImageWithFallback(srcPath, tmpDir)
	if err != nil {
		return nil, false, err
	}
	if opts.RemoveBlankPages && layout.IsBlankImage(img) {
		return nil, true, nil
	}
	quality := opts.ImageQuality
	if quality <= 0 {
		quality = 82
	}
	data, sha, w, h, err := layout.CropAndEncodeJPEG(img, img.Bounds(), quality)
	if err != nil {
		return nil, false, err
	}
	return &models.ImageAsset{
		ID:        fmt.Sprintf("disp_p%d", pageNum),
		Filename:  fmt.Sprintf("page_%d.jpg", pageNum),
		MediaType: "image/jpeg",
		Data:      data,
		Width:     w,
		Height:    h,
		SHA256:    sha,
		Alt:       fmt.Sprintf("Halaman %d", pageNum),
	}, false, nil
}

func decodeImageWithFallback(srcPath, tmpDir string) (image.Image, error) {
	f, err := os.Open(srcPath)
	if err == nil {
		img, _, decErr := image.Decode(f)
		_ = f.Close()
		if decErr == nil {
			return img, nil
		}
	}
	// Try external converter for WebP/BMP if installed.
	outPNG := filepath.Join(tmpDir, fmt.Sprintf("conv_%s.png", filepath.Base(srcPath)))
	defer os.Remove(outPNG)
	if strings.EqualFold(filepath.Ext(srcPath), ".webp") && hasBin("dwebp") {
		if cmd := exec.Command("dwebp", srcPath, "-o", outPNG); cmd.Run() == nil {
			if cf, err := os.Open(outPNG); err == nil {
				img, _, decErr := image.Decode(cf)
				_ = cf.Close()
				if decErr == nil {
					return img, nil
				}
			}
		}
	}
	if hasBin("magick") {
		if cmd := exec.Command("magick", srcPath, outPNG); cmd.Run() == nil {
			if cf, err := os.Open(outPNG); err == nil {
				img, _, decErr := image.Decode(cf)
				_ = cf.Close()
				if decErr == nil {
					return img, nil
				}
			}
		}
	}
	return nil, fmt.Errorf("gagal membaca gambar %s", filepath.Base(srcPath))
}

func safeExtractTarget(root, entryName string) (string, error) {
	clean := filepath.Clean(strings.ReplaceAll(entryName, "\\", "/"))
	if filepath.IsAbs(clean) || strings.HasPrefix(clean, "..") || strings.Contains(clean, "../") {
		return "", fmt.Errorf("entry arsip tidak aman: %s", entryName)
	}
	target := filepath.Join(root, clean)
	rel, err := filepath.Rel(root, target)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("entry arsip di luar folder tujuan: %s", entryName)
	}
	return target, nil
}

func extractCBZ(comicPath, dstDir string) ([]string, error) {
	zr, err := zip.OpenReader(comicPath)
	if err != nil {
		return nil, fmt.Errorf("gagal membuka CBZ: %w", err)
	}
	defer zr.Close()
	var out []string
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || !isComicImageName(f.Name) {
			continue
		}
		target, err := safeExtractTarget(dstDir, f.Name)
		if err != nil {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			continue
		}
		wf, err := os.Create(target)
		if err != nil {
			_ = rc.Close()
			continue
		}
		_, copyErr := io.Copy(wf, io.LimitReader(rc, maxComicEntryBytes))
		_ = rc.Close()
		_ = wf.Close()
		if copyErr == nil {
			out = append(out, target)
		}
	}
	return out, nil
}

func extractCBT(comicPath, dstDir string) ([]string, error) {
	f, err := os.Open(comicPath)
	if err != nil {
		return nil, fmt.Errorf("gagal membuka CBT: %w", err)
	}
	defer f.Close()
	tr := tar.NewReader(f)
	var out []string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("gagal membaca CBT: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg || !isComicImageName(hdr.Name) {
			continue
		}
		target, err := safeExtractTarget(dstDir, hdr.Name)
		if err != nil {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			continue
		}
		wf, err := os.Create(target)
		if err != nil {
			continue
		}
		_, copyErr := io.Copy(wf, io.LimitReader(tr, maxComicEntryBytes))
		_ = wf.Close()
		if copyErr == nil {
			out = append(out, target)
		}
	}
	return out, nil
}

func extractExternalComic(comicPath, dstDir string) ([]string, error) {
	ext := strings.ToLower(filepath.Ext(comicPath))
	var cmd *exec.Cmd
	switch {
	case hasBin("7z"):
		cmd = exec.Command("7z", "x", "-y", "-o"+dstDir, comicPath)
	case hasBin("7za") && ext == ".cb7":
		cmd = exec.Command("7za", "x", "-y", "-o"+dstDir, comicPath)
	case hasBin("unrar") && ext == ".cbr":
		cmd = exec.Command("unrar", "x", "-y", "-inul", comicPath, dstDir+string(os.PathSeparator))
	case hasBin("unar"):
		cmd = exec.Command("unar", "-f", "-q", "-o", dstDir, comicPath)
	case hasBin("bsdtar"):
		cmd = exec.Command("bsdtar", "-xf", comicPath, "-C", dstDir)
	default:
		if ext == ".cbr" {
			return nil, fmt.Errorf("format CBR membutuhkan salah satu tool sistem: unrar, 7z, unar, atau bsdtar")
		}
		return nil, fmt.Errorf("format CB7 membutuhkan salah satu tool sistem: 7z, 7za, unar, atau bsdtar")
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("gagal mengekstrak arsip komik (%s): %s", strings.TrimPrefix(ext, "."), msg)
	}
	var imgs []string
	_ = filepath.WalkDir(dstDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(dstDir, p)
		if rerr != nil {
			return nil
		}
		if isComicImageName(rel) {
			imgs = append(imgs, p)
		}
		return nil
	})
	return imgs, nil
}

// naturalLess sorts strings with embedded numbers numerically (e.g. page2 < page10).
func naturalLess(a, b string) bool {
	ra, rb := []rune(strings.ToLower(a)), []rune(strings.ToLower(b))
	ia, ib := 0, 0
	for ia < len(ra) && ib < len(rb) {
		if unicode.IsDigit(ra[ia]) && unicode.IsDigit(rb[ib]) {
			ja, jb := ia, ib
			for ja < len(ra) && unicode.IsDigit(ra[ja]) {
				ja++
			}
			for jb < len(rb) && unicode.IsDigit(rb[jb]) {
				jb++
			}
			na := strings.TrimLeft(string(ra[ia:ja]), "0")
			nb := strings.TrimLeft(string(rb[ib:jb]), "0")
			if len(na) != len(nb) {
				return len(na) < len(nb)
			}
			if na != nb {
				return na < nb
			}
			if ja-ia != jb-ib {
				return ja-ia < jb-ib
			}
			ia, ib = ja, jb
			continue
		}
		if ra[ia] != rb[ib] {
			return ra[ia] < rb[ib]
		}
		ia++
		ib++
	}
	return len(ra) < len(rb)
}
