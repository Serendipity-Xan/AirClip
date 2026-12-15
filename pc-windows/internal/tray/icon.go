package tray

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"math"

	"airclip/pc-windows/assets"
)

// BuildAppIconDIBResource returns the clean 32x32 32-bit BGRA AirClip app icon
// decoded directly from the embedded multi-size airclip.ico asset (matching the
// executable resource icon 100%).
func BuildAppIconDIBResource() []byte {
	img := loadBaseTrayIcon(32)
	return encodeIconDIB(img)
}

// BuildIconDIBResource generates a crisp 32x32 32-bit BGRA icon image resource
// (BITMAPINFOHEADER with double height + XOR pixels + 1-bit AND mask) suitable for
// Win32 CreateIconFromResourceEx. It reuses the embedded custom AirClip icon so
// the executable icon, taskbar/window icon, and system tray icon stay visually unified.
func BuildIconDIBResource(connected bool) []byte {
	const size = 32
	img := renderTrayIconRGBA(size, connected)
	return encodeIconDIB(img)
}

func loadBaseTrayIcon(size int) *image.NRGBA {
	if img, err := assets.DecodeICOFrame(size); err == nil && img.Bounds().Dx() == size && img.Bounds().Dy() == size {
		return img
	}
	return fallbackTrayIcon(size)
}

func renderTrayIconRGBA(size int, connected bool) *image.NRGBA {
	img := loadBaseTrayIcon(size)
	if !connected {
		applyOfflineTint(img)
	}

	// Small status badge dot in bottom-right corner (emerald green when connected, amber when offline).
	dotX, dotY, dotR := float64(size)-5.5, float64(size)-5.5, 4.0
	dotColor := color.NRGBA{R: 16, G: 185, B: 129, A: 255} // #10B981
	if !connected {
		dotColor = color.NRGBA{R: 245, G: 158, B: 11, A: 255} // #F59E0B
	}
	ringColor := color.NRGBA{R: 15, G: 23, B: 42, A: 255} // #0F172A

	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			dx := (float64(x) + 0.5) - dotX
			dy := (float64(y) + 0.5) - dotY
			dist := math.Hypot(dx, dy)
			if dist <= dotR+1.4 {
				if dist <= dotR-0.4 {
					img.SetNRGBA(x, y, dotColor)
				} else if dist <= dotR+0.9 {
					img.SetNRGBA(x, y, ringColor)
				} else {
					// Smooth outer edge AA for the ring
					cov := clamp01((dotR + 1.4 - dist) / 0.5)
					dst := img.NRGBAAt(x, y)
					img.SetNRGBA(x, y, blendOverNRGBA(dst, color.NRGBA{
						R: ringColor.R, G: ringColor.G, B: ringColor.B, A: uint8(math.Round(cov * 255)),
					}))
				}
			}
		}
	}

	return img
}

// applyOfflineTint converts the vibrant indigo plate into a cool slate-gray tone
// while preserving the bright white AirClip lightning bolt silhouette for instant readability.
func applyOfflineTint(img *image.NRGBA) {
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			c := img.NRGBAAt(x, y)
			if c.A == 0 {
				continue
			}
			rf, gf, bf := float64(c.R), float64(c.G), float64(c.B)
			lum := 0.299*rf + 0.587*gf + 0.114*bf
			// Keep bright white foreground crisp while shifting colored plate pixels to cool slate.
			nr := lum*0.92 + 8.0
			ng := lum*0.96 + 10.0
			nb := lum*1.03 + 14.0
			if lum > 210 {
				// Preserve bright white highlights on clipboard/arrow.
				t := (lum - 210.0) / 45.0
				nr = nr*(1-t) + rf*t
				ng = ng*(1-t) + gf*t
				nb = nb*(1-t) + bf*t
			}
			img.SetNRGBA(x, y, color.NRGBA{
				R: clampByte(nr),
				G: clampByte(ng),
				B: clampByte(nb),
				A: c.A,
			})
		}
	}
}

func blendOverNRGBA(dst, src color.NRGBA) color.NRGBA {
	sa := float64(src.A) / 255.0
	da := float64(dst.A) / 255.0
	outA := sa + da*(1-sa)
	if outA <= 1e-6 {
		return color.NRGBA{}
	}
	r := (float64(src.R)*sa + float64(dst.R)*da*(1-sa)) / outA
	g := (float64(src.G)*sa + float64(dst.G)*da*(1-sa)) / outA
	b := (float64(src.B)*sa + float64(dst.B)*da*(1-sa)) / outA
	return color.NRGBA{R: clampByte(r), G: clampByte(g), B: clampByte(b), A: clampByte(outA * 255)}
}

func clampByte(v float64) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(math.Round(v))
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

func fallbackTrayIcon(size int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			img.SetNRGBA(x, y, color.NRGBA{R: 79, G: 107, B: 237, A: 255})
		}
	}
	return img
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
