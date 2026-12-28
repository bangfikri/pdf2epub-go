package pdf

import (
	"bytes"
	"encoding/xml"
	"io"
	"regexp"
	"strconv"
	"strings"

	"pdf2epub-go/internal/models"
)

var (
	mutoolPageRe = regexp.MustCompile(`#page=(\d+)`)
	wsCollapseRe = regexp.MustCompile(`\s+`)
)

// ExtractOutline extracts PDF outline/bookmark metadata (chapters & sections).
// It tries fast single-page `pdftohtml -xml` first, then falls back to `mutool show outline`.
func ExtractOutline(pdfPath string, totalPages int) []models.HeadingEntry {
	if hasBin("pdftohtml") {
		if raw, err := runOutputTimeout(timeoutQuick, "pdftohtml", "-xml", "-i", "-stdout", "-nodrm", "-f", "1", "-l", "1", pdfPath); err == nil && len(raw) > 0 {
			if entries := parseOutlineFromPDFToHTMLXML(raw, totalPages); len(entries) > 0 {
				return entries
			}
		}
	}
	if hasBin("mutool") {
		if raw, err := runOutputTimeout(timeoutQuick, "mutool", "show", pdfPath, "outline"); err == nil && len(raw) > 0 {
			if entries := parseOutlineFromMutool(raw, totalPages); len(entries) > 0 {
				return entries
			}
		}
	}
	return nil
}

// extractOutlineFallback runs only mutool when pdftohtml XML has already been parsed and yielded no outline.
func extractOutlineMutoolFallback(pdfPath string, totalPages int) []models.HeadingEntry {
	if !hasBin("mutool") {
		return nil
	}
	raw, err := runOutputTimeout(timeoutQuick, "mutool", "show", pdfPath, "outline")
	if err != nil || len(raw) == 0 {
		return nil
	}
	return parseOutlineFromMutool(raw, totalPages)
}

// parseOutlineFromPDFToHTMLXML extracts nested <outline><item page="N">Title</item></outline>
// entries emitted by poppler's `pdftohtml -xml`.
func parseOutlineFromPDFToHTMLXML(raw []byte, totalPages int) []models.HeadingEntry {
	dec := xml.NewDecoder(bytes.NewReader(raw))
	dec.Strict = false
	dec.AutoClose = xml.HTMLAutoClose
	dec.Entity = xml.HTMLEntity

	var (
		out          []models.HeadingEntry
		outlineDepth int
		inItem       bool
		itemPage     int
		itemText     strings.Builder
	)

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			// Stop cleanly on malformed tail without discarding already-parsed items.
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := strings.ToLower(t.Name.Local)
			switch name {
			case "outline":
				outlineDepth++
			case "item":
				if outlineDepth > 0 {
					inItem = true
					itemPage = 0
					itemText.Reset()
					for _, a := range t.Attr {
						if strings.EqualFold(a.Name.Local, "page") {
							if p, convErr := strconv.Atoi(strings.TrimSpace(a.Value)); convErr == nil {
								itemPage = p
							}
						}
					}
				}
			}
		case xml.CharData:
			if inItem {
				itemText.Write(t)
			}
		case xml.EndElement:
			name := strings.ToLower(t.Name.Local)
			switch name {
			case "item":
				if inItem {
					title := cleanOutlineTitle(itemText.String())
					lvl := outlineDepth
					if lvl < 1 {
						lvl = 1
					} else if lvl > 6 {
						lvl = 6
					}
					if title != "" && validOutlinePage(itemPage, totalPages) {
						out = appendUniqueOutline(out, models.HeadingEntry{
							Title: title,
							Level: lvl,
							Page:  itemPage,
						})
					}
					inItem = false
				}
			case "outline":
				if outlineDepth > 0 {
					outlineDepth--
				}
			}
		}
	}
	return out
}

// parseOutlineFromMutool parses output of `mutool show <pdf> outline`.
// Format example:
//
//	-	"Bab 1: Pendahuluan"	#page=1&zoom=100,0,0
//	|		"Subbab 1.1: Latar Belakang"	#page=2&zoom=100,0,0
func parseOutlineFromMutool(raw []byte, totalPages int) []models.HeadingEntry {
	var out []models.HeadingEntry
	for _, rawLine := range strings.Split(string(raw), "\n") {
		line := strings.TrimRight(rawLine, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		// Strip leading tree markers ('-', '|', '+') and count tab depth.
		rest := line
		if len(rest) > 0 && (rest[0] == '-' || rest[0] == '|' || rest[0] == '+') {
			rest = rest[1:]
		}
		tabs := 0
		for strings.HasPrefix(rest, "\t") {
			tabs++
			rest = rest[1:]
		}
		rest = strings.TrimSpace(rest)
		if rest == "" {
			continue
		}

		var title string
		if strings.HasPrefix(rest, `"`) {
			// Find closing unescaped quote.
			var b strings.Builder
			escaped := false
			closed := false
			for i := 1; i < len(rest); i++ {
				ch := rest[i]
				if escaped {
					b.WriteByte(ch)
					escaped = false
					continue
				}
				if ch == '\\' {
					escaped = true
					continue
				}
				if ch == '"' {
					rest = strings.TrimSpace(rest[i+1:])
					closed = true
					break
				}
				b.WriteByte(ch)
			}
			if !closed {
				continue
			}
			title = cleanOutlineTitle(b.String())
		} else {
			parts := strings.SplitN(rest, "\t", 2)
			title = cleanOutlineTitle(parts[0])
			if len(parts) > 1 {
				rest = parts[1]
			} else {
				rest = ""
			}
		}

		page := 0
		if m := mutoolPageRe.FindStringSubmatch(rest); len(m) > 1 {
			if p, err := strconv.Atoi(m[1]); err == nil {
				page = p
			}
		} else if p, err := strconv.Atoi(strings.TrimSpace(rest)); err == nil {
			page = p
		}
		lvl := tabs
		if lvl < 1 {
			lvl = 1
		} else if lvl > 6 {
			lvl = 6
		}
		if title != "" && validOutlinePage(page, totalPages) {
			out = appendUniqueOutline(out, models.HeadingEntry{
				Title: title,
				Level: lvl,
				Page:  page,
			})
		}
	}
	return out
}

func cleanOutlineTitle(s string) string {
	s = strings.TrimSpace(wsCollapseRe.ReplaceAllString(s, " "))
	return s
}

func validOutlinePage(page, totalPages int) bool {
	if page <= 0 {
		return false
	}
	if totalPages > 0 && page > totalPages {
		return false
	}
	return true
}

func appendUniqueOutline(out []models.HeadingEntry, entry models.HeadingEntry) []models.HeadingEntry {
	if len(out) > 0 {
		last := out[len(out)-1]
		if last.Title == entry.Title && last.Page == entry.Page {
			return out
		}
	}
	return append(out, entry)
}
