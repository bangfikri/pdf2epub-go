package text

import (
	"regexp"
	"strings"

	"pdf2epub-go/internal/models"
)

var (
	marginNumRe = regexp.MustCompile(`(?i)^\s*(?:(?:halaman|page|hal\.?)\s*)?(?:\d+|[ivxlcdm]{1,6})\s*$`)
	dialogueRe  = regexp.MustCompile(`^([A-ZÀ-Ÿ][A-Za-zÀ-ÿ0-9 '\-]{1,24})\s*:\s+(.+)$`)
	footnoteRe  = regexp.MustCompile(`^\s*(\d{1,3}|\*|†|‡|\[\d{1,3}\])\s+(.+)$`)
)

// CleanDocument applies optional page-number removal and footnote separation
// across all analyzed pages, updating doc.Stats counts.
func CleanDocument(doc *models.DocumentData, opts models.ConvertOptions) {
	removedNums := 0
	fnCount := 0
	for i := range doc.Pages {
		pg := &doc.Pages[i]
		if pg.DisplayOnly || pg.Blank || pg.Excluded || len(pg.Lines) == 0 {
			continue
		}
		var kept []models.TextLine
		for _, ln := range pg.Lines {
			if ln.InlineImage {
				kept = append(kept, ln)
				continue
			}
			txt := strings.TrimSpace(ln.Text)
			if opts.RemovePageNumbers && pg.Height > 0 {
				isMargin := ln.BBox.Y0 < pg.Height*0.11 || ln.BBox.Y1 > pg.Height*0.89
				if isMargin && marginNumRe.MatchString(txt) {
					removedNums++
					continue
				}
			}
			if opts.SeparateFootnotes && pg.Height > 0 && ln.BBox.Y0 >= pg.Height*0.72 {
				if m := footnoteRe.FindStringSubmatch(txt); m != nil && len(m[2]) >= 8 {
					fnCount++
					pg.Footnotes = append(pg.Footnotes, models.Footnote{
						ID:     "fn_" + strings.ReplaceAll(strings.Trim(m[1], "[]"), "*", "star"),
						Marker: m[1],
						Text:   strings.TrimSpace(m[2]),
						Page:   pg.PageNumber,
					})
					continue
				}
			}
			kept = append(kept, ln)
		}
		pg.Lines = kept
	}
	doc.Stats["removed_page_numbers"] = removedNums
	doc.Stats["footnotes_count"] = fnCount
}

// SplitDialogue returns speaker and line when text matches dialogue pattern "Name : speech".
var nonDialogueLabels = map[string]bool{
	"isbn": true, "issn": true, "doi": true, "url": true, "http": true, "https": true,
	"email": true, "e-mail": true, "telp": true, "telepon": true, "fax": true,
	"cetakan": true, "edisi": true, "editor": true, "alih bahasa": true,
	"penerjemah": true, "penerbit": true, "ilustrator": true, "ilustrasi": true,
	"desain": true, "tata letak": true, "layout": true, "copyright": true,
	"hak cipta": true, "diterbitkan": true, "dicetak": true, "sumber": true,
	"catatan": true, "catatan kaki": true, "perhatian": true, "peringatan": true,
}

func isMetadataLabel(label string) bool {
	low := strings.ToLower(strings.TrimSpace(label))
	if nonDialogueLabels[low] {
		return true
	}
	for _, prefix := range []string{"cetakan ", "edisi ", "ilustrator ", "desain ", "penata ", "korektor ", "penyunting ", "penerjemah "} {
		if strings.HasPrefix(low, prefix) {
			return true
		}
	}
	return false
}

func SplitDialogue(s string) (string, string, bool) {
	m := dialogueRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return "", "", false
	}
	spk := strings.TrimSpace(m[1])
	if isMetadataLabel(spk) {
		return "", "", false
	}
	return spk, strings.TrimSpace(m[2]), true
}
