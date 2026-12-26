package pdf

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"pdf2epub-go/internal/layout"
)

var (
	pageSizeRe = regexp.MustCompile(`(?i)Page size:\s*([0-9.]+)\s*x\s*([0-9.]+)\s*pts`)
	indexedPageSizeRe = regexp.MustCompile(`(?i)^Page\s+(\d+)\s+size:\s*([0-9.]+)\s*x\s*([0-9.]+)\s*pts`)
	pagesRe    = regexp.MustCompile(`(?i)^Pages:\s*(\d+)`)
	encRe      = regexp.MustCompile(`(?i)^Encrypted:\s*(yes|no)`)
)

// PageSize holds width/height in PDF points and millimeters.
type PageSize struct {
	WidthPt  float64 `json:"width_pt"`
	HeightPt float64 `json:"height_pt"`
	WidthMM  float64 `json:"width_mm"`
	HeightMM float64 `json:"height_mm"`
}

// InspectResult matches the JSON payload expected by #editPdfModal in app.js.
type InspectResult struct {
	PageCount     int               `json:"page_count"`
	Encrypted     bool              `json:"encrypted"`
	Metadata      map[string]string `json:"metadata"`
	FirstPageSize *PageSize         `json:"first_page_size"`
	PageSizes     [][2]float64      `json:"page_sizes"`
}

// CropOptions describes margin cropping for PDF pages.
type CropOptions struct {
	Scope  string  // "all" | "selected"
	Pages  string  // 1-based page spec when Scope == "selected"
	Unit   string  // "percent" | "pt"
	Top    float64
	Right  float64
	Bottom float64
	Left   float64
}

// HasCrop reports whether any margin is positive.
func (c CropOptions) HasCrop() bool {
	return c.Top > 0 || c.Right > 0 || c.Bottom > 0 || c.Left > 0
}

// InspectPDF extracts metadata, page count, and page 1 dimensions via pdfinfo.
func InspectPDF(pdfPath string) (*InspectResult, error) {
	if !hasBin("pdfinfo") {
		return nil, fmt.Errorf("pdfinfo (poppler) tidak ditemukan di PATH")
	}
	out, err := runCombinedTimeout(timeoutQuick, "pdfinfo", pdfPath)
	if err != nil {
		return nil, fmt.Errorf("pdfinfo gagal: %s", strings.TrimSpace(string(out)))
	}
	res := &InspectResult{
		Metadata: map[string]string{
			"title": "", "author": "", "subject": "", "creator": "", "producer": "",
		},
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if m := pagesRe.FindStringSubmatch(line); m != nil {
			res.PageCount, _ = strconv.Atoi(m[1])
		} else if m := encRe.FindStringSubmatch(line); m != nil {
			res.Encrypted = strings.ToLower(m[1]) == "yes"
		} else if m := pageSizeRe.FindStringSubmatch(line); m != nil {
			w, _ := strconv.ParseFloat(m[1], 64)
			h, _ := strconv.ParseFloat(m[2], 64)
			res.FirstPageSize = &PageSize{
				WidthPt:  round1(w),
				HeightPt: round1(h),
				WidthMM:  round1(w * 25.4 / 72.0),
				HeightMM: round1(h * 25.4 / 72.0),
			}
		} else if idx := strings.Index(line, ":"); idx > 0 {
			k := strings.ToLower(strings.TrimSpace(line[:idx]))
			v := strings.TrimSpace(line[idx+1:])
			switch k {
			case "title", "author", "subject", "creator", "producer":
				res.Metadata[k] = v
			}
		}
	}
	if res.PageCount > 0 {
		res.PageSizes = extractPageSizes(pdfPath, res.PageCount, res.FirstPageSize)
	}
	return res, nil
}

func extractPageSizes(pdfPath string, total int, first *PageSize) [][2]float64 {
	sizes := make([][2]float64, total)
	defaultW, defaultH := 595.0, 842.0
	if first != nil && first.WidthPt > 0 && first.HeightPt > 0 {
		defaultW, defaultH = first.WidthPt, first.HeightPt
	}
	for i := 0; i < total; i++ {
		sizes[i] = [2]float64{defaultW, defaultH}
	}
	out, err := runCombinedTimeout(timeoutQuick, "pdfinfo", "-f", "1", "-l", strconv.Itoa(total), pdfPath)
	if err != nil {
		return sizes
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if m := indexedPageSizeRe.FindStringSubmatch(line); m != nil {
			p, err := strconv.Atoi(m[1])
			if err != nil || p < 1 || p > total {
				continue
			}
			w, _ := strconv.ParseFloat(m[2], 64)
			h, _ := strconv.ParseFloat(m[3], 64)
			if w > 0 && h > 0 {
				sizes[p-1] = [2]float64{round1(w), round1(h)}
			}
		}
	}
	return sizes
}

// PreviewPagePNG renders one 1-based page to PNG bytes via pdftoppm.
func PreviewPagePNG(pdfPath string, pageNum int, dpi int) ([]byte, int, error) {
	info, err := InspectPDF(pdfPath)
	if err != nil {
		return nil, 0, err
	}
	total := info.PageCount
	if total < 1 {
		total = 1
	}
	if pageNum < 1 {
		pageNum = 1
	}
	if pageNum > total {
		pageNum = total
	}
	if dpi < 60 || dpi > 200 {
		dpi = 110
	}

	tmpDir, err := os.MkdirTemp("", "pdf2epub-preview-*")
	if err != nil {
		return nil, total, err
	}
	defer os.RemoveAll(tmpDir)

	prefix := filepath.Join(tmpDir, "page")
	pStr := strconv.Itoa(pageNum)
	if out, err := runCombinedTimeout(timeoutQuick, "pdftoppm", "-png", "-r", strconv.Itoa(dpi), "-f", pStr, "-l", pStr, "-singlefile", pdfPath, prefix); err != nil {
		return nil, total, fmt.Errorf("pdftoppm gagal: %s", strings.TrimSpace(string(out)))
	}
	data, err := os.ReadFile(prefix + ".png")
	if err != nil {
		return nil, total, err
	}
	return data, total, nil
}

// EditSummary describes changes performed by EditPDFWithCrop.
type EditSummary struct {
	OutputPages  int
	DeletedCount int
	CroppedCount int
}

// EditPDF deletes requested pages using qpdf (preserving original PDF structure).
func EditPDF(pdfPath string, deletePages string) ([]byte, EditSummary, error) {
	return EditPDFWithCrop(pdfPath, deletePages, CropOptions{})
}

// EditPDFWithCrop deletes requested pages and/or crops MediaBox & CropBox via qpdf JSON API.
func EditPDFWithCrop(pdfPath string, deletePages string, crop CropOptions) ([]byte, EditSummary, error) {
	info, err := InspectPDF(pdfPath)
	if err != nil {
		return nil, EditSummary{}, err
	}
	total := info.PageCount
	if total == 0 {
		return nil, EditSummary{}, fmt.Errorf("PDF tidak memiliki halaman")
	}

	delSet := layout.ParsePageSelection(deletePages, total)
	if len(delSet) >= total {
		return nil, EditSummary{}, fmt.Errorf("tidak dapat menghapus semua halaman PDF; sisakan minimal 1 halaman")
	}

	wantCrop := crop.HasCrop()
	if len(delSet) == 0 && !wantCrop {
		raw, err := os.ReadFile(pdfPath)
		return raw, EditSummary{OutputPages: total}, err
	}
	if !hasBin("qpdf") {
		return nil, EditSummary{}, fmt.Errorf("qpdf belum terpasang; diperlukan untuk edit halaman/crop PDF")
	}

	tmpDir, err := os.MkdirTemp("", "pdf2epub-edit-*")
	if err != nil {
		return nil, EditSummary{}, err
	}
	defer os.RemoveAll(tmpDir)

	// Step 1: Crop on original page numbers BEFORE deleting pages (matches UI hint).
	workPath := pdfPath
	croppedCount := 0
	if wantCrop {
		croppedPath := filepath.Join(tmpDir, "cropped.pdf")
		n, err := applyCropViaQPDF(pdfPath, croppedPath, total, crop, delSet, tmpDir)
		if err != nil {
			return nil, EditSummary{}, err
		}
		workPath = croppedPath
		croppedCount = n
	}

	// Step 2: Delete pages if requested.
	var keep []int
	for p := 1; p <= total; p++ {
		if !delSet[p] {
			keep = append(keep, p)
		}
	}
	finalPath := workPath
	if len(delSet) > 0 {
		spec := formatIntRanges(keep)
		finalPath = filepath.Join(tmpDir, "deleted.pdf")
		if out, err := runQPDFTimeout(timeoutQuick, workPath, "--pages", ".", spec, "--", finalPath); err != nil {
			return nil, EditSummary{}, fmt.Errorf("qpdf delete gagal: %s", strings.TrimSpace(string(out)))
		}
	}

	raw, err := os.ReadFile(finalPath)
	if err != nil {
		return nil, EditSummary{}, err
	}
	return raw, EditSummary{
		OutputPages:  len(keep),
		DeletedCount: len(delSet),
		CroppedCount: croppedCount,
	}, nil
}

func applyCropViaQPDF(srcPath, dstPath string, total int, crop CropOptions, delSet map[int]bool, tmpDir string) (int, error) {
	// Export PDF structure as qpdf JSON (version 2)
	rawJSON, err := runQPDFOutputTimeout(timeoutQuick, "--json=2", srcPath)
	if err != nil {
		return 0, fmt.Errorf("qpdf --json gagal: %w", err)
	}

	var doc map[string]any
	if err := json.Unmarshal(rawJSON, &doc); err != nil {
		return 0, fmt.Errorf("gagal membaca JSON qpdf: %w", err)
	}
	pagesRaw, ok := doc["pages"].([]any)
	if !ok {
		return 0, fmt.Errorf("format JSON qpdf tidak memiliki daftar pages")
	}
	qpdfObjs, ok := doc["qpdf"].([]any)
	if !ok || len(qpdfObjs) < 2 {
		return 0, fmt.Errorf("format JSON qpdf tidak memiliki object table")
	}
	objMap, ok := qpdfObjs[1].(map[string]any)
	if !ok {
		return 0, fmt.Errorf("format object table qpdf tidak valid")
	}

	targetSet := map[int]bool{}
	if strings.ToLower(strings.TrimSpace(crop.Scope)) == "selected" {
		targetSet = layout.ParsePageSelection(crop.Pages, total)
	} else {
		for p := 1; p <= total; p++ {
			targetSet[p] = true
		}
	}

	unit := strings.ToLower(strings.TrimSpace(crop.Unit))
	if unit != "pt" {
		unit = "percent"
	}

	updateObjects := map[string]any{}
	croppedCount := 0

	for idx, pItem := range pagesRaw {
		pageNum := idx + 1
		if !targetSet[pageNum] || delSet[pageNum] {
			continue
		}
		pObj, ok := pItem.(map[string]any)
		if !ok {
			continue
		}
		objRef, _ := pObj["object"].(string)
		if objRef == "" {
			continue
		}
		key := "obj:" + objRef
		entry, ok := objMap[key].(map[string]any)
		if !ok {
			continue
		}
		val, ok := entry["value"].(map[string]any)
		if !ok {
			continue
		}
		box := resolveInheritedPageBox(val, objMap)
		if len(box) != 4 {
			continue
		}
		x0, y0, x1, y1 := box[0], box[1], box[2], box[3]
		if x1 <= x0 || y1 <= y0 {
			continue
		}
		w, h := x1-x0, y1-y0
		var ct, cr, cb, cl float64
		if unit == "percent" {
			ct = clampFloat(crop.Top, 0, 45) / 100.0 * h
			cr = clampFloat(crop.Right, 0, 45) / 100.0 * w
			cb = clampFloat(crop.Bottom, 0, 45) / 100.0 * h
			cl = clampFloat(crop.Left, 0, 45) / 100.0 * w
		} else {
			ct = clampFloat(crop.Top, 0, h*0.45)
			cr = clampFloat(crop.Right, 0, w*0.45)
			cb = clampFloat(crop.Bottom, 0, h*0.45)
			cl = clampFloat(crop.Left, 0, w*0.45)
		}
		nx0 := round2(x0 + cl)
		ny0 := round2(y0 + cb)
		nx1 := round2(x1 - cr)
		ny1 := round2(y1 - ct)
		if nx1-nx0 < 10 || ny1-ny0 < 10 {
			continue
		}
		newBox := []float64{nx0, ny0, nx1, ny1}
		val["/MediaBox"] = newBox
		val["/CropBox"] = newBox
		if _, ok := val["/TrimBox"]; ok {
			val["/TrimBox"] = newBox
		}
		if _, ok := val["/BleedBox"]; ok {
			val["/BleedBox"] = newBox
		}
		if _, ok := val["/ArtBox"]; ok {
			val["/ArtBox"] = newBox
		}
		updateObjects[key] = entry
		croppedCount++
	}

	if croppedCount == 0 {
		raw, err := os.ReadFile(srcPath)
		if err != nil {
			return 0, err
		}
		return 0, os.WriteFile(dstPath, raw, 0o600)
	}

	patchPayload := map[string]any{
		"qpdf": []any{
			map[string]any{"jsonversion": 2, "pdfversion": "1.7"},
			updateObjects,
		},
	}
	patchBytes, err := json.Marshal(patchPayload)
	if err != nil {
		return 0, err
	}
	patchPath := filepath.Join(tmpDir, "crop_patch.json")
	if err := os.WriteFile(patchPath, patchBytes, 0o600); err != nil {
		return 0, err
	}

	if out, err := runQPDFTimeout(timeoutQuick, srcPath, "--update-from-json="+patchPath, dstPath); err != nil {
		return 0, fmt.Errorf("qpdf crop gagal: %s", strings.TrimSpace(string(out)))
	}
	return croppedCount, nil
}

func extractFloatSlice(v any) []float64 {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]float64, 0, len(arr))
	for _, it := range arr {
		f, ok := it.(float64)
		if !ok {
			return nil
		}
		out = append(out, f)
	}
	return out
}

func formatIntRanges(pages []int) string {
	if len(pages) == 0 {
		return ""
	}
	sort.Ints(pages)
	var parts []string
	start, prev := pages[0], pages[0]
	for i := 1; i < len(pages); i++ {
		if pages[i] == prev+1 {
			prev = pages[i]
		} else {
			if start == prev {
				parts = append(parts, strconv.Itoa(start))
			} else {
				parts = append(parts, fmt.Sprintf("%d-%d", start, prev))
			}
			start, prev = pages[i], pages[i]
		}
	}
	if start == prev {
		parts = append(parts, strconv.Itoa(start))
	} else {
		parts = append(parts, fmt.Sprintf("%d-%d", start, prev))
	}
	return strings.Join(parts, ",")
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func round1(v float64) float64 {
	return float64(int(v*10+0.5)) / 10.0
}

func round2(v float64) float64 {
	return float64(int(v*100+0.5)) / 100.0
}

func resolveInheritedPageBox(val map[string]any, objMap map[string]any) []float64 {
	if box := extractFloatSlice(val["/CropBox"]); len(box) == 4 {
		return box
	}
	cur := val
	for depth := 0; depth < 12 && cur != nil; depth++ {
		if box := extractFloatSlice(cur["/MediaBox"]); len(box) == 4 {
			return box
		}
		parentRef, ok := cur["/Parent"].(string)
		if !ok || parentRef == "" {
			break
		}
		entry, ok := objMap["obj:"+parentRef].(map[string]any)
		if !ok {
			break
		}
		cur, _ = entry["value"].(map[string]any)
	}
	return nil
}
