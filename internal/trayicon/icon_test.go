package trayicon

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"math"
	"testing"

	"github.com/larahfelipe/meterai/internal/quota"
)

// shipped are the sizes the icon is drawn at: SM_CXSMICON at 100%, 125%, 150%
// and 200% on Windows, and the menu bar's 16 points at 2x on macOS.
var shipped = []int{16, 20, 24, 32}

// decodeResource parses back the icon resource this package writes, so the tests
// assert on pixels rather than on the encoder's own arithmetic.
func decodeResource(t *testing.T, edge int, raw []byte) *image.NRGBA {
	t.Helper()
	xorSize := edge * edge * bytesPerPixel
	if want := bitmapInfoHeaderSize + xorSize + andMaskRowBytes(edge)*edge; len(raw) != want {
		t.Fatalf("icon resource is %d bytes, want %d", len(raw), want)
	}
	r := bytes.NewReader(raw)
	var headerSize, compression, imageSize uint32
	var bmWidth, bmHeight int32
	var planes, bits uint16
	mustRead(t, r, &headerSize, &bmWidth, &bmHeight, &planes, &bits, &compression, &imageSize)
	if headerSize != bitmapInfoHeaderSize {
		t.Fatalf("BITMAPINFOHEADER size = %d", headerSize)
	}
	if bmWidth != int32(edge) {
		t.Fatalf("biWidth = %d, want %d", bmWidth, edge)
	}
	// The DIB height covers the XOR mask stacked on the AND mask.
	if bmHeight != int32(edge*2) {
		t.Fatalf("biHeight = %d, want %d", bmHeight, edge*2)
	}
	if planes != 1 || bits != bitsPerPixel || compression != 0 || imageSize != uint32(xorSize) {
		t.Fatalf("planes, bits, compression, size = %d, %d, %d, %d", planes, bits, compression, imageSize)
	}

	pixels := raw[bitmapInfoHeaderSize:]
	img := image.NewNRGBA(image.Rect(0, 0, edge, edge))
	i := 0
	for y := edge - 1; y >= 0; y-- {
		for x := range edge {
			img.SetNRGBA(x, y, color.NRGBA{B: pixels[i], G: pixels[i+1], R: pixels[i+2], A: pixels[i+3]})
			i += 4
		}
	}
	// The AND mask is all-zero: the alpha channel above is the transparency.
	if mask := raw[bitmapInfoHeaderSize+xorSize:]; bytes.Count(mask, []byte{0}) != len(mask) {
		t.Errorf("AND mask carries set bits")
	}
	return img
}

func mustRead(t *testing.T, r *bytes.Reader, values ...any) {
	t.Helper()
	for _, v := range values {
		if err := binary.Read(r, binary.LittleEndian, v); err != nil {
			t.Fatalf("truncated icon resource: %v", err)
		}
	}
}

// interiorOf is the gauge's track at edge pixels, as the picture shows it.
func interiorOf(edge int) image.Rectangle {
	inset := 2 * strokeWidth(edge)
	return image.Rect(inset, inset, edge-inset, edge-inset)
}

// fillRows counts the rows in the gauge interior painted with the fill colour.
func fillRows(img *image.NRGBA) int {
	interior := interiorOf(img.Bounds().Dx())
	centreX := img.Bounds().Dx() / 2
	rows := 0
	for y := interior.Min.Y; y < interior.Max.Y; y++ {
		c := img.NRGBAAt(centreX, y)
		if c != colorTrack && c.A == 0xFF {
			rows++
		}
	}
	return rows
}

func TestRenderProducesAWellFormedIcon(t *testing.T) {
	for _, edge := range shipped {
		img := decodeResource(t, edge, Render(edge, 50, quota.SeverityNormal, false))
		unit := strokeWidth(edge)

		// Corners stay transparent so the icon does not read as a filled square.
		if got := img.NRGBAAt(0, 0); got.A != 0 {
			t.Errorf("%dpx: corner pixel = %+v, want transparent", edge, got)
		}
		// The border must be opaque on all four sides.
		for _, p := range []image.Point{
			{X: edge / 2, Y: unit},
			{X: edge / 2, Y: edge - unit - 1},
			{X: unit, Y: edge / 2},
			{X: edge - unit - 1, Y: edge / 2},
		} {
			if got := img.NRGBAAt(p.X, p.Y); got != colorBorder {
				t.Errorf("%dpx: border at %v = %+v, want %+v", edge, p, got, colorBorder)
			}
		}
	}
}

// Every edge falls on a whole pixel, which is the point of drawing at the size
// shown: no pixel of the picture is a blend of two of its colours.
func TestRenderDrawsOnlyWholePixels(t *testing.T) {
	palette := map[color.NRGBA]bool{colorTransparent: true, colorBorder: true, colorTrack: true, colorNormal: true}
	for _, edge := range shipped {
		img := Image(edge, 50, quota.SeverityNormal, false)
		for y := range edge {
			for x := range edge {
				if c := img.NRGBAAt(x, y); !palette[c] {
					t.Fatalf("%dpx: pixel (%d,%d) = %+v, a colour the design does not use", edge, x, y, c)
				}
			}
		}
	}
}

func TestStrokeWidthKeepsTheProportionsAtEverySize(t *testing.T) {
	cases := map[int]int{16: 1, 20: 1, 24: 2, 32: 2, 40: 3, 48: 3}
	for edge, want := range cases {
		if got := strokeWidth(edge); got != want {
			t.Errorf("strokeWidth(%d) = %d, want %d", edge, got, want)
		}
	}
}

func TestRenderClampsTheSize(t *testing.T) {
	for edge, want := range map[int]int{0: MinEdge, -5: MinEdge, 1 << 20: MaxEdge} {
		if got := Image(edge, 50, quota.SeverityNormal, false).Bounds().Dx(); got != want {
			t.Errorf("Image(%d) is %d pixels, want %d", edge, got, want)
		}
	}
	decodeResource(t, MaxEdge, Render(MaxEdge, 50, quota.SeverityNormal, false))
}

func TestRenderFillsFromTheBottom(t *testing.T) {
	for _, edge := range shipped {
		img := decodeResource(t, edge, Render(edge, 50, quota.SeverityNormal, false))
		interior := interiorOf(edge)

		if got := img.NRGBAAt(edge/2, interior.Max.Y-1); got != colorNormal {
			t.Errorf("%dpx: bottom of the gauge = %+v, want the fill colour", edge, got)
		}
		if got := img.NRGBAAt(edge/2, interior.Min.Y); got != colorTrack {
			t.Errorf("%dpx: top of a half-full gauge = %+v, want the empty track", edge, got)
		}
	}
}

func TestRenderFillHeightTracksPercent(t *testing.T) {
	const edge = 32
	interiorHeight := interiorOf(edge).Dy()
	cases := []struct {
		percent float64
		want    int
	}{
		{0, 0},
		{0.4, 1}, // any usage at all must be visible
		{25, 6},  // round(0.25*24)
		{50, 12},
		{100, interiorHeight},
		{140, interiorHeight}, // overage clamps rather than overflowing
	}
	for _, tc := range cases {
		img := decodeResource(t, edge, Render(edge, tc.percent, quota.SeverityNormal, false))
		if got := fillRows(img); got != tc.want {
			t.Errorf("Render(%v%%) filled %d rows, want %d", tc.percent, got, tc.want)
		}
	}
	// At 100% scaling the track is 12 rows, so the same reading fills half as many.
	if got := fillRows(Image(MinEdge, 25, quota.SeverityNormal, false)); got != 3 {
		t.Errorf("16px Render(25%%) filled %d rows, want 3", got)
	}
}

func TestRenderColoursBySeverity(t *testing.T) {
	const edge = 32
	cases := map[string]struct {
		level quota.Severity
		stale bool
		want  color.NRGBA
	}{
		"normal":            {quota.SeverityNormal, false, colorNormal},
		"warning":           {quota.SeverityWarning, false, colorWarning},
		"critical":          {quota.SeverityCritical, false, colorCritical},
		"stale overrides":   {quota.SeverityCritical, true, colorStale},
		"unknown is normal": {quota.Severity(0), false, colorNormal},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			img := decodeResource(t, edge, Render(edge, 80, tc.level, tc.stale))
			got := img.NRGBAAt(edge/2, interiorOf(edge).Max.Y-1)
			if got != tc.want {
				t.Errorf("fill = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestRenderIsDeterministic(t *testing.T) {
	first := Render(24, 73, quota.SeverityWarning, false)
	second := Render(24, 73, quota.SeverityWarning, false)
	if !bytes.Equal(first, second) {
		t.Fatal("identical state produced different bytes; the tray would redraw on every poll")
	}
	if bytes.Equal(first, Render(24, 80, quota.SeverityWarning, false)) {
		t.Error("a percentage change large enough to move a row must change the icon")
	}
}

// TestRenderQuantizesToRows pins the gauge's resolution. At 32 pixels the
// interior is 24 rows tall, so it cannot resolve better than ~4.2 percentage
// points, and 73% and 74% are deliberately the same picture. This is why the
// exact figures belong in the tooltip, and it is also what makes the "only
// redraw when the icon actually changed" optimization worthwhile.
func TestRenderQuantizesToRows(t *testing.T) {
	if !bytes.Equal(
		Render(32, 73, quota.SeverityWarning, false),
		Render(32, 74, quota.SeverityWarning, false),
	) {
		t.Error("expected 73% and 74% to render identically at 24 rows of resolution")
	}
}

func TestRenderHandlesDegenerateInput(t *testing.T) {
	for _, percent := range []float64{-10, 0, 1e9} {
		if len(Render(MinEdge, percent, quota.SeverityNormal, false)) == 0 {
			t.Errorf("Render(%v) produced no icon", percent)
		}
	}
	// NaN must not panic or produce a partial fill.
	nan := Render(MinEdge, math.NaN(), quota.SeverityNormal, false)
	if got := fillRows(decodeResource(t, MinEdge, nan)); got != 0 {
		t.Errorf("NaN filled %d rows, want 0", got)
	}
}

// Both platforms must show the same picture, or they would disagree about one
// reading.
func TestImageIsWhatRenderEncodes(t *testing.T) {
	for _, edge := range shipped {
		for _, tc := range []struct {
			percent float64
			level   quota.Severity
			stale   bool
		}{
			{0, quota.SeverityNormal, false},
			{50, quota.SeverityWarning, false},
			{100, quota.SeverityCritical, false},
			{80, quota.SeverityCritical, true},
			{math.NaN(), quota.SeverityNormal, false},
		} {
			got := Image(edge, tc.percent, tc.level, tc.stale)
			want := decodeResource(t, edge, Render(edge, tc.percent, tc.level, tc.stale))
			if got.Bounds() != want.Bounds() {
				t.Fatalf("Image(%d, %v) is %v, want %v", edge, tc.percent, got.Bounds(), want.Bounds())
			}
			for y := range edge {
				for x := range edge {
					if got.NRGBAAt(x, y) != want.NRGBAAt(x, y) {
						t.Fatalf("Image(%d, %v) pixel (%d,%d) = %+v, want %+v", edge, tc.percent, x, y, got.NRGBAAt(x, y), want.NRGBAAt(x, y))
					}
				}
			}
		}
	}
}
