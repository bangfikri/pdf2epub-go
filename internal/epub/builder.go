package epub

import (
	"archive/zip"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"pdf2epub-go/internal/models"
	"pdf2epub-go/internal/text"
)

var (
	sentenceEndRe = regexp.MustCompile(`[.!?…"”’\)\]]\s*$`)
	listItemRe    = regexp.MustCompile(`^(?:[•◦▪‣\-–—*]\s+|\d+[.)]\s+|[a-zA-Z][.)]\s+)`)
	emDashParaRe  = regexp.MustCompile(`^—\s*\S`)
)

// Build writes a valid EPUB 3 archive to outPath using pure Go stdlib.
func Build(doc *models.DocumentData, opts models.ConvertOptions, outPath string) error {
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return err
	}
	f, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer f.Close()

	zw := zip.NewWriter(f)
	defer zw.Close()

	// 1. mimetype MUST be the first entry and MUST be stored uncompressed (ZIP_STORED).
	mh := &zip.FileHeader{
		Name:   "mimetype",
		Method: zip.Store,
	}
	mw, err := zw.CreateHeader(mh)
	if err != nil {
		return err
	}
	if _, err := mw.Write([]byte("application/epub+zip")); err != nil {
		return err
	}

	// 2. META-INF/container.xml
	if err := addZipText(zw, "META-INF/container.xml", `<?xml version="1.0" encoding="UTF-8"?>
<container version="1.0" xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles>
    <rootfile full-path="OEBPS/content.opf" media-type="application/oebps-package+xml"/>
  </rootfiles>
</container>
`); err != nil {
		return err
	}

	// Collect unique images (SHA-256 deduplication)
	type imgEntry struct {
		asset models.ImageAsset
		href  string
	}
	shaMap := make(map[string]imgEntry)
	var manifestImgs []imgEntry
	registerImg := func(a models.ImageAsset) imgEntry {
		if a.SHA256 != "" {
			if existing, ok := shaMap[a.SHA256]; ok {
				return existing
			}
		}
		entry := imgEntry{asset: a, href: "images/" + a.Filename}
		if a.SHA256 != "" {
			shaMap[a.SHA256] = entry
		}
		manifestImgs = append(manifestImgs, entry)
		return entry
	}

	// 3. Cover image + cover.xhtml
	hasCover := doc.Cover != nil && len(doc.Cover.Data) > 0
	var coverEntry imgEntry
	if hasCover {
		coverEntry = registerImg(*doc.Cover)
		if err := addZipText(zw, "OEBPS/cover.xhtml", fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE html>
<html xmlns="http://www.w3.org/1999/xhtml" lang="%s">
<head>
  <meta charset="utf-8"/>
  <title>Cover</title>
  <link rel="stylesheet" type="text/css" href="styles.css"/>
</head>
<body class="cover-page">
  <div class="cover-wrap"><img src="%s" alt="Cover" class="cover-img"/></div>
</body>
</html>
`, html.EscapeString(langOrDefault(doc.Metadata.Language)), html.EscapeString(coverEntry.href))); err != nil {
			return err
		}
	}

	// 4. Build content.xhtml with clean paragraph reflow and embedded content images.
	var body strings.Builder
	var allFootnotes []models.Footnote
	imgCount := 0

	var (
		curKind        = "paragraph"
		curSpeaker     = ""
		curSpans       []models.TextSpan
		pendingMerge   = false
		hasOpenPara    = false
	)

	flushParagraph := func() {
		if !hasOpenPara {
			return
		}
		spans := cleanParagraphSpans(curSpans)
		if len(spans) > 0 {
			switch curKind {
			case "dialogue":
				body.WriteString(fmt.Sprintf(
					`  <p class="dialogue"><span class="speaker">%s:</span> %s</p>`+"\n",
					html.EscapeString(curSpeaker),
					renderSpansHTML(spans, opts.PreserveFontStyles),
				))
			case "list_item":
				body.WriteString("  <p class=\"list-item\">" + renderSpansHTML(spans, opts.PreserveFontStyles) + "</p>\n")
			default:
				body.WriteString("  <p>" + renderSpansHTML(spans, opts.PreserveFontStyles) + "</p>\n")
			}
		}
		curKind = "paragraph"
		curSpeaker = ""
		curSpans = nil
		hasOpenPara = false
		pendingMerge = false
	}

	// Map PDF outline / TOC entries onto emitted pages so anchors and nav.xhtml match.
	type tocAnchor struct {
		id    string
		title string
		level int
	}
	var emittedPages []int
	for _, pg := range doc.Pages {
		if pg.Blank || pg.Excluded {
			continue
		}
		emittedPages = append(emittedPages, pg.PageNumber)
	}
	var tocLinks []tocAnchor
	anchorsByPage := make(map[int][]tocAnchor)
	if len(doc.TOC) > 0 && len(emittedPages) > 0 {
		for i, entry := range doc.TOC {
			title := strings.TrimSpace(entry.Title)
			if title == "" {
				continue
			}
			lvl := entry.Level
			if lvl < 1 {
				lvl = 1
			} else if lvl > 6 {
				lvl = 6
			}
			targetPage := emittedPages[len(emittedPages)-1]
			for _, ep := range emittedPages {
				if ep >= entry.Page {
					targetPage = ep
					break
				}
			}
			anc := tocAnchor{
				id:    fmt.Sprintf("ch-%d", i+1),
				title: title,
				level: lvl,
			}
			tocLinks = append(tocLinks, anc)
			anchorsByPage[targetPage] = append(anchorsByPage[targetPage], anc)
		}
	}

	for _, pg := range doc.Pages {
		if pg.Blank || pg.Excluded {
			continue
		}
		if ancs := anchorsByPage[pg.PageNumber]; len(ancs) > 0 {
			flushParagraph()
			for _, anc := range ancs {
				body.WriteString(fmt.Sprintf(`  <div id="%s" class="toc-anchor"></div>`+"\n", html.EscapeString(anc.id)))
			}
		}
		if pg.DisplayOnly && pg.DisplayImg != nil && len(pg.DisplayImg.Data) > 0 {
			flushParagraph()
			ent := registerImg(*pg.DisplayImg)
			imgCount++
			body.WriteString(fmt.Sprintf(
				`  <div class="display-page"><img src="%s" alt="%s" class="page-img"/></div>`+"\n",
				html.EscapeString(ent.href),
				html.EscapeString(pg.DisplayImg.Alt),
			))
			continue
		}

		imgByID := make(map[string]models.ImageAsset, len(pg.Images))
		for _, a := range pg.Images {
			imgByID[a.ID] = a
		}

		// Estimate typical right edge of body lines on this page for short-line break detection.
		pageMaxX1 := 0.0
		for _, ln := range pg.Lines {
			if ln.InlineImage {
				continue
			}
			if len([]rune(strings.TrimSpace(ln.Text))) >= 20 && ln.BBox.X1 > pageMaxX1 {
				pageMaxX1 = ln.BBox.X1
			}
		}

		var prevLine *models.TextLine
		for i := range pg.Lines {
			ln := &pg.Lines[i]
			if ln.InlineImage {
				flushParagraph()
				if a, ok := imgByID[ln.ImageID]; ok {
					ent := registerImg(a)
					imgCount++
					cls := "inline-crop"
					imgCls := "crop-img"
					switch ln.BlockKind {
					case "center":
						cls = "center-crop"
					case "content_image":
						cls = "content-image"
						imgCls = "content-img"
					}
					body.WriteString(fmt.Sprintf(
						`  <p class="%s"><img src="%s" alt="%s" class="%s"/></p>`+"\n",
						cls,
						html.EscapeString(ent.href),
						html.EscapeString(a.Alt),
						imgCls,
					))
				}
				prevLine = nil
				continue
			}

			txt := strings.TrimSpace(ln.Text)
			if txt == "" {
				continue
			}

			// List items always start their own paragraph.
			if listItemRe.MatchString(txt) {
				flushParagraph()
				curKind = "list_item"
				curSpans = appendLineSpans(nil, lineToSpans(ln))
				hasOpenPara = true
				prevLine = ln
				continue
			}

			// Recognize dialogue turns ("Speaker: speech").
			if spk, speech, ok := text.SplitDialogue(txt); ok {
				flushParagraph()
				if opts.FormatDialogue {
					curKind = "dialogue"
					curSpeaker = spk
					curSpans = []models.TextSpan{{Text: speech, FontSize: ln.FontSize}}
				} else {
					curKind = "paragraph"
					curSpans = appendLineSpans(nil, lineToSpans(ln))
				}
				hasOpenPara = true
				prevLine = ln
				continue
			}

			// Em-dash attributions/interjections always start a new paragraph.
			if emDashParaRe.MatchString(txt) {
				flushParagraph()
				curKind = "paragraph"
				curSpans = appendLineSpans(nil, lineToSpans(ln))
				hasOpenPara = true
				prevLine = ln
				continue
			}

			if !hasOpenPara {
				curKind = "paragraph"
				curSpans = appendLineSpans(nil, lineToSpans(ln))
				hasOpenPara = true
			} else if pendingMerge && opts.ContinuousFlow {
				curSpans = appendLineSpans(curSpans, lineToSpans(ln))
				pendingMerge = false
			} else if prevLine != nil {
				verticalGap := ln.BBox.Y0 - prevLine.BBox.Y1
				lineHeight := prevLine.BBox.Y1 - prevLine.BBox.Y0
				if lineHeight < 8 {
					lineHeight = 12
				}
				prevText := strings.TrimSpace(prevLine.Text)
				prevEnded := sentenceEndRe.MatchString(prevText)
				isLargeGap := verticalGap > lineHeight*0.85
				isIndentNewPara := ln.BBox.X0-prevLine.BBox.X0 > 14.0 && prevEnded
				isShortPrevBreak := prevEnded && pageMaxX1 > 0 &&
					prevLine.BBox.X1 < pageMaxX1-45.0 &&
					prevLine.BBox.X1 < pageMaxX1*0.82
				isListContinue := curKind == "list_item" && verticalGap <= lineHeight*0.85 && !prevEnded

				if (isLargeGap || isIndentNewPara || isShortPrevBreak) && !isListContinue {
					flushParagraph()
					curKind = "paragraph"
					curSpans = appendLineSpans(nil, lineToSpans(ln))
					hasOpenPara = true
				} else {
					curSpans = appendLineSpans(curSpans, lineToSpans(ln))
				}
			} else {
				curSpans = appendLineSpans(curSpans, lineToSpans(ln))
			}

			prevLine = ln
		}

		if hasOpenPara {
			tail := strings.TrimSpace(spansPlainText(curSpans))
			if opts.ContinuousFlow && tail != "" && !sentenceEndRe.MatchString(tail) {
				pendingMerge = true
			} else {
				flushParagraph()
			}
		}

		allFootnotes = append(allFootnotes, pg.Footnotes...)
	}
	flushParagraph()

	if len(allFootnotes) > 0 {
		body.WriteString(`  <section class="footnotes" epub:type="footnotes">` + "\n")
		body.WriteString("    <h2>Catatan Kaki</h2>\n    <ol>\n")
		for _, fn := range allFootnotes {
			body.WriteString(fmt.Sprintf(
				`      <li id="%s"><span class="fn-marker">%s</span> %s</li>`+"\n",
				html.EscapeString(fn.ID),
				html.EscapeString(fn.Marker),
				html.EscapeString(fn.Text),
			))
		}
		body.WriteString("    </ol>\n  </section>\n")
	}

	doc.Stats["content_images_count"] = imgCount

	lang := langOrDefault(doc.Metadata.Language)
	title := strings.TrimSpace(doc.Metadata.Title)
	if title == "" {
		title = "Untitled Document"
	}
	contentXHTML := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE html>
<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops" lang="%s">
<head>
  <meta charset="utf-8"/>
  <title>%s</title>
  <link rel="stylesheet" type="text/css" href="styles.css"/>
</head>
<body>
%s</body>
</html>
`, html.EscapeString(lang), html.EscapeString(title), body.String())
	if err := addZipText(zw, "OEBPS/content.xhtml", contentXHTML); err != nil {
		return err
	}

	// 5. Write image entries
	for _, ent := range manifestImgs {
		if err := addZipBytes(zw, "OEBPS/"+ent.href, ent.asset.Data); err != nil {
			return err
		}
	}

	// 6. styles.css
	fnRatio := opts.FootnoteFontRatio
	if fnRatio <= 0 {
		fnRatio = 0.82
	}
	css := fmt.Sprintf(`body {
  font-family: serif;
  line-height: 1.55;
  margin: 4%% 5%%;
}
p {
  margin: 0 0 0.7em 0;
  text-align: justify;
}
p.dialogue {
  padding-left: 1.2em;
  text-indent: -1.2em;
}
p.list-item {
  padding-left: 1.2em;
  text-indent: -0.8em;
}
span.speaker { font-weight: bold; }
.cover-page { margin: 0; padding: 0; text-align: center; }
.cover-img, .page-img, .crop-img, .content-img { max-width: 100%%; height: auto; display: block; margin: 0 auto; }
p.inline-crop, p.center-crop, p.content-image { text-align: center; margin: 0.8em auto; }
section.footnotes { margin-top: 2em; padding-top: 0.8em; border-top: 1px solid #999; font-size: %.2fem; }
section.footnotes ol { padding-left: 1.4em; }
.toc-anchor { height: 0; margin: 0; padding: 0; }
`, fnRatio)
	if err := addZipText(zw, "OEBPS/styles.css", css); err != nil {
		return err
	}

	// 7. nav.xhtml (EPUB 3 Navigation)
	var navList strings.Builder
	if len(tocLinks) == 0 {
		navList.WriteString("    <ol>\n      <li><a href=\"content.xhtml\">Mulai Membaca</a></li>\n    </ol>\n")
	} else {
		// Build valid nested EPUB 3 <ol> tree from normalized heading levels.
		curLevel := 0
		openLI := false
		for _, anc := range tocLinks {
			lvl := anc.level
			if lvl > curLevel+1 {
				lvl = curLevel + 1
			}
			for lvl > curLevel {
				if curLevel > 0 && !openLI {
					navList.WriteString(strings.Repeat("  ", curLevel+2) + "<li>\n")
					openLI = true
				}
				navList.WriteString(strings.Repeat("  ", curLevel+2) + "<ol>\n")
				curLevel++
				openLI = false
			}
			for lvl < curLevel {
				if openLI {
					navList.WriteString("</li>\n")
					openLI = false
				}
				curLevel--
				navList.WriteString(strings.Repeat("  ", curLevel+2) + "</ol>\n")
				navList.WriteString(strings.Repeat("  ", curLevel+2) + "</li>\n")
			}
			if openLI {
				navList.WriteString("</li>\n")
			}
			navList.WriteString(fmt.Sprintf(`%s<li><a href="content.xhtml#%s">%s</a>`,
				strings.Repeat("  ", curLevel+2),
				html.EscapeString(anc.id),
				html.EscapeString(anc.title),
			))
			openLI = true
		}
		for curLevel > 0 {
			if openLI {
				navList.WriteString("</li>\n")
				openLI = false
			}
			curLevel--
			navList.WriteString(strings.Repeat("  ", curLevel+2) + "</ol>\n")
			if curLevel > 0 {
				navList.WriteString(strings.Repeat("  ", curLevel+2) + "</li>\n")
			}
		}
	}
	navXHTML := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE html>
<html xmlns="http://www.w3.org/1999/xhtml" xmlns:epub="http://www.idpf.org/2007/ops" lang="%s">
<head>
  <meta charset="utf-8"/>
  <title>Daftar Isi</title>
</head>
<body>
  <nav epub:type="toc" id="toc">
    <h1>Daftar Isi</h1>
%s  </nav>
</body>
</html>
`, html.EscapeString(lang), navList.String())
	if err := addZipText(zw, "OEBPS/nav.xhtml", navXHTML); err != nil {
		return err
	}

	// 8. content.opf
	uid := "urn:uuid:" + randomHex(16)
	modified := time.Now().UTC().Format("2006-01-02T15:04:05Z")

	var manifest strings.Builder
	var spine strings.Builder
	manifest.WriteString(`    <item id="nav" href="nav.xhtml" media-type="application/xhtml+xml" properties="nav"/>` + "\n")
	manifest.WriteString(`    <item id="css" href="styles.css" media-type="text/css"/>` + "\n")
	if hasCover {
		manifest.WriteString(`    <item id="cover-page" href="cover.xhtml" media-type="application/xhtml+xml"/>` + "\n")
		spine.WriteString(`    <itemref idref="cover-page"/>` + "\n")
	}
	manifest.WriteString(`    <item id="content" href="content.xhtml" media-type="application/xhtml+xml"/>` + "\n")
	spine.WriteString(`    <itemref idref="content"/>` + "\n")

	for i, ent := range manifestImgs {
		props := ""
		if hasCover && ent.href == coverEntry.href {
			props = ` properties="cover-image"`
		}
		mt := ent.asset.MediaType
		if mt == "" {
			mt = "image/jpeg"
		}
		manifest.WriteString(fmt.Sprintf(
			`    <item id="img-%d" href="%s" media-type="%s"%s/>`+"\n",
			i+1,
			html.EscapeString(ent.href),
			html.EscapeString(mt),
			props,
		))
	}

	author := strings.TrimSpace(doc.Metadata.Author)
	var creatorXML string
	if author != "" {
		creatorXML = fmt.Sprintf("    <dc:creator>%s</dc:creator>\n", html.EscapeString(author))
	}
	opf := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0" unique-identifier="pub-id">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:identifier id="pub-id">%s</dc:identifier>
    <dc:title>%s</dc:title>
    <dc:language>%s</dc:language>
%s    <dc:publisher>PDF Converter</dc:publisher>
    <meta property="dcterms:modified">%s</meta>
  </metadata>
  <manifest>
%s  </manifest>
  <spine>
%s  </spine>
</package>
`, uid, html.EscapeString(title), html.EscapeString(lang), creatorXML, modified, manifest.String(), spine.String())

	return addZipText(zw, "OEBPS/content.opf", opf)
}

func lineToSpans(ln *models.TextLine) []models.TextSpan {
	if len(ln.Spans) > 0 {
		out := make([]models.TextSpan, 0, len(ln.Spans))
		for _, sp := range ln.Spans {
			if sp.Text != "" {
				out = append(out, sp)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return []models.TextSpan{{
		Text:     strings.TrimSpace(ln.Text),
		FontSize: ln.FontSize,
	}}
}

func appendLineSpans(acc, lineSpans []models.TextSpan) []models.TextSpan {
	if len(lineSpans) == 0 {
		return acc
	}
	if len(acc) > 0 {
		prevTail := strings.TrimRight(acc[len(acc)-1].Text, " \t\r\n")
		firstHead := strings.TrimLeft(lineSpans[0].Text, " \t\r\n")
		// Repair soft hyphenation across wrapped lines (e.g. "kema-\njuan" -> "kemajuan").
		if strings.HasSuffix(prevTail, "-") && len(prevTail) > 1 && firstHead != "" {
			prevRunes := []rune(prevTail)
			nextRunes := []rune(firstHead)
			if unicode.IsLetter(prevRunes[len(prevRunes)-2]) && unicode.IsLower(nextRunes[0]) {
				acc[len(acc)-1].Text = string(prevRunes[:len(prevRunes)-1])
				lineSpans = append([]models.TextSpan{{
					Text:        firstHead,
					FontName:    lineSpans[0].FontName,
					FontSize:    lineSpans[0].FontSize,
					Bold:        lineSpans[0].Bold,
					Italic:      lineSpans[0].Italic,
					Monospace:   lineSpans[0].Monospace,
					Superscript: lineSpans[0].Superscript,
				}}, lineSpans[1:]...)
				return append(acc, lineSpans...)
			}
		}
		last := acc[len(acc)-1]
		acc = append(acc, models.TextSpan{
			Text:     " ",
			FontName: last.FontName,
			FontSize: last.FontSize,
		})
	}
	return append(acc, lineSpans...)
}

func cleanParagraphSpans(spans []models.TextSpan) []models.TextSpan {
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

func spansPlainText(spans []models.TextSpan) string {
	var b strings.Builder
	for _, sp := range spans {
		b.WriteString(sp.Text)
	}
	return b.String()
}

func renderSpansHTML(spans []models.TextSpan, preserveStyles bool) string {
	if !preserveStyles {
		return html.EscapeString(strings.TrimSpace(spansPlainText(spans)))
	}
	var sb strings.Builder
	for _, sp := range spans {
		part := html.EscapeString(sp.Text)
		if sp.Bold && sp.Italic {
			part = "<strong><em>" + part + "</em></strong>"
		} else if sp.Bold {
			part = "<strong>" + part + "</strong>"
		} else if sp.Italic {
			part = "<em>" + part + "</em>"
		}
		sb.WriteString(part)
	}
	return sb.String()
}

func addZipText(zw *zip.Writer, name, content string) error {
	return addZipBytes(zw, name, []byte(content))
}

func addZipBytes(zw *zip.Writer, name string, data []byte) error {
	w, err := zw.Create(name)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

func langOrDefault(lang string) string {
	l := strings.TrimSpace(lang)
	if l == "" {
		return "id"
	}
	return l
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
