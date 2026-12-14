package tray

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"math"
)

// BuildIconDIBResource generates a crisp 32x32 32-bit BGRA icon image resource
// (BITMAPINFOHEADER with double height + XOR pixels + 1-bit AND mask) suitable for
// Win32 CreateIconFromResourceEx without needing external .ico files on disk.
func BuildIconDIBResource(connected bool) []byte {
	const size = 32
	img := renderTrayIconRGBA(size, connected)
	return encodeIconDIB(img)
}

func renderTrayIconRGBA(size int, connected bool) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))

	// Rounded square background (indigo-blue when connected, slate when offline).
	topR, topG, topB := 99.0, 102.0, 241.0   // #6366F1
	botR, botG, botB := 37.0, 99.0, 235.0    // #2563EB
	if !connected {
		topR, topG, topB = 100.0, 116.0, 139.0 // #64748B
		botR, botG, botB = 71.0, 85.0, 105.0   // #475569
	}

	cx, cy := float64(size)/2.0, float64(size)/2.0
	half := float64(size)/2.0 - 1.5
	radius := 7.0

	for y := 0; y < size; y++ {
		t := float64(y) / float64(size-1)
		bgR := topR + (botR-topR)*t
		bgG := topG + (botG-topG)*t
		bgB := topB + (botB-topB)*t

		for x := 0; x < size; x++ {
			px := float64(x) + 0.5
			py := float64(y) + 0.5
			d := sdRoundedBox(px-cx, py-cy, half-radius, half-radius, radius)
			alpha := clamp01(0.5 - d)
			if alpha <= 0 {
				continue
			}

			c := color.NRGBA{
				R: uint8(bgR),
				G: uint8(bgG),
				B: uint8(bgB),
				A: uint8(alpha * 255),
			}

			// Draw crisp white paper-plane / AirClip glyph inside.
			if isPaperPlanePixel(px/float64(size), py/float64(size)) {
				c = color.NRGBA{R: 255, G: 255, B: 255, A: uint8(alpha * 255)}
			}
			img.SetNRGBA(x, y, c)
		}
	}

	// Small status badge dot in bottom-right corner (emerald green when connected, amber when offline).
	dotX, dotY, dotR := float64(size)-6.0, float64(size)-6.0, 4.0
	dotColor := color.NRGBA{R: 16, G: 185, B: 129, A: 255} // #10B981
	if !connected {
		dotColor = color.NRGBA{R: 245, G: 158, B: 11, A: 255} // #F59E0B
	}
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			dx := (float64(x) + 0.5) - dotX
			dy := (float64(y) + 0.5) - dotY
			dist := math.Hypot(dx, dy)
			if dist <= dotR+1.2 {
				if dist <= dotR-0.4 {
					img.SetNRGBA(x, y, dotColor)
				} else if dist <= dotR+0.8 {
					img.SetNRGBA(x, y, color.NRGBA{R: 15, G: 23, B: 42, A: 255})
				}
			}
		}
	}

	return img
}

func sdRoundedBox(px, py, bx, by, r float64) float64 {
	qx := math.Abs(px) - bx
	qy := math.Abs(py) - by
	outside := math.Hypot(math.Max(qx, 0), math.Max(qy, 0))
	inside := math.Min(math.Max(qx, qy), 0)
	return outside + inside - r
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// isPaperPlanePixel tests whether normalized (u, v) in [0,1]^2 lies inside a sleek paper-plane glyph.
func isPaperPlanePixel(u, v float64) bool {
	// Outer paper plane triangle: tip (0.80, 0.22), top-left wing (0.18, 0.48), bottom-right wing (0.56, 0.80)
	inOuter := pointInTriangle(u, v, 0.80, 0.22, 0.18, 0.48, 0.56, 0.80)
	if !inOuter {
		return false
	}
	// Cut out the inner fold notch from (0.18, 0.48) -> (0.44, 0.56) -> (0.56, 0.80) -> (0.37, 0.65)
	// A clean diagonal slit gives the unmistakable paper-plane silhouette.
	inFoldCut := pointInTriangle(u, v, 0.72, 0.28, 0.41, 0.54, 0.47, 0.60)
	return !inFoldCut
}

func pointInTriangle(px, py, ax, ay, bx, by, cx, cy float64) bool {
	d1 := (px-bx)*(ay-by) - (ax-bx)*(py-by)
	d2 := (px-cx)*(by-cy) - (bx-cx)*(py-cy)
	d3 := (px-ax)*(cy-ay) - (cx-ax)*(py-ay)
	hasNeg := (d1 < 0) || (d2 < 0) || (d3 < 0)
	hasPos := (d1 > 0) || (d2 > 0) || (d3 > 0)
	return !(hasNeg && hasPos)
}

func encodeIconDIB(img *image.NRGBA) []byte {
	w := img.Bounds().Dx()
	h := img.Bounds().Dy()

	// 1-bit AND mask rows must be padded to 4-byte boundary.
	andRowBytes := ((w + 31) / 32) * 4
	xorSize := w * h * 4
	andSize := andRowBytes * h

	var buf bytes.Buffer
	buf.Grow(40 + xorSize + andSize)

	// BITMAPINFOHEADER (height = h * 2 for XOR + AND mask per ICO spec).
	var hdr [40]byte
	binary.LittleEndian.PutUint32(hdr[0:4], 40)
	binary.LittleEndian.PutUint32(hdr[4:8], uint32(w))
	binary.LittleEndian.PutUint32(hdr[8:12], uint32(h*2))
	binary.LittleEndian.PutUint16(hdr[12:14], 1)
	binary.LittleEndian.PutUint16(hdr[14:16], 32)
	binary.LittleEndian.PutUint32(hdr[16:20], 0)
	binary.LittleEndian.PutUint32(hdr[20:24], uint32(xorSize+andSize))
	buf.Write(hdr[:])

	// XOR bitmap: bottom-up BGRA.
	for y := h - 1; y >= 0; y-- {
		for x := 0; x < w; x++ {
			c := img.NRGBAAt(x, y)
			buf.WriteByte(c.B)
			buf.WriteByte(c.G)
			buf.WriteByte(c.R)
			buf.WriteByte(c.A)
		}
	}

	// AND mask: bottom-up 1-bit mask (1 = transparent when alpha == 0).
	andRow := make([]byte, andRowBytes)
	for y := h - 1; y >= 0; y-- {
		clear(andRow)
		for x := 0; x < w; x++ {
			if img.NRGBAAt(x, y).A == 0 {
				andRow[x/8] |= 1 << uint(7-(x%8))
			}
		}
		buf.Write(andRow)
	}

	return buf.Bytes()
}
