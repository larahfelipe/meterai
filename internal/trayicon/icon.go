// Package trayicon renders the notification-area icon in memory, as an image or
// as the resource CreateIconFromResourceEx takes; it never touches the disk.
//
// The design constraint that drives every choice here is that Windows displays
// this at 16x16 device pixels at 100% DPI, and macOS at 16x16 points. Glyphs are
// unreadable at that size, so the meter is a solid bottom-up fill with a
// high-contrast border: the exact figures live in the tooltip. It is drawn at
// the size it is shown, since scaling 32 pixels to the 20 or 24 Windows asks
// for at 125% or 150% smears every edge across two pixels.
package trayicon

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/draw"
	"math"

	"github.com/larahfelipe/meterai/internal/quota"
)

const (
	// MinEdge is SM_CXSMICON at 100% scaling, the smallest size anything asks
	// for. MaxEdge is the largest an icon directory entry can describe.
	MinEdge = 16
	MaxEdge = 256
	// designEdge is the grid the proportions are drawn on: per designEdge
	// pixels, a margin of one keeps adjacent tray icons apart and a border of
	// one keeps the gauge legible on a light taskbar.
	designEdge = 16
)

// The colour follows the severity the caller passes in, which never ranks below
// the vendor's own, so the icon cannot contradict the vendor's warning state.
var (
	colorNormal      = color.NRGBA{R: 0x3F, G: 0xB9, B: 0x50, A: 0xFF}
	colorWarning     = color.NRGBA{R: 0xD2, G: 0x99, B: 0x22, A: 0xFF}
	colorCritical    = color.NRGBA{R: 0xF8, G: 0x51, B: 0x49, A: 0xFF}
	colorStale       = color.NRGBA{R: 0x8B, G: 0x94, B: 0x9E, A: 0xFF}
	colorTrack       = color.NRGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 0x40}
	colorBorder      = color.NRGBA{R: 0x00, G: 0x00, B: 0x00, A: 0x99}
	colorTransparent = color.NRGBA{}
)

// Render encodes an icon resource edge pixels square showing percent of an
// allowance consumed. level selects the fill colour; stale overrides it with a
// neutral grey to signal that the figure is no longer being confirmed. percent
// is clamped to [0,100] for display: a vendor reporting overage still renders as
// full. edge is clamped to [MinEdge, MaxEdge].
//
// The output is a pure function of its inputs, so identical state produces
// byte-identical icons and the tray is only updated when something changed.
func Render(edge int, percent float64, level quota.Severity, stale bool) []byte {
	return encodeIconResource(Image(edge, percent, level, stale))
}

// Image is the picture Render encodes, for a platform that takes another format.
func Image(edge int, percent float64, level quota.Severity, stale bool) *image.NRGBA {
	edge = min(max(edge, MinEdge), MaxEdge)
	img := image.NewNRGBA(image.Rect(0, 0, edge, edge))
	draw.Draw(img, img.Bounds(), &image.Uniform{colorTransparent}, image.Point{}, draw.Src)

	unit := strokeWidth(edge)
	gauge := image.Rect(unit, unit, edge-unit, edge-unit)
	draw.Draw(img, gauge, &image.Uniform{colorBorder}, image.Point{}, draw.Src)

	interior := gauge.Inset(unit)
	draw.Draw(img, interior, &image.Uniform{colorTrack}, image.Point{}, draw.Src)

	filled := fillHeight(percent, interior.Dy())
	if filled > 0 {
		// Fill upward from the bottom edge, the direction users read as
		// "how full is it".
		fill := image.Rect(interior.Min.X, interior.Max.Y-filled, interior.Max.X, interior.Max.Y)
		draw.Draw(img, fill, &image.Uniform{fillColor(level, stale)}, image.Point{}, draw.Src)
	}
	return img
}

// strokeWidth is the margin and the border at edge pixels, rounded to whole
// pixels so neither straddles two.
func strokeWidth(edge int) int {
	return max(1, int(math.Round(float64(edge)/designEdge)))
}

// fillHeight converts a percentage into pixel rows. Any non-zero usage claims
// at least one row, so "barely started" is visually distinct from "not started".
func fillHeight(percent float64, available int) int {
	if math.IsNaN(percent) || percent <= 0 {
		return 0
	}
	if percent >= 100 {
		return available
	}
	rows := int(math.Round(percent / 100 * float64(available)))
	if rows == 0 {
		return 1
	}
	return rows
}

func fillColor(level quota.Severity, stale bool) color.NRGBA {
	if stale {
		return colorStale
	}
	switch level {
	case quota.SeverityCritical:
		return colorCritical
	case quota.SeverityWarning:
		return colorWarning
	default:
		return colorNormal
	}
}

// An icon resource is one ICO image without the directory: a BITMAPINFOHEADER,
// a bottom-up 32-bit BGRA DIB, then the 1-bit AND mask.
const (
	bitmapInfoHeaderSize = 40
	bitsPerPixel         = 32
	bytesPerPixel        = bitsPerPixel / 8
)

// andMaskRowBytes is the 1-bit-per-pixel transparency mask row, padded to a
// 4-byte boundary as the format requires. The mask is written all-zero because
// the 32-bit DIB carries its own alpha channel, but Windows still expects it to
// be present and correctly sized.
func andMaskRowBytes(edge int) int { return (edge + 31) / 32 * 4 }

func encodeIconResource(img *image.NRGBA) []byte {
	edge := img.Bounds().Dx()
	xorSize := edge * edge * bytesPerPixel
	andSize := andMaskRowBytes(edge) * edge

	buf := bytes.NewBuffer(make([]byte, 0, bitmapInfoHeaderSize+xorSize+andSize))
	write := func(values ...any) {
		for _, v := range values {
			// Errors from a bytes.Buffer are impossible: it grows or panics on
			// allocation failure, which is an unrecoverable condition.
			_ = binary.Write(buf, binary.LittleEndian, v)
		}
	}

	// BITMAPINFOHEADER: biHeight is doubled to cover the XOR and AND masks.
	write(uint32(bitmapInfoHeaderSize), int32(edge), int32(edge*2),
		uint16(1), uint16(bitsPerPixel), uint32(0), uint32(xorSize),
		int32(0), int32(0), uint32(0), uint32(0))

	// XOR mask: bottom-up rows of BGRA, straight (not premultiplied) alpha, as
	// icons store it.
	for y := edge - 1; y >= 0; y-- {
		for x := range edge {
			c := img.NRGBAAt(x, y)
			buf.Write([]byte{c.B, c.G, c.R, c.A})
		}
	}
	buf.Write(make([]byte, andSize))
	return buf.Bytes()
}
