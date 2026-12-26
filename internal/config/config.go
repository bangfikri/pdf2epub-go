package config

import (
	"pdf2epub-go/internal/models"
)

// DefaultOptions returns the approved Section 3 defaults:
// 6 checked: removeBlankPages, preserveFontStyles, separateFootnotes,
// coverFromFirstPage, ocrEnabled, extractImages.
func DefaultOptions() models.ConvertOptions {
	return models.ConvertOptions{
		Formats:              []string{"epub"},
		RemoveBlankPages:     true,
		PreserveDisplayPages: false,
		NonLatinAsImage:      false,
		CenterAlignAsImage:   false,
		DisplayPageFontRatio: 1.65,
		DisplayPageDPI:       180,
		FormatDialogue:       false,
		PreserveFontStyles:   true,
		TocFromMetadataOnly:  false,
		RemovePageNumbers:    false,
		SeparateFootnotes:    true,
		FootnoteFontRatio:    0.82,
		CoverFromFirstPage:   true,
		UseSourceFilename:    false,
		OCREnabled:           true,
		OCRLanguages:         "eng+ind",
		OCRDPI:               200,
		MinOCRConfidence:     40.0,
		MaskEmbeddedImages:   true,
		FilterDiagramNoise:   true,
		ExtractImages:        true,
		ImageQuality:         82,
		ContinuousFlow:       false,
		BatchMode:            "parallel",
	}
}

// Sanitize clamps numeric options into safe operating ranges.
func Sanitize(opts models.ConvertOptions) models.ConvertOptions {
	opts.Formats = []string{"epub"}
	if opts.FootnoteFontRatio < 0.65 || opts.FootnoteFontRatio > 0.95 {
		opts.FootnoteFontRatio = 0.82
	}
	if opts.ImageQuality < 30 {
		opts.ImageQuality = 30
	} else if opts.ImageQuality > 98 {
		opts.ImageQuality = 98
	}
	if opts.DisplayPageFontRatio < 1.2 || opts.DisplayPageFontRatio > 4.0 {
		opts.DisplayPageFontRatio = 1.65
	}
	if opts.DisplayPageDPI < 100 || opts.DisplayPageDPI > 300 {
		opts.DisplayPageDPI = 180
	}
	if opts.OCRDPI < 72 || opts.OCRDPI > 600 {
		opts.OCRDPI = 200
	}
	if opts.MinOCRConfidence < 0 {
		opts.MinOCRConfidence = 0
	} else if opts.MinOCRConfidence > 100 {
		opts.MinOCRConfidence = 100
	}
	if opts.OCRLanguages == "" {
		opts.OCRLanguages = "eng+ind"
	}
	if opts.BatchMode != "sequential" {
		opts.BatchMode = "parallel"
	}
	return opts
}
