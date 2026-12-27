package models

// BBox holds PDF-point or pixel coordinates (X0, Y0, X1, Y1).
type BBox struct {
	X0 float64 `json:"x0"`
	Y0 float64 `json:"y0"`
	X1 float64 `json:"x1"`
	Y1 float64 `json:"y1"`
}

// TextSpan represents an inline styled run inside a TextLine.
type TextSpan struct {
	Text        string  `json:"text"`
	FontName    string  `json:"font_name,omitempty"`
	FontSize    float64 `json:"font_size,omitempty"`
	Bold        bool    `json:"bold,omitempty"`
	Italic      bool    `json:"italic,omitempty"`
	Monospace   bool    `json:"monospace,omitempty"`
	Superscript bool    `json:"superscript,omitempty"`
}

// TextLine represents one extracted line (digital, OCR, or cropped inline image block).
type TextLine struct {
	Text        string     `json:"text"`
	BBox        BBox       `json:"bbox"`
	FontSize    float64    `json:"font_size"`
	FontNames   []string   `json:"font_names,omitempty"`
	Source      string     `json:"source"` // "digital" | "ocr" | "image"
	Confidence  float64    `json:"confidence"`
	Spans       []TextSpan `json:"spans,omitempty"`
	ImageID     string     `json:"image_id,omitempty"`
	BlockKind   string     `json:"block_kind,omitempty"` // "" | "non_latin" | "center"
	InlineImage bool       `json:"inline_image,omitempty"`
}

// ImageAsset stores encoded image bytes ready for embedding into EPUB.
type ImageAsset struct {
	ID        string `json:"id"`
	Filename  string `json:"filename"`
	MediaType string `json:"media_type"`
	Data      []byte `json:"-"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	SHA256    string `json:"sha256,omitempty"`
	Alt       string `json:"alt,omitempty"`
	Inline    bool   `json:"inline,omitempty"`
}

// Footnote represents a separated footnote entry linked back to body text.
type Footnote struct {
	ID     string `json:"id"`
	Marker string `json:"marker"`
	Text   string `json:"text"`
	Page   int    `json:"page"`
}

// HeadingEntry represents a TOC entry (from PDF outline metadata).
type HeadingEntry struct {
	Title string `json:"title"`
	Level int    `json:"level"`
	Page  int    `json:"page"`
}

// PageData holds analyzed content for one PDF page.
type PageData struct {
	PageNumber  int          `json:"page_number"`
	Width       float64      `json:"width"`
	Height      float64      `json:"height"`
	Lines       []TextLine   `json:"lines"`
	Images      []ImageAsset `json:"images,omitempty"`
	Footnotes   []Footnote   `json:"footnotes,omitempty"`
	DisplayOnly bool         `json:"display_only,omitempty"`
	DisplayImg  *ImageAsset  `json:"-"`
	Blank       bool         `json:"blank,omitempty"`
	Excluded    bool         `json:"excluded,omitempty"`
	UsedOCR     bool         `json:"used_ocr,omitempty"`
}

// DocumentMetadata stores PDF/EPUB bibliographic metadata.
type DocumentMetadata struct {
	Title    string `json:"title"`
	Author   string `json:"author"`
	Subject  string `json:"subject"`
	Language string `json:"language"`
	Creator  string `json:"creator"`
	Producer string `json:"producer"`
}

// DocumentData is the full analyzed PDF handed to the EPUB builder.
type DocumentData struct {
	SourcePath string           `json:"source_path"`
	Metadata   DocumentMetadata `json:"metadata"`
	Pages      []PageData       `json:"pages"`
	Cover      *ImageAsset      `json:"-"`
	TOC        []HeadingEntry   `json:"toc,omitempty"`
	Stats      map[string]any   `json:"stats"`
	Backend    string           `json:"backend"`
}

// ConvertOptions mirrors the Web UI / CLI options for EPUB conversion.
type ConvertOptions struct {
	Formats                    []string `json:"formats"`
	ImageOnlyPages             string   `json:"image_only_pages"`
	ExcludePages               string   `json:"exclude_pages"`
	RemoveBlankPages           bool     `json:"remove_blank_pages"`
	PreserveDisplayPages       bool     `json:"preserve_display_pages_as_image"`
	AllPagesAsImage            bool     `json:"all_pages_as_image"`
	NonLatinAsImage            bool     `json:"non_latin_as_image"`
	CenterAlignAsImage         bool     `json:"center_align_as_image"`
	DisplayPageFontRatio       float64  `json:"display_page_font_ratio"`
	DisplayPageDPI             int      `json:"display_page_dpi"`
	FormatDialogue             bool     `json:"format_dialogue"`
	PreserveFontStyles         bool     `json:"preserve_font_styles"`
	TocFromMetadataOnly        bool     `json:"toc_from_metadata_only"`
	RemovePageNumbers          bool     `json:"remove_page_numbers"`
	SeparateFootnotes          bool     `json:"separate_footnotes"`
	FootnoteFontRatio          float64  `json:"footnote_font_ratio"`
	CoverFromFirstPage         bool     `json:"cover_from_first_page"`
	UseSourceFilename          bool     `json:"use_source_filename"`
	OCREnabled                 bool     `json:"ocr_enabled"`
	OCRLanguages               string   `json:"ocr_languages"`
	OCRDPI                     int      `json:"ocr_dpi"`
	MinOCRConfidence           float64  `json:"min_ocr_confidence"`
	MaskEmbeddedImages         bool     `json:"mask_embedded_images"`
	FilterDiagramNoise         bool     `json:"filter_diagram_noise"`
	ExtractImages              bool     `json:"extract_images"`
	ImageQuality               int      `json:"image_quality"`
	ContinuousFlow             bool     `json:"continuous_flow"`
	ExternalCoverPath          string   `json:"-"`
	Workers                    int      `json:"-"`
	BatchMode                  string   `json:"batch_mode"`
}
