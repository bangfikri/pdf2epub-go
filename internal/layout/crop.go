package layout

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
)

// ExpandCropBoxToInk expands a crop rectangle outward in all four directions
// until hitting a clean whitespace gap, clamped against minYLimit/maxYLimit
// (from neighboring kept Latin lines) so ascenders, descenders, harakat, and
// edge letters are never clipped.
func ExpandCropBoxToInk(
	gray *image.Gray,
	box image.Rectangle,
	inkThreshold uint8,
	gapX, gapY, marginPx int,
	minYLimit, maxYLimit int,
) image.Rectangle {
	if gray == nil {
		return box
	}
	b := gray.Bounds()
	x0 := clampInt(box.Min.X, b.Min.X, b.Max.X)
	y0 := clampInt(box.Min.Y, b.Min.Y, b.Max.Y)
	x1 := clampInt(box.Max.X, x0, b.Max.X)
	y1 := clampInt(box.Max.Y, y0, b.Max.Y)

	if minYLimit < b.Min.Y {
		minYLimit = b.Min.Y
	}
	if maxYLimit <= 0 || maxYLimit > b.Max.Y {
		maxYLimit = b.Max.Y
	}

	rowHasInk := func(y, lx, rx int) bool {
		if y < b.Min.Y || y >= b.Max.Y {
			return false
		}
		for x := lx; x < rx; x++ {
			if gray.GrayAt(x, y).Y < inkThreshold {
				return true
			}
		}
		return false
	}
	colHasInk := func(x, ty, by int) bool {
		if x < b.Min.X || x >= b.Max.X {
			return false
		}
		for y := ty; y < by; y++ {
			if gray.GrayAt(x, y).Y < inkThreshold {
				return true
			}
		}
		return false
	}

	// Pass 1: expand left/right then up/down; Pass 2 catches newly exposed harakat/edges.
	for pass := 0; pass < 2; pass++ {
		// Expand left
		empty := 0
		for x := x0 - 1; x >= b.Min.X; x-- {
			if colHasInk(x, y0, y1) {
				x0 = x
				empty = 0
			} else {
				empty++
				if empty >= gapX {
					break
				}
			}
		}
		// Expand right
		empty = 0
		for x := x1; x < b.Max.X; x++ {
			if colHasInk(x, y0, y1) {
				x1 = x + 1
				empty = 0
			} else {
				empty++
				if empty >= gapX {
					break
				}
			}
		}
		// Expand up
		empty = 0
		for y := y0 - 1; y >= minYLimit; y-- {
			if rowHasInk(y, x0, x1) {
				y0 = y
				empty = 0
			} else {
				empty++
				if empty >= gapY {
					break
				}
			}
		}
		// Expand down
		empty = 0
		for y := y1; y < maxYLimit; y++ {
			if rowHasInk(y, x0, x1) {
				y1 = y + 1
				empty = 0
			} else {
				empty++
				if empty >= gapY {
					break
				}
			}
		}
	}

	// Add safe margin clamped to bounds and neighbor limits
	x0 = clampInt(x0-marginPx, b.Min.X, b.Max.X)
	x1 = clampInt(x1+marginPx, x0, b.Max.X)
	y0 = clampInt(y0-marginPx, minYLimit, maxYLimit)
	y1 = clampInt(y1+marginPx, y0, maxYLimit)

	return image.Rect(x0, y0, x1, y1)
}

// ToGray converts any image.Image into *image.Gray.
func ToGray(src image.Image) *image.Gray {
	if g, ok := src.(*image.Gray); ok {
		return g
	}
	b := src.Bounds()
	g := image.NewGray(b)
	draw.Draw(g, b, src, b.Min, draw.Src)
	return g
}

// CropAndEncodeJPEG crops img to rect and encodes it as JPEG with SHA-256 hash.
func CropAndEncodeJPEG(img image.Image, rect image.Rectangle, quality int) ([]byte, string, int, int, error) {
	b := img.Bounds()
	clamped := rect.Intersect(b)
	if clamped.Empty() {
		return nil, "", 0, 0, fmt.Errorf("crop rectangle empty")
	}
	dst := image.NewRGBA(image.Rect(0, 0, clamped.Dx(), clamped.Dy()))
	draw.Draw(dst, dst.Bounds(), img, clamped.Min, draw.Src)

	if quality < 30 {
		quality = 30
	} else if quality > 98 {
		quality = 98
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: quality}); err != nil {
		return nil, "", 0, 0, err
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:]), dst.Bounds().Dx(), dst.Bounds().Dy(), nil
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
