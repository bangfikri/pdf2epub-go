package pdf

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"html"
	"image"
	_ "image/png"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"pdf2epub-go/internal/layout"
	"pdf2epub-go/internal/models"
)

// ProgressFn reports stage, current step, and total steps.
type ProgressFn func(stage string, current, total int)

// IsCancelledFn returns true when the caller cancels conversion.
type IsCancelledFn func() bool

type xmlPDF2XML struct {
	Pages []xmlPage `xml:"page"`
}

type xmlPage struct {
	Number    int           `xml:"number,attr"`
	Width     float64       `xml:"width,attr"`
	Height    float64       `xml:"height,attr"`
	FontSpecs []xmlFontSpec `xml:"fontspec"`
	Texts     []xmlText     `xml:"text"`
	Images    []xmlImage    `xml:"image"`
}

type xmlFontSpec struct {
	ID     string  `xml:"id,attr"`
	Size   float64 `xml:"size,attr"`
	Family string  `xml:"family,attr"`
}

type xmlText struct {
	Top    float64 `xml:"top,attr"`
	Left   float64 `xml:"left,attr"`
	Width  float64 `xml:"width,attr"`
	Height float64 `xml:"height,attr"`
	Font   string  `xml:"font,attr"`
	Inner  string  `xml:",innerxml"`
}

type xmlImage struct {
	Top    float64 `xml:"top,attr"`
	Left   float64 `xml:"left,attr"`
	Width  float64 `xml:"width,attr"`
	Height float64 `xml:"height,attr"`
	Src    string  `xml:"src,attr"`
}

// Analyze extracts pages, runs OCR fallback when needed, extracts embedded content
// images/panels, and crops non-Latin/center blocks using ExpandCropBoxToInk.
func Analyze(
	pdfPath string,
	opts models.ConvertOptions,
	progress ProgressFn,
	isCancelled IsCancelledFn,
) (*models.DocumentData, error) {
	if !hasBin("pdfinfo") || !hasBin("pdftohtml") || !hasBin("pdftoppm") {
		return nil, fmt.Errorf("poppler-utils (pdfinfo, pdftohtml, pdftoppm) belum terpasang")
	}
	info, err := InspectPDF(pdfPath)
	if err != nil {
		return nil, err
	}
	totalPages := info.PageCount
	if totalPages <= 0 {
		return nil, fmt.Errorf("PDF tidak memiliki halaman")
	}

	fallbackStem := strings.TrimSuffix(filepath.Base(pdfPath), filepath.Ext(pdfPath))
	title := strings.TrimSpace(info.Metadata["title"])
	if opts.UseSourceFilename || title == "" {
		title = fallbackStem
	}

	doc := &models.DocumentData{
		SourcePath: pdfPath,
		Metadata: models.DocumentMetadata{
			Title:    title,
			Author:   info.Metadata["author"],
			Subject:  info.Metadata["subject"],
			Language: "id",
			Creator:  info.Metadata["creator"],
			Producer: info.Metadata["producer"],
		},
		Backend: "poppler",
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

	// External cover or first-page cover
	if opts.ExternalCoverPath != "" {
		if raw, err := os.ReadFile(opts.ExternalCoverPath); err == nil && len(raw) > 0 {
			mt := "image/jpeg"
			ext := ".jpg"
			if strings.HasSuffix(strings.ToLower(opts.ExternalCoverPath), ".png") {
				mt = "image/png"
				ext = ".png"
			}
			doc.Cover = &models.ImageAsset{
				ID:        "cover",
				Filename:  "cover" + ext,
				MediaType: mt,
				Data:      raw,
			}
		}
	}

	tmpDir, err := os.MkdirTemp("", "pdf2epub-work-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	// Always extract digital text layout fast with -i (no disk image writes, never times out).
	// When ExtractImages is true, detect pages with embedded images via `pdfimages -list`
	// and fetch `<image>` bounding boxes per page inside workers so huge scanned PDFs
	// (200+ pages) never hit pdftohtml's global timeout or silently fall back to -i.
	usePerPageImages := !opts.AllPagesAsImage && opts.ExtractImages && hasBin("pdfimages")
	var needsXMLImages map[int]bool
	var xmlPages []xmlPage
	var xmlOutline []models.HeadingEntry
	if !opts.AllPagesAsImage {
		if usePerPageImages {
			if detected, detErr := detectImagePagesViaPDFImages(pdfPath); detErr == nil {
				needsXMLImages = detected
			} else {
				usePerPageImages = false
			}
		}
		xmlPages, xmlOutline, err = parsePDFToHTMLXML(pdfPath, opts.ExtractImages && !usePerPageImages, tmpDir, totalPages)
		if err != nil {
			xmlPages = nil
		}
		if len(xmlOutline) > 0 {
			doc.TOC = xmlOutline
		} else {
			doc.TOC = extractOutlineMutoolFallback(pdfPath, totalPages)
		}
	} else {
		doc.TOC = ExtractOutline(pdfPath, totalPages)
	}
	doc.Stats["headings_count"] = len(doc.TOC)
	pageXMLMap := make(map[int]xmlPage, len(xmlPages))
	for _, xp := range xmlPages {
		pageXMLMap[xp.Number] = xp
	}

	excludeSet := layout.ParsePageSelection(opts.ExcludePages, totalPages)
	imageOnlySet := layout.ParsePageSelection(opts.ImageOnlyPages, totalPages)

	var ocrPages, blankPages, excludedPages, displayPages, nonLatinBlocks, centerBlocks int

	panelDPI := opts.DisplayPageDPI
	if panelDPI <= 0 {
		panelDPI = 150
	} else if !opts.AllPagesAsImage && panelDPI > 200 {
		panelDPI = 200
	} else if panelDPI > 300 {
		panelDPI = 300
	} else if panelDPI < 100 {
		panelDPI = 100
	}

	type pageResult struct {
		hasPage      bool
		page         models.PageData
		excluded     bool
		blank        bool
		display      bool
		usedOCR      bool
		nonLatinCnt  int
		centerCnt    int
	}

	processPage := func(p int) pageResult {
		var res pageResult
		if excludeSet[p] {
			res.excluded = true
			return res
		}

		page := models.PageData{PageNumber: p}
		xp, hasXP := pageXMLMap[p]
		if hasXP {
			page.Width = xp.Width
			page.Height = xp.Height
		}

		// Force full-page image when all-pages-as-image mode is active or page is listed
		if opts.AllPagesAsImage || imageOnlySet[p] {
			if img, err := renderPageImage(pdfPath, p, panelDPI, tmpDir); err == nil {
				if opts.RemoveBlankPages && layout.IsBlankImage(img) {
					res.blank = true
					return res
				}
				if data, sha, w, h, err := layout.CropAndEncodeJPEG(img, img.Bounds(), opts.ImageQuality); err == nil {
					page.DisplayOnly = true
					page.DisplayImg = &models.ImageAsset{
						ID:        fmt.Sprintf("disp_p%d", p),
						Filename:  fmt.Sprintf("page_%d.jpg", p),
						MediaType: "image/jpeg",
						Data:      data,
						Width:     w,
						Height:    h,
						SHA256:    sha,
						Alt:       fmt.Sprintf("Halaman %d", p),
					}
					res.hasPage = true
					res.display = true
					res.page = page
					return res
				}
			}
		}

		// Build digital lines from XML (merging spans on the same baseline)
		var lines []models.TextLine
		var charCount int
		if hasXP {
			lines, charCount = extractLinesFromXML(xp)
		}

		// Fetch embedded <image> bounding boxes lazily per page when using pdfimages -list.
		xpImages := xp.Images
		if usePerPageImages && needsXMLImages[p] {
			if pxImgs, pxW, pxH, pxErr := parsePageXMLImages(pdfPath, p, tmpDir); pxErr == nil {
				xpImages = pxImgs
				if page.Width <= 0 && pxW > 0 {
					page.Width = pxW
				}
				if page.Height <= 0 && pxH > 0 {
					page.Height = pxH
				}
			}
		}

		// Separate full-page overlay/background images (e.g. transparent watermarks
		// or full-page scan backgrounds) from sub-page embedded illustrations/floorplans
		// so full-page PNG overlays never swallow distinct content images.
		xmlW, xmlH := page.Width, page.Height
		var imgPanels []models.BBox
		var hasFullPageImage bool
		if opts.ExtractImages && len(xpImages) > 0 && xmlW > 0 && xmlH > 0 {
			var subImages []xmlImage
			subImages, hasFullPageImage = splitSubAndFullPageImages(xpImages, xmlW, xmlH)
			if len(subImages) > 0 {
				imgPanels = clusterImageBoxes(subImages, xmlW, xmlH)
			}
		}

		// Run OCR whenever a page has no meaningful digital text layer (< 35 chars),
		// even if it contains a full-page scanned background image or embedded floorplans!
		// Only skip OCR for pages that contain solely non-full-page diagrams/panels.
		needOCR := opts.OCREnabled && charCount < 35 && hasBin("tesseract") && (len(imgPanels) == 0 || hasFullPageImage)
		var renderedImg image.Image
		ensureImage := func(dpi int) image.Image {
			if renderedImg != nil {
				return renderedImg
			}
			if img, err := renderPageImage(pdfPath, p, dpi, tmpDir); err == nil {
				renderedImg = img
			}
			return renderedImg
		}

		ocrProducedText := false
		if needOCR {
			img := ensureImage(opts.OCRDPI)
			if img != nil && opts.RemoveBlankPages && layout.IsBlankImage(img) {
				res.blank = true
				return res
			}
			// Preserve dark-background illustration/diagram pages (e.g. white-line floorplans
			// on a solid black background) as full-page images instead of OCR-ing room labels.
			if img != nil && opts.ExtractImages && hasFullPageImage && len(imgPanels) == 0 && isDarkIllustrationPage(img) {
				if data, sha, w, h, err := layout.CropAndEncodeJPEG(img, img.Bounds(), opts.ImageQuality); err == nil {
					page.DisplayOnly = true
					page.DisplayImg = &models.ImageAsset{
						ID:        fmt.Sprintf("disp_p%d", p),
						Filename:  fmt.Sprintf("page_%d.jpg", p),
						MediaType: "image/jpeg",
						Data:      data,
						Width:     w,
						Height:    h,
						SHA256:    sha,
						Alt:       fmt.Sprintf("Ilustrasi halaman %d", p),
					}
					res.hasPage = true
					res.display = true
					res.page = page
					return res
				}
			}
			if img != nil {
				ocrLines, err := runTesseractTSV(img, p, opts.OCRLanguages, tmpDir)
				ocrChars := 0
				for _, ol := range ocrLines {
					ocrChars += len([]rune(strings.TrimSpace(ol.Text)))
				}
				if err == nil && len(ocrLines) > 0 && ocrChars >= 20 {
					lines = ocrLines
					res.usedOCR = true
					ocrProducedText = true
					page.UsedOCR = true
					// OCR TSV coordinates are in rendered pixel space, so match page dimensions to image pixels.
					page.Width = float64(img.Bounds().Dx())
					page.Height = float64(img.Bounds().Dy())
				}
			}
		} else if opts.RemoveBlankPages && charCount == 0 && len(imgPanels) == 0 {
			img := ensureImage(96)
			if img != nil && layout.IsBlankImage(img) {
				res.blank = true
				return res
			}
		}

		// Extract clustered sub-page embedded image panels from the rendered page.
		// Keep real sub-page floorplans/illustrations even when OCR ran on the page!
		if len(imgPanels) > 0 {
			img := ensureImage(panelDPI)
			if img != nil {
				panelsToExtract := imgPanels
				if ocrProducedText && xmlW > 0 && xmlH > 0 && page.Width > 0 && page.Height > 0 {
					sx := page.Width / xmlW
					sy := page.Height / xmlH
					panelsToExtract = make([]models.BBox, len(imgPanels))
					for i, pb := range imgPanels {
						panelsToExtract[i] = models.BBox{
							X0: pb.X0 * sx,
							Y0: pb.Y0 * sy,
							X1: pb.X1 * sx,
							Y1: pb.Y1 * sy,
						}
					}
				}
				var panelAssets []models.ImageAsset
				lines, panelAssets = extractPanelImages(img, page.Width, page.Height, p, lines, panelsToExtract, opts.ImageQuality)
				page.Images = append(page.Images, panelAssets...)
			}
		}

		// Crop non-Latin / garbled-OCR Arabic / centered lines into inline JPEG images
		if (opts.NonLatinAsImage || opts.CenterAlignAsImage) && len(lines) > 0 {
			img := ensureImage(panelDPI)
			if img != nil {
				var nlCount, cCount int
				var specialAssets []models.ImageAsset
				lines, specialAssets, nlCount, cCount = cropSpecialLines(
					img, page.Width, page.Height, p, lines, opts,
				)
				page.Images = append(page.Images, specialAssets...)
				res.nonLatinCnt = nlCount
				res.centerCnt = cCount
			}
		}

		page.Lines = lines
		res.hasPage = true
		res.page = page
		return res
	}

	startPage := 1
	// Render cover from page 1 sequentially before parallel workers start.
	if doc.Cover == nil && opts.CoverFromFirstPage && !excludeSet[1] {
		if img, err := renderPageImage(pdfPath, 1, 140, tmpDir); err == nil {
			if data, sha, w, h, err := layout.CropAndEncodeJPEG(img, img.Bounds(), opts.ImageQuality); err == nil {
				doc.Cover = &models.ImageAsset{
					ID:        "cover",
					Filename:  "cover.jpg",
					MediaType: "image/jpeg",
					Data:      data,
					Width:     w,
					Height:    h,
					SHA256:    sha,
				}
				startPage = 2 // do not duplicate cover inside body flow
				if progress != nil {
					progress(fmt.Sprintf("Menganalisis halaman 1/%d", totalPages), 1, totalPages)
				}
			}
		}
	}

	workers := opts.Workers
	if workers < 1 {
		workers = 1
	} else if workers > 16 {
		workers = 16
	}

	results := make([]pageResult, totalPages+1)
	if workers == 1 || startPage >= totalPages {
		for p := startPage; p <= totalPages; p++ {
			if isCancelled != nil && isCancelled() {
				return nil, fmt.Errorf("konversi dibatalkan oleh pengguna")
			}
			if progress != nil {
				progress(fmt.Sprintf("Menganalisis halaman %d/%d", p, totalPages), p, totalPages)
			}
			results[p] = processPage(p)
		}
	} else {
		jobs := make(chan int, totalPages-startPage+1)
		for p := startPage; p <= totalPages; p++ {
			jobs <- p
		}
		close(jobs)

		var doneCount int64 = int64(startPage - 1)
		var cancelled int32
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for p := range jobs {
					if isCancelled != nil && isCancelled() {
						atomic.StoreInt32(&cancelled, 1)
						return
					}
					results[p] = processPage(p)
					cur := int(atomic.AddInt64(&doneCount, 1))
					if progress != nil {
						progress(fmt.Sprintf("Menganalisis halaman %d/%d (%d worker)", cur, totalPages, workers), cur, totalPages)
					}
				}
			}()
		}
		wg.Wait()
		if atomic.LoadInt32(&cancelled) == 1 || (isCancelled != nil && isCancelled()) {
			return nil, fmt.Errorf("konversi dibatalkan oleh pengguna")
		}
	}

	for p := startPage; p <= totalPages; p++ {
		r := results[p]
		if r.excluded {
			excludedPages++
			continue
		}
		if r.blank {
			blankPages++
			continue
		}
		if r.display {
			displayPages++
		}
		if r.usedOCR {
			ocrPages++
		}
		nonLatinBlocks += r.nonLatinCnt
		centerBlocks += r.centerCnt
		if r.hasPage {
			doc.Pages = append(doc.Pages, r.page)
		}
	}

	doc.Stats["ocr_pages"] = ocrPages
	doc.Stats["blank_pages_count"] = blankPages
	doc.Stats["excluded_pages_count"] = excludedPages
	doc.Stats["display_pages_count"] = displayPages
	doc.Stats["non_latin_image_blocks"] = nonLatinBlocks
	doc.Stats["center_image_blocks"] = centerBlocks
	return doc, nil
}

// detectImagePagesViaPDFImages inspects `pdfimages -list` (fast, does not decode
// pixels) and returns the set of 1-based page numbers that should be queried for
// embedded <image> bounding boxes via per-page pdftohtml.
// Pages with a single full-page jbig2/ccitt scan are skipped so scanned text-only
// pages go straight to OCR without spawning pdftohtml image dumps.
func detectImagePagesViaPDFImages(pdfPath string) (map[int]bool, error) {
	out, err := runOutputTimeout(timeoutQuick, "pdfimages", "-list", pdfPath)
	if err != nil {
		return nil, err
	}
	type imgMeta struct {
		count int
		enc   string
	}
	byPage := make(map[int]imgMeta)
	for _, rawLine := range strings.Split(string(out), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "page") || strings.HasPrefix(line, "---") {
			continue
		}
		fields := strings.Fields(line)
		// Expected columns: page num type width height color comp bpc enc ...
		if len(fields) < 9 {
			continue
		}
		pnum, err := strconv.Atoi(fields[0])
		if err != nil || pnum <= 0 {
			continue
		}
		if fields[2] != "image" && fields[2] != "smask" && fields[2] != "stencil" {
			continue
		}
		m := byPage[pnum]
		m.count++
		m.enc = strings.ToLower(fields[8])
		byPage[pnum] = m
	}
	res := make(map[int]bool, len(byPage))
	for pnum, m := range byPage {
		if m.count >= 2 || (m.enc != "jbig2" && m.enc != "ccitt") {
			res[pnum] = true
		}
	}
	return res, nil
}

// parsePageXMLImages runs `pdftohtml -xml -f <p> -l <p> -nodrm` for a single page
// to extract its <image> bounding boxes and immediately deletes all temporary files.
func parsePageXMLImages(pdfPath string, pageNum int, tmpDir string) ([]xmlImage, float64, float64, error) {
	pStr := strconv.Itoa(pageNum)
	prefix := filepath.Join(tmpDir, fmt.Sprintf("xmlp_%d", pageNum))
	defer func() {
		matches, _ := filepath.Glob(prefix + "*")
		for _, m := range matches {
			_ = os.Remove(m)
		}
	}()
	if out, err := runCombinedTimeout(timeoutQuick, "pdftohtml", "-xml", "-f", pStr, "-l", pStr, "-nodrm", pdfPath, prefix); err != nil {
		return nil, 0, 0, fmt.Errorf("pdftohtml p%d: %s", pageNum, strings.TrimSpace(string(out)))
	}
	raw, err := os.ReadFile(prefix + ".xml")
	if err != nil {
		return nil, 0, 0, err
	}
	var parsed xmlPDF2XML
	if err := xml.Unmarshal(raw, &parsed); err != nil {
		return nil, 0, 0, err
	}
	for _, xp := range parsed.Pages {
		if xp.Number == pageNum {
			return xp.Images, xp.Width, xp.Height, nil
		}
	}
	if len(parsed.Pages) > 0 {
		return parsed.Pages[0].Images, parsed.Pages[0].Width, parsed.Pages[0].Height, nil
	}
	return nil, 0, 0, nil
}

func parsePDFToHTMLXML(pdfPath string, extractImages bool, tmpDir string, totalPages int) ([]xmlPage, []models.HeadingEntry, error) {
	var raw []byte
	var err error
	if extractImages {
		prefix := filepath.Join(tmpDir, "xmlout")
		if out, runErr := runCombinedTimeout(timeoutLayout, "pdftohtml", "-xml", "-nodrm", pdfPath, prefix); runErr != nil {
			// Fallback to stdout without images if disk-based extraction fails
			raw, err = runOutputTimeout(timeoutLayout, "pdftohtml", "-xml", "-i", "-stdout", "-nodrm", pdfPath)
			if err != nil {
				return nil, nil, fmt.Errorf("pdftohtml: %s", strings.TrimSpace(string(out)))
			}
		} else {
			xmlPath := prefix + ".xml"
			raw, err = os.ReadFile(xmlPath)
			if err != nil {
				return nil, nil, err
			}
		}
	} else {
		raw, err = runOutputTimeout(timeoutLayout, "pdftohtml", "-xml", "-i", "-stdout", "-nodrm", pdfPath)
		if err != nil {
			return nil, nil, err
		}
	}
	outline := parseOutlineFromPDFToHTMLXML(raw, totalPages)
	var parsed xmlPDF2XML
	if err := xml.Unmarshal(raw, &parsed); err != nil {
		return nil, outline, err
	}
	return parsed.Pages, outline, nil
}

// splitSubAndFullPageImages separates full-page overlay/background images
// (covering >= 75% of the page area, such as transparent watermarks or full-page
// scan backgrounds) from sub-page embedded content images (floorplans, diagrams, photos).
func splitSubAndFullPageImages(imgs []xmlImage, pageW, pageH float64) ([]xmlImage, bool) {
	pageArea := pageW * pageH
	if pageArea <= 0 {
		return imgs, false
	}
	var sub []xmlImage
	hasFull := false
	for _, im := range imgs {
		if im.Width <= 1 || im.Height <= 1 {
			continue
		}
		x0 := math.Max(0, im.Left)
		y0 := math.Max(0, im.Top)
		x1 := math.Min(pageW, im.Left+im.Width)
		y1 := math.Min(pageH, im.Top+im.Height)
		area := math.Max(0, x1-x0) * math.Max(0, y1-y0)
		if area >= 0.75*pageArea {
			hasFull = true
			continue
		}
		sub = append(sub, im)
	}
	return sub, hasFull
}

// isDarkIllustrationPage reports whether a rendered page has a predominantly dark
// background (e.g. black) with substantial non-dark graphic/line content such as a
// white-on-black floorplan or illustration.
func isDarkIllustrationPage(img image.Image) bool {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return false
	}
	gray := layout.ToGray(img)
	step := 2
	if w > 1200 || h > 1600 {
		step = 4
	}
	var sum float64
	var total, dark, nonDark int
	for y := b.Min.Y; y < b.Max.Y; y += step {
		for x := b.Min.X; x < b.Max.X; x += step {
			lum := gray.GrayAt(x, y).Y
			sum += float64(lum)
			total++
			if lum < 60 {
				dark++
			} else {
				nonDark++
			}
		}
	}
	if total == 0 {
		return false
	}
	meanLum := sum / float64(total)
	darkFrac := float64(dark) / float64(total)
	nonDarkFrac := float64(nonDark) / float64(total)
	return meanLum < 90.0 && darkFrac >= 0.70 && nonDarkFrac >= 0.04
}

// clusterImageBoxes merges overlapping or adjacent embedded <image> tiles into
// unified content panel bounding boxes, ignoring tiny noise fragments.
func clusterImageBoxes(imgs []xmlImage, pageW, pageH float64) []models.BBox {
	var boxes []models.BBox
	for _, im := range imgs {
		if im.Width <= 1 || im.Height <= 1 {
			continue
		}
		if im.Width < 18 && im.Height < 18 {
			continue
		}
		x0 := math.Max(0, im.Left)
		y0 := math.Max(0, im.Top)
		x1 := math.Min(pageW, im.Left+im.Width)
		y1 := math.Min(pageH, im.Top+im.Height)
		if x1-x0 <= 2 || y1-y0 <= 2 {
			continue
		}
		boxes = append(boxes, models.BBox{X0: x0, Y0: y0, X1: x1, Y1: y1})
	}
	if len(boxes) == 0 {
		return nil
	}

	const mergeGap = 14.0
	changed := true
	for changed {
		changed = false
		for i := 0; i < len(boxes); i++ {
			for j := i + 1; j < len(boxes); j++ {
				if boxesClose(boxes[i], boxes[j], mergeGap) {
					if boxes[j].X0 < boxes[i].X0 {
						boxes[i].X0 = boxes[j].X0
					}
					if boxes[j].Y0 < boxes[i].Y0 {
						boxes[i].Y0 = boxes[j].Y0
					}
					if boxes[j].X1 > boxes[i].X1 {
						boxes[i].X1 = boxes[j].X1
					}
					if boxes[j].Y1 > boxes[i].Y1 {
						boxes[i].Y1 = boxes[j].Y1
					}
					boxes = append(boxes[:j], boxes[j+1:]...)
					changed = true
					break
				}
			}
			if changed {
				break
			}
		}
	}

	var filtered []models.BBox
	for _, b := range boxes {
		bw := b.X1 - b.X0
		bh := b.Y1 - b.Y0
		if bw < 10 || bh < 10 {
			continue
		}
		if bw < 40 && bh < 40 {
			continue
		}
		filtered = append(filtered, b)
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		if math.Abs(filtered[i].Y0-filtered[j].Y0) > 6 {
			return filtered[i].Y0 < filtered[j].Y0
		}
		return filtered[i].X0 < filtered[j].X0
	})
	return filtered
}

func boxesClose(a, b models.BBox, gap float64) bool {
	return !(a.X1+gap < b.X0 || b.X1+gap < a.X0 || a.Y1+gap < b.Y0 || b.Y1+gap < a.Y0)
}

// expandPanelToConnectedInk grows a raster panel rectangle outward across
// connected non-white vector graphics/shading (e.g. dark sidebar columns,
// arrows, borders attached to embedded raster tiles) while stopping at clean
// white gutters so neighboring body text is not swallowed.
func expandPanelToConnectedInk(gray *image.Gray, rect image.Rectangle) image.Rectangle {
	b := gray.Bounds()
	rect = rect.Intersect(b)
	if rect.Empty() {
		return rect
	}
	const (
		lumThreshold = uint8(240)
		maxWhiteGap  = 3
	)
	hasInkCol := func(x, y0, y1 int) bool {
		span := y1 - y0
		if span <= 0 {
			return false
		}
		dark := 0
		for y := y0; y < y1; y++ {
			if gray.GrayAt(x, y).Y < lumThreshold {
				dark++
			}
		}
		return dark >= 4 && float64(dark)/float64(span) >= 0.02
	}
	hasInkRow := func(y, x0, x1 int) bool {
		span := x1 - x0
		if span <= 0 {
			return false
		}
		dark := 0
		for x := x0; x < x1; x++ {
			if gray.GrayAt(x, y).Y < lumThreshold {
				dark++
			}
		}
		return dark >= 4 && float64(dark)/float64(span) >= 0.02
	}

	cur := rect
	for iter := 0; iter < 3; iter++ {
		prev := cur

		// Expand left
		whiteRun := 0
		bestX := cur.Min.X
		for x := cur.Min.X - 1; x >= b.Min.X; x-- {
			if hasInkCol(x, cur.Min.Y, cur.Max.Y) {
				whiteRun = 0
				bestX = x
			} else {
				whiteRun++
				if whiteRun > maxWhiteGap {
					break
				}
			}
		}
		cur.Min.X = bestX

		// Expand right
		whiteRun = 0
		bestX = cur.Max.X
		for x := cur.Max.X; x < b.Max.X; x++ {
			if hasInkCol(x, cur.Min.Y, cur.Max.Y) {
				whiteRun = 0
				bestX = x + 1
			} else {
				whiteRun++
				if whiteRun > maxWhiteGap {
					break
				}
			}
		}
		cur.Max.X = bestX

		// Expand top
		whiteRun = 0
		bestY := cur.Min.Y
		for y := cur.Min.Y - 1; y >= b.Min.Y; y-- {
			if hasInkRow(y, cur.Min.X, cur.Max.X) {
				whiteRun = 0
				bestY = y
			} else {
				whiteRun++
				if whiteRun > maxWhiteGap {
					break
				}
			}
		}
		cur.Min.Y = bestY

		// Expand bottom
		whiteRun = 0
		bestY = cur.Max.Y
		for y := cur.Max.Y; y < b.Max.Y; y++ {
			if hasInkRow(y, cur.Min.X, cur.Max.X) {
				whiteRun = 0
				bestY = y + 1
			} else {
				whiteRun++
				if whiteRun > maxWhiteGap {
					break
				}
			}
		}
		cur.Max.Y = bestY

		if cur == prev {
			break
		}
	}

	// Add small outer padding without exceeding image bounds.
	const pad = 4
	cur.Min.X -= pad
	cur.Min.Y -= pad
	cur.Max.X += pad
	cur.Max.Y += pad
	return cur.Intersect(b)
}

func extractPanelImages(
	img image.Image,
	pageW, pageH float64,
	pageNum int,
	lines []models.TextLine,
	panels []models.BBox,
	quality int,
) ([]models.TextLine, []models.ImageAsset) {
	b := img.Bounds()
	imgW, imgH := float64(b.Dx()), float64(b.Dy())
	scaleX := imgW / pageW
	scaleY := imgH / pageH
	gray := layout.ToGray(img)

	var assets []models.ImageAsset
	var validPanels []models.BBox

	for idx, pbox := range panels {
		minX := int(math.Floor(pbox.X0*scaleX)) - 2
		minY := int(math.Floor(pbox.Y0*scaleY)) - 2
		maxX := int(math.Ceil(pbox.X1*scaleX)) + 2
		maxY := int(math.Ceil(pbox.Y1*scaleY)) + 2
		if minX < b.Min.X {
			minX = b.Min.X
		}
		if minY < b.Min.Y {
			minY = b.Min.Y
		}
		if maxX > b.Max.X {
			maxX = b.Max.X
		}
		if maxY > b.Max.Y {
			maxY = b.Max.Y
		}
		rect := expandPanelToConnectedInk(gray, image.Rect(minX, minY, maxX, maxY))
		if rect.Dx() < 20 || rect.Dy() < 20 {
			continue
		}
		data, sha, w, h, err := layout.CropAndEncodeJPEG(img, rect, quality)
		if err != nil || len(data) == 0 {
			continue
		}
		imgID := fmt.Sprintf("img_p%d_%d", pageNum, idx+1)
		assets = append(assets, models.ImageAsset{
			ID:        imgID,
			Filename:  imgID + ".jpg",
			MediaType: "image/jpeg",
			Data:      data,
			Width:     w,
			Height:    h,
			SHA256:    sha,
			Alt:       fmt.Sprintf("Gambar halaman %d", pageNum),
			Inline:    true,
		})
		// Map expanded pixel box back to XML coordinates so all overlaid labels
		// inside the unified panel are removed from the text stream.
		expBox := models.BBox{
			X0: float64(rect.Min.X) / scaleX,
			Y0: float64(rect.Min.Y) / scaleY,
			X1: float64(rect.Max.X) / scaleX,
			Y1: float64(rect.Max.Y) / scaleY,
		}
		validPanels = append(validPanels, expBox)
	}
	if len(assets) == 0 {
		return lines, nil
	}

	// Remove text lines whose center lies strictly inside a captured panel bbox
	// (those labels are already visually captured inside the cropped panel image).
	var kept []models.TextLine
	for _, ln := range lines {
		if ln.InlineImage {
			kept = append(kept, ln)
			continue
		}
		cx := (ln.BBox.X0 + ln.BBox.X1) * 0.5
		cy := (ln.BBox.Y0 + ln.BBox.Y1) * 0.5
		inside := false
		for _, pb := range validPanels {
			if cx >= pb.X0 && cx <= pb.X1 && cy >= pb.Y0 && cy <= pb.Y1 {
				inside = true
				break
			}
		}
		if !inside {
			kept = append(kept, ln)
		}
	}

	for i, a := range assets {
		kept = append(kept, models.TextLine{
			Text:        "",
			BBox:        validPanels[i],
			Source:      "image",
			ImageID:     a.ID,
			BlockKind:   "content_image",
			InlineImage: true,
		})
	}

	sort.SliceStable(kept, func(i, j int) bool {
		if math.Abs(kept[i].BBox.Y0-kept[j].BBox.Y0) > 4 {
			return kept[i].BBox.Y0 < kept[j].BBox.Y0
		}
		return kept[i].BBox.X0 < kept[j].BBox.X0
	})
	return kept, assets
}

type xmlFragment struct {
	top    float64
	left   float64
	right  float64
	bottom float64
	height float64
	font   xmlFontSpec
	spans  []models.TextSpan
}


// isTextOutsideCropBox reports whether a pdftohtml <text> element lies outside
// (or mostly outside) the visible cropped page bounds [0, pageW] x [0, pageH].
func isTextOutsideCropBox(t xmlText, pageW, pageH float64) bool {
	x0 := t.Left
	y0 := t.Top
	x1 := t.Left + t.Width
	y1 := t.Top + t.Height

	// Rotated / vertical text is emitted by pdftohtml with width == 0.
	if t.Width <= 0 {
		return x0 < 0 || x0 >= pageW || y1 <= 0 || y0 >= pageH
	}
	if x1 <= 0 || x0 >= pageW || y1 <= 0 || y0 >= pageH {
		return true
	}
	// If clipped on any edge, require at least 50% of the element area to remain visible.
	vw := math.Min(x1, pageW) - math.Max(x0, 0)
	vh := math.Min(y1, pageH) - math.Max(y0, 0)
	if vw <= 0 || vh <= 0 {
		return true
	}
	fullArea := t.Width * math.Max(t.Height, 1)
	if fullArea > 0 && (vw*vh)/fullArea < 0.5 {
		return true
	}
	return false
}

// extractLinesFromXML groups <text> elements that share the same vertical baseline
// into a single TextLine with ordered inline TextSpans (preserving bold/italic).
func extractLinesFromXML(xp xmlPage) ([]models.TextLine, int) {
	fonts := make(map[string]xmlFontSpec, len(xp.FontSpecs))
	for _, f := range xp.FontSpecs {
		fonts[f.ID] = f
	}

	var frags []xmlFragment
	totalChars := 0
	for _, t := range xp.Texts {
		// Drop text elements that fall outside the visible cropped page bounds.
		// pdftohtml -xml shifts coordinates relative to CropBox/MediaBox but does
		// NOT clip elements cropped out (they appear with negative left/top or
		// coordinates beyond page width/height).
		if xp.Width > 0 && xp.Height > 0 && isTextOutsideCropBox(t, xp.Width, xp.Height) {
			continue
		}
		fs := fonts[t.Font]
		spans := parseInlineXMLSpans(t.Inner, fs.Family, fs.Size)
		var joined strings.Builder
		for _, sp := range spans {
			joined.WriteString(sp.Text)
		}
		plain := strings.TrimSpace(joined.String())
		if plain == "" {
			continue
		}
		totalChars += len([]rune(plain))
		frags = append(frags, xmlFragment{
			top:    t.Top,
			left:   t.Left,
			right:  t.Left + t.Width,
			bottom: t.Top + t.Height,
			height: t.Height,
			font:   fs,
			spans:  spans,
		})
	}
	if len(frags) == 0 {
		return nil, 0
	}

	// Sort roughly by baseline (top), then left to right.
	sort.SliceStable(frags, func(i, j int) bool {
		if math.Abs(frags[i].top-frags[j].top) > 3.5 {
			return frags[i].top < frags[j].top
		}
		return frags[i].left < frags[j].left
	})

	// Group fragments sharing the same baseline into logical lines.
	var groups [][]xmlFragment
	for _, fr := range frags {
		if len(groups) == 0 {
			groups = append(groups, []xmlFragment{fr})
			continue
		}
		cur := groups[len(groups)-1]
		refTop := cur[0].top
		refH := math.Max(cur[0].height, fr.height)
		tol := math.Max(3.5, refH*0.42)
		if math.Abs(fr.top-refTop) <= tol {
			groups[len(groups)-1] = append(cur, fr)
		} else {
			groups = append(groups, []xmlFragment{fr})
		}
	}

	var lines []models.TextLine
	for _, g := range groups {
		sort.SliceStable(g, func(i, j int) bool {
			return g[i].left < g[j].left
		})
		minX, minY := g[0].left, g[0].top
		maxX, maxY := g[0].right, g[0].bottom
		maxFontSize := g[0].font.Size
		fontSet := make(map[string]struct{})
		var mergedSpans []models.TextSpan

		for idx, fr := range g {
			if fr.left < minX {
				minX = fr.left
			}
			if fr.top < minY {
				minY = fr.top
			}
			if fr.right > maxX {
				maxX = fr.right
			}
			if fr.bottom > maxY {
				maxY = fr.bottom
			}
			if fr.font.Size > maxFontSize {
				maxFontSize = fr.font.Size
			}
			if fr.font.Family != "" {
				fontSet[fr.font.Family] = struct{}{}
			}
			if idx > 0 {
				prev := g[idx-1]
				gap := fr.left - prev.right
				prevEndsSpace := len(mergedSpans) > 0 && strings.HasSuffix(mergedSpans[len(mergedSpans)-1].Text, " ")
				currStartsSpace := len(fr.spans) > 0 && strings.HasPrefix(fr.spans[0].Text, " ")
				if !prevEndsSpace && !currStartsSpace && gap > math.Max(1.2, prev.font.Size*0.14) {
					last := mergedSpans[len(mergedSpans)-1]
					mergedSpans = append(mergedSpans, models.TextSpan{
						Text:     " ",
						FontName: last.FontName,
						FontSize: last.FontSize,
					})
				}
			}
			mergedSpans = append(mergedSpans, fr.spans...)
		}

		mergedSpans = trimAndMergeSpans(mergedSpans)
		var lineText strings.Builder
		for _, sp := range mergedSpans {
			lineText.WriteString(sp.Text)
		}
		txt := strings.TrimSpace(lineText.String())
		if txt == "" {
			continue
		}
		var fontNames []string
		for fn := range fontSet {
			fontNames = append(fontNames, fn)
		}
		sort.Strings(fontNames)

		lines = append(lines, models.TextLine{
			Text:       txt,
			BBox:       models.BBox{X0: minX, Y0: minY, X1: maxX, Y1: maxY},
			FontSize:   maxFontSize,
			FontNames:  fontNames,
			Source:     "digital",
			Confidence: 100.0,
			Spans:      mergedSpans,
		})
	}
	return lines, totalChars
}

// parseInlineXMLSpans parses pdftohtml <text> inner XML preserving <b>/<i> formatting
// and decoding XML/HTML entities.
func parseInlineXMLSpans(inner, fontName string, fontSize float64) []models.TextSpan {
	var spans []models.TextSpan
	boldDepth, italicDepth := 0, 0
	var buf strings.Builder

	flush := func() {
		if buf.Len() == 0 {
			return
		}
		txt := html.UnescapeString(buf.String())
		buf.Reset()
		if txt == "" {
			return
		}
		spans = append(spans, models.TextSpan{
			Text:     txt,
			FontName: fontName,
			FontSize: fontSize,
			Bold:     boldDepth > 0,
			Italic:   italicDepth > 0,
		})
	}

	i := 0
	n := len(inner)
	for i < n {
		if inner[i] == '<' {
			end := strings.IndexByte(inner[i:], '>')
			if end >= 0 {
				tag := strings.ToLower(strings.TrimSpace(inner[i+1 : i+end]))
				switch tag {
				case "b", "strong":
					flush()
					boldDepth++
				case "/b", "/strong":
					flush()
					if boldDepth > 0 {
						boldDepth--
					}
				case "i", "em":
					flush()
					italicDepth++
				case "/i", "/em":
					flush()
					if italicDepth > 0 {
						italicDepth--
					}
				}
				i += end + 1
				continue
			}
		}
		buf.WriteByte(inner[i])
		i++
	}
	flush()
	return spans
}

func trimAndMergeSpans(spans []models.TextSpan) []models.TextSpan {
	var merged []models.TextSpan
	for _, sp := range spans {
		if sp.Text == "" {
			continue
		}
		if len(merged) > 0 {
			last := &merged[len(merged)-1]
			if last.Bold == sp.Bold && last.Italic == sp.Italic && last.Monospace == sp.Monospace && last.Superscript == sp.Superscript {
				curr := sp.Text
				if strings.HasSuffix(last.Text, " ") && strings.HasPrefix(curr, " ") {
					curr = strings.TrimLeft(curr, " ")
				}
				last.Text += curr
				if sp.FontSize > last.FontSize {
					last.FontSize = sp.FontSize
				}
				continue
			}
		}
		merged = append(merged, sp)
	}
	for len(merged) > 0 && strings.TrimSpace(merged[0].Text) == "" {
		merged = merged[1:]
	}
	for len(merged) > 0 && strings.TrimSpace(merged[len(merged)-1].Text) == "" {
		merged = merged[:len(merged)-1]
	}
	if len(merged) > 0 {
		merged[0].Text = strings.TrimLeft(merged[0].Text, " \t\r\n")
		merged[len(merged)-1].Text = strings.TrimRight(merged[len(merged)-1].Text, " \t\r\n")
	}
	return merged
}

func renderPageImage(pdfPath string, pageNum, dpi int, tmpDir string) (image.Image, error) {
	prefix := filepath.Join(tmpDir, fmt.Sprintf("r_p%d_%d", pageNum, dpi))
	pStr := strconv.Itoa(pageNum)
	if out, err := runCombinedTimeout(timeoutQuick, "pdftoppm", "-png", "-r", strconv.Itoa(dpi), "-f", pStr, "-l", pStr, "-singlefile", pdfPath, prefix); err != nil {
		return nil, fmt.Errorf("pdftoppm: %s", strings.TrimSpace(string(out)))
	}
	pngPath := prefix + ".png"
	defer os.Remove(pngPath)
	raw, err := os.ReadFile(pngPath)
	if err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	return img, err
}

func runTesseractTSV(img image.Image, pageNum int, lang string, tmpDir string) ([]models.TextLine, error) {
	pngPath := filepath.Join(tmpDir, fmt.Sprintf("ocr_p%d.png", pageNum))
	defer os.Remove(pngPath)
	data, _, _, _, err := layout.CropAndEncodeJPEG(img, img.Bounds(), 92)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(pngPath, data, 0o600); err != nil {
		return nil, err
	}
	if strings.TrimSpace(lang) == "" {
		lang = "eng+ind"
	}
	out, err := runOutputTimeout(timeoutOCR, "tesseract", pngPath, "stdout", "-l", lang, "--psm", "3", "tsv")
	if err != nil {
		return nil, err
	}

	type lineAcc struct {
		words []string
		x0    float64
		y0    float64
		x1    float64
		y1    float64
		confs []float64
	}
	accMap := make(map[string]*lineAcc)
	var order []string

	rows := strings.Split(string(out), "\n")
	for i := 1; i < len(rows); i++ {
		cols := strings.Split(rows[i], "\t")
		if len(cols) < 12 || cols[0] != "5" {
			continue
		}
		word := strings.TrimSpace(cols[11])
		if word == "" {
			continue
		}
		left, _ := strconv.ParseFloat(cols[6], 64)
		top, _ := strconv.ParseFloat(cols[7], 64)
		w, _ := strconv.ParseFloat(cols[8], 64)
		h, _ := strconv.ParseFloat(cols[9], 64)
		conf, _ := strconv.ParseFloat(cols[10], 64)

		key := cols[2] + ":" + cols[3] + ":" + cols[4]
		acc, ok := accMap[key]
		if !ok {
			acc = &lineAcc{x0: left, y0: top, x1: left + w, y1: top + h}
			accMap[key] = acc
			order = append(order, key)
		} else {
			if left < acc.x0 {
				acc.x0 = left
			}
			if top < acc.y0 {
				acc.y0 = top
			}
			if left+w > acc.x1 {
				acc.x1 = left + w
			}
			if top+h > acc.y1 {
				acc.y1 = top + h
			}
		}
		acc.words = append(acc.words, word)
		if conf >= 0 {
			acc.confs = append(acc.confs, conf)
		}
	}

	var lines []models.TextLine
	for _, key := range order {
		acc := accMap[key]
		avgConf := 0.0
		if len(acc.confs) > 0 {
			sum := 0.0
			for _, c := range acc.confs {
				sum += c
			}
			avgConf = sum / float64(len(acc.confs))
		}
		lines = append(lines, models.TextLine{
			Text:       strings.Join(acc.words, " "),
			BBox:       models.BBox{X0: acc.x0, Y0: acc.y0, X1: acc.x1, Y1: acc.y1},
			FontSize:   11.0,
			Source:     "ocr",
			Confidence: avgConf,
		})
	}
	lines = mergeOCRSameBaselineDialogue(lines)
	return lines, nil
}

// mergeOCRSameBaselineDialogue repairs script-style dialogue pages where Tesseract
// --psm 3 segments speaker names into a separate left column and ": speech" text
// into a separate right column. Lines sharing the same vertical baseline where a
// short speaker label sits to the left of a colon-prefixed utterance are merged
// back into a single "Speaker: speech" line, then all lines are sorted in reading order.
func mergeOCRSameBaselineDialogue(lines []models.TextLine) []models.TextLine {
	if len(lines) < 2 {
		return lines
	}
	used := make([]bool, len(lines))
	isSpeakerCandidate := func(s string) bool {
		s = strings.TrimSpace(s)
		if s == "" || len(s) > 28 {
			return false
		}
		if strings.ContainsAny(s, ":;.,!?()[]\"“”") {
			return false
		}
		words := strings.Fields(s)
		if len(words) == 0 || len(words) > 3 {
			return false
		}
		return true
	}
	isColonUtterance := func(s string) bool {
		s = strings.TrimSpace(s)
		if len(s) < 2 {
			return false
		}
		return (s[0] == ':' || s[0] == ';') && (len(s) == 1 || s[1] == ' ' || s[1] == '\t' || s[1] != ':' && s[1] != ';')
	}

	merged := make([]models.TextLine, 0, len(lines))
	for i := range lines {
		if used[i] {
			continue
		}
		li := lines[i]
		liText := strings.TrimSpace(li.Text)
		if isSpeakerCandidate(liText) {
			liCY := (li.BBox.Y0 + li.BBox.Y1) * 0.5
			liH := math.Max(1, li.BBox.Y1-li.BBox.Y0)
			bestJ := -1
			bestDX := math.MaxFloat64
			for j := range lines {
				if j == i || used[j] {
					continue
				}
				lj := lines[j]
				if lj.BBox.X0 < li.BBox.X1-6 {
					continue
				}
				if !isColonUtterance(lj.Text) {
					continue
				}
				ljCY := (lj.BBox.Y0 + lj.BBox.Y1) * 0.5
				ljH := math.Max(1, lj.BBox.Y1-lj.BBox.Y0)
				tol := math.Max(liH, ljH) * 0.65
				if math.Abs(liCY-ljCY) > tol {
					continue
				}
				dx := lj.BBox.X0 - li.BBox.X1
				if dx < bestDX {
					bestDX = dx
					bestJ = j
				}
			}
			if bestJ >= 0 {
				lj := lines[bestJ]
				used[bestJ] = true
				utterance := strings.TrimSpace(lj.Text)
				utterance = strings.TrimLeft(utterance, ":; \t")
				combined := liText + ": " + utterance
				b := models.BBox{
					X0: math.Min(li.BBox.X0, lj.BBox.X0),
					Y0: math.Min(li.BBox.Y0, lj.BBox.Y0),
					X1: math.Max(li.BBox.X1, lj.BBox.X1),
					Y1: math.Max(li.BBox.Y1, lj.BBox.Y1),
				}
				li.Text = combined
				li.BBox = b
				li.Confidence = (li.Confidence + lj.Confidence) * 0.5
			}
		}
		used[i] = true
		merged = append(merged, li)
	}

	sort.SliceStable(merged, func(i, j int) bool {
		hi := math.Max(1, merged[i].BBox.Y1-merged[i].BBox.Y0)
		hj := math.Max(1, merged[j].BBox.Y1-merged[j].BBox.Y0)
		tol := math.Max(hi, hj) * 0.5
		if math.Abs(merged[i].BBox.Y0-merged[j].BBox.Y0) > tol {
			return merged[i].BBox.Y0 < merged[j].BBox.Y0
		}
		return merged[i].BBox.X0 < merged[j].BBox.X0
	})
	return merged
}

func cropSpecialLines(
	img image.Image,
	pageW, pageH float64,
	pageNum int,
	lines []models.TextLine,
	opts models.ConvertOptions,
) ([]models.TextLine, []models.ImageAsset, int, int) {
	b := img.Bounds()
	imgW, imgH := float64(b.Dx()), float64(b.Dy())
	scaleX, scaleY := 1.0, 1.0
	if pageW > 0 {
		scaleX = imgW / pageW
	}
	if pageH > 0 {
		scaleY = imgH / pageH
	}

	gray := layout.ToGray(img)
	var kept []models.TextLine
	type marked struct {
		line models.TextLine
		kind string
	}
	var flagged []marked

	for _, ln := range lines {
		if ln.InlineImage {
			kept = append(kept, ln)
			continue
		}
		kind := ""
		if opts.NonLatinAsImage && (layout.HasNonLatinScript(ln.Text) || layout.HasNonLatinFont(ln.FontNames) || layout.IsGarbledOCRLine(ln)) {
			kind = "non_latin"
		} else if opts.CenterAlignAsImage && layout.IsCenteredLine(ln, pageW) {
			kind = "center"
		}
		if kind != "" {
			flagged = append(flagged, marked{line: ln, kind: kind})
		} else {
			kept = append(kept, ln)
		}
	}
	if len(flagged) == 0 {
		return lines, nil, 0, 0
	}

	// Sort flagged lines by Y0 and merge consecutive lines of same kind close vertically.
	sort.SliceStable(flagged, func(i, j int) bool {
		return flagged[i].line.BBox.Y0 < flagged[j].line.BBox.Y0
	})
	type group struct {
		kind string
		box  models.BBox
	}
	var groups []group
	for _, f := range flagged {
		if len(groups) > 0 && groups[len(groups)-1].kind == f.kind &&
			f.line.BBox.Y0-groups[len(groups)-1].box.Y1 < 18/scaleY+22 {
			g := &groups[len(groups)-1]
			if f.line.BBox.X0 < g.box.X0 {
				g.box.X0 = f.line.BBox.X0
			}
			if f.line.BBox.Y0 < g.box.Y0 {
				g.box.Y0 = f.line.BBox.Y0
			}
			if f.line.BBox.X1 > g.box.X1 {
				g.box.X1 = f.line.BBox.X1
			}
			if f.line.BBox.Y1 > g.box.Y1 {
				g.box.Y1 = f.line.BBox.Y1
			}
		} else {
			groups = append(groups, group{kind: f.kind, box: f.line.BBox})
		}
	}

	var assets []models.ImageAsset
	var nlCount, cCount int
	for idx, g := range groups {
		rawRect := image.Rect(
			int(g.box.X0*scaleX),
			int(g.box.Y0*scaleY),
			int(g.box.X1*scaleX),
			int(g.box.Y1*scaleY),
		)

		// Compute neighbor Y bounds from kept Latin lines
		minYLim, maxYLim := b.Min.Y, b.Max.Y
		for _, k := range kept {
			ky0, ky1 := int(k.BBox.Y0*scaleY), int(k.BBox.Y1*scaleY)
			if ky1 <= rawRect.Min.Y && ky1 > minYLim {
				minYLim = ky1 + 2
			}
			if ky0 >= rawRect.Max.Y && ky0 < maxYLim {
				maxYLim = ky0 - 2
			}
		}

		expanded := layout.ExpandCropBoxToInk(gray, rawRect, 215, 8, 8, 6, minYLim, maxYLim)
		data, sha, w, h, err := layout.CropAndEncodeJPEG(img, expanded, opts.ImageQuality)
		if err != nil {
			continue
		}
		imgID := fmt.Sprintf("%s_p%d_%d", g.kind, pageNum, idx+1)
		fname := imgID + ".jpg"
		assets = append(assets, models.ImageAsset{
			ID:        imgID,
			Filename:  fname,
			MediaType: "image/jpeg",
			Data:      data,
			Width:     w,
			Height:    h,
			SHA256:    sha,
			Alt:       "Teks gambar",
			Inline:    true,
		})
		kept = append(kept, models.TextLine{
			Text: "",
			BBox: models.BBox{
				X0: float64(expanded.Min.X) / scaleX,
				Y0: float64(expanded.Min.Y) / scaleY,
				X1: float64(expanded.Max.X) / scaleX,
				Y1: float64(expanded.Max.Y) / scaleY,
			},
			Source:      "image",
			ImageID:     imgID,
			BlockKind:   g.kind,
			InlineImage: true,
		})
		if g.kind == "non_latin" {
			nlCount++
		} else {
			cCount++
		}
	}

	sort.SliceStable(kept, func(i, j int) bool {
		return kept[i].BBox.Y0 < kept[j].BBox.Y0
	})
	return kept, assets, nlCount, cCount
}
