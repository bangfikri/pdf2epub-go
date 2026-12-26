package layout

import (
	"image"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"pdf2epub-go/internal/models"
)

var (
	nonLatinFontHints = []string{
		"qcf_", "kfgqpc", "uthman", "naskh", "amiri", "scheherazade",
		"traditional arabic", "arab", "me_quran", "pdms_saleem", "rizqu",
		"noto sans arabic", "noto naskh arabic", "arabic",
	}
	vowelWordRe = regexp.MustCompile(`[aeiouAEIOU]`)
	alphaNumRe  = regexp.MustCompile(`[A-Za-z0-9]+`)
	latinToken  = regexp.MustCompile(`[A-Za-z]{2,}`)
)

// ParsePageSelection parses 1-based comma/range specs like "1, 3-5, 10".
func ParsePageSelection(spec string, maxPages int) map[int]bool {
	out := make(map[int]bool)
	raw := strings.TrimSpace(spec)
	if raw == "" {
		return out
	}
	for _, part := range strings.Split(raw, ",") {
		tok := strings.TrimSpace(part)
		if tok == "" {
			continue
		}
		if strings.Contains(tok, "-") {
			bounds := strings.SplitN(tok, "-", 2)
			a, errA := strconv.Atoi(strings.TrimSpace(bounds[0]))
			b, errB := strconv.Atoi(strings.TrimSpace(bounds[1]))
			if errA != nil || errB != nil {
				continue
			}
			if a > b {
				a, b = b, a
			}
			if a < 1 {
				a = 1
			}
			if maxPages > 0 && b > maxPages {
				b = maxPages
			}
			for p := a; p <= b; p++ {
				out[p] = true
			}
		} else {
			n, err := strconv.Atoi(tok)
			if err != nil || n < 1 {
				continue
			}
			if maxPages > 0 && n > maxPages {
				continue
			}
			out[n] = true
		}
	}
	return out
}

// IsBlankImage detects solid white or solid black blank pages quickly via strided sampling.
func IsBlankImage(img image.Image) bool {
	if img == nil {
		return false
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 10 || h < 10 {
		return true
	}
	stepX := w / 64
	if stepX < 1 {
		stepX = 1
	}
	stepY := h / 64
	if stepY < 1 {
		stepY = 1
	}
	var total, whiteCount, blackCount int
	var sum, sumSq float64
	for y := b.Min.Y; y < b.Max.Y; y += stepY {
		for x := b.Min.X; x < b.Max.X; x += stepX {
			r, g, bl, _ := img.At(x, y).RGBA()
			lum := (0.299*float64(r) + 0.587*float64(g) + 0.114*float64(bl)) / 257.0
			sum += lum
			sumSq += lum * lum
			if lum >= 245 {
				whiteCount++
			} else if lum <= 15 {
				blackCount++
			}
			total++
		}
	}
	if total == 0 {
		return true
	}
	mean := sum / float64(total)
	variance := (sumSq / float64(total)) - (mean * mean)
	if variance < 0 {
		variance = 0
	}
	stdDev := math.Sqrt(variance)
	whiteRatio := float64(whiteCount) / float64(total)
	blackRatio := float64(blackCount) / float64(total)
	return (whiteRatio > 0.996 && stdDev < 6.0) || (blackRatio > 0.996 && stdDev < 6.0)
}

// HasNonLatinScript reports whether text contains Arabic, CJK, Hebrew, Devanagari, Thai, etc.
func HasNonLatinScript(s string) bool {
	for _, r := range s {
		if unicode.In(r,
			unicode.Arabic,
			unicode.Hebrew,
			unicode.Han,
			unicode.Hiragana,
			unicode.Katakana,
			unicode.Hangul,
			unicode.Devanagari,
			unicode.Thai,
			unicode.Syriac,
		) {
			return true
		}
	}
	return false
}

// HasNonLatinFont reports whether any font name hints at Quranic/Arabic glyph encoding.
func HasNonLatinFont(fontNames []string) bool {
	for _, fn := range fontNames {
		low := strings.ToLower(fn)
		for _, hint := range nonLatinFontHints {
			if strings.Contains(low, hint) {
				return true
			}
		}
	}
	return false
}

// IsGarbledOCRLine catches Tesseract eng+ind misreads of Arabic script in scanned PDFs.
func IsGarbledOCRLine(line models.TextLine) bool {
	if line.Source != "ocr" {
		return false
	}
	txt := strings.TrimSpace(line.Text)
	if len([]rune(txt)) < 4 {
		return false
	}
	if line.Confidence > 0 && line.Confidence < 62.0 {
		return true
	}
	if line.Confidence >= 62.0 && line.Confidence <= 75.0 {
		tokens := alphaNumRe.FindAllString(txt, -1)
		if len(tokens) == 0 {
			return false
		}
		weird := 0
		for _, tok := range tokens {
			if len(tok) <= 2 && strings.ToUpper(tok) == tok {
				weird++
				continue
			}
			if !vowelWordRe.MatchString(tok) && len(tok) >= 3 {
				weird++
				continue
			}
			if len(latinToken.FindString(tok)) == 0 {
				weird++
			}
		}
		return float64(weird)/float64(len(tokens)) >= 0.45
	}
	return false
}

// IsCenteredLine checks whether a line's horizontal center aligns with page center
// and has symmetric margins significantly narrower than full text width.
func IsCenteredLine(line models.TextLine, pageWidth float64) bool {
	if pageWidth <= 0 {
		return false
	}
	w := line.BBox.X1 - line.BBox.X0
	if w <= 0 || w >= pageWidth*0.72 {
		return false
	}
	leftMargin := line.BBox.X0
	rightMargin := pageWidth - line.BBox.X1
	if leftMargin < pageWidth*0.10 || rightMargin < pageWidth*0.10 {
		return false
	}
	center := (line.BBox.X0 + line.BBox.X1) / 2.0
	pageCenter := pageWidth / 2.0
	return math.Abs(center-pageCenter) <= pageWidth*0.06
}
