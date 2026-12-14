package clipboard

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/jpeg"
	"image/png"
	"math/bits"
	"path/filepath"
	"strings"
	"unicode/utf16"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/webp"
)

const (
	bitmapInfoHeaderSize = 40
	dropFilesHeaderSize  = 20
	maxDIBPixels         = 100_000_000 // ~400 MiB safety guard against decompression bombs
)

// EncodeUTF16LE encodes a Go UTF-8 string into null-terminated UTF-16LE bytes for CF_UNICODETEXT.
func EncodeUTF16LE(s string) []byte {
	u16 := utf16.Encode([]rune(s))
	buf := make([]byte, (len(u16)+1)*2)
	for i, v := range u16 {
		binary.LittleEndian.PutUint16(buf[i*2:], v)
	}
	// Last 2 bytes are already 0x00, 0x00 (NUL terminator).
	return buf
}

// DecodeUTF16LE decodes null-terminated UTF-16LE bytes from CF_UNICODETEXT into a Go UTF-8 string.
func DecodeUTF16LE(raw []byte) string {
	n := len(raw) / 2
	if n == 0 {
		return ""
	}
	u16 := make([]uint16, 0, n)
	for i := 0; i < n; i++ {
		v := binary.LittleEndian.Uint16(raw[i*2:])
		if v == 0 {
			break
		}
		u16 = append(u16, v)
	}
	return string(utf16.Decode(u16))
}

// EncodeDIB decodes PNG/JPEG/BMP/WebP image bytes into a Windows CF_DIB payload
// (40-byte BITMAPINFOHEADER, 32-bit BI_RGB, positive height bottom-up BGRA pixels).
func EncodeDIB(imgBytes []byte) ([]byte, error) {
	if len(imgBytes) == 0 {
		return nil, errors.New("empty image data")
	}
	img, _, err := image.Decode(bytes.NewReader(imgBytes))
	if err != nil {
		return nil, fmt.Errorf("decode image: %w", err)
	}

	bounds := img.Bounds()
	w := bounds.Dx()
	h := bounds.Dy()
	if w <= 0 || h <= 0 {
		return nil, fmt.Errorf("invalid image dimensions %dx%d", w, h)
	}
	if int64(w)*int64(h) > maxDIBPixels {
		return nil, fmt.Errorf("image dimensions %dx%d exceed DIB limit", w, h)
	}

	imageSize := w * h * 4
	out := make([]byte, bitmapInfoHeaderSize+imageSize)

	// BITMAPINFOHEADER (40 bytes)
	binary.LittleEndian.PutUint32(out[0:4], bitmapInfoHeaderSize) // biSize
	binary.LittleEndian.PutUint32(out[4:8], uint32(int32(w)))     // biWidth
	binary.LittleEndian.PutUint32(out[8:12], uint32(int32(h)))    // biHeight (positive = bottom-up)
	binary.LittleEndian.PutUint16(out[12:14], 1)                  // biPlanes
	binary.LittleEndian.PutUint16(out[14:16], 32)                 // biBitCount
	binary.LittleEndian.PutUint32(out[16:20], 0)                  // biCompression = BI_RGB
	binary.LittleEndian.PutUint32(out[20:24], uint32(imageSize))  // biSizeImage
	// biXPelsPerMeter, biYPelsPerMeter, biClrUsed, biClrImportant remain 0.

	// Write bottom-up rows in BGRA order.
	dst := bitmapInfoHeaderSize
	for y := bounds.Max.Y - 1; y >= bounds.Min.Y; y-- {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			c := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
			if c.A == 0 {
				// Avoid black silhouettes in legacy Windows apps that ignore alpha in CF_DIB.
				out[dst] = 0xFF   // B
				out[dst+1] = 0xFF // G
				out[dst+2] = 0xFF // R
				out[dst+3] = 0x00 // A
			} else {
				out[dst] = c.B
				out[dst+1] = c.G
				out[dst+2] = c.R
				out[dst+3] = c.A
			}
			dst += 4
		}
	}

	return out, nil
}

// EncodeDropFiles builds a Windows CF_HDROP payload:
// 20-byte DROPFILES header (pFiles=20, fWide=1) + double-null-terminated UTF-16LE absolute paths.
func EncodeDropFiles(paths []string) ([]byte, error) {
	if len(paths) == 0 {
		return nil, errors.New("no file paths provided")
	}

	var buf bytes.Buffer
	var header [dropFilesHeaderSize]byte
	binary.LittleEndian.PutUint32(header[0:4], dropFilesHeaderSize) // pFiles = 20
	// pt.x (4..8), pt.y (8..12), fNC (12..16) = 0
	binary.LittleEndian.PutUint32(header[16:20], 1) // fWide = 1 (UTF-16LE)
	buf.Write(header[:])

	validCount := 0
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			abs = filepath.Clean(p)
		}
		buf.Write(EncodeUTF16LE(abs))
		validCount++
	}
	if validCount == 0 {
		return nil, errors.New("no valid file paths provided")
	}
	// Trailing extra UTF-16 NUL terminator (double-null-terminated list).
	buf.Write([]byte{0x00, 0x00})
	return buf.Bytes(), nil
}

// DecodeDropFiles parses a Windows CF_HDROP payload (20-byte DROPFILES header +
// double-null-terminated UTF-16LE or ANSI path list) with zero external DLLs.
func DecodeDropFiles(raw []byte) ([]string, error) {
	if len(raw) < dropFilesHeaderSize {
		return nil, fmt.Errorf("DROPFILES payload too short: %d bytes", len(raw))
	}
	pFiles := binary.LittleEndian.Uint32(raw[0:4])
	fWide := binary.LittleEndian.Uint32(raw[16:20])
	if pFiles < dropFilesHeaderSize || int(pFiles) > len(raw) {
		return nil, fmt.Errorf("invalid DROPFILES pFiles offset: %d (len=%d)", pFiles, len(raw))
	}

	body := raw[pFiles:]
	var paths []string
	if fWide != 0 {
		n := len(body) / 2
		u16 := make([]uint16, n)
		for i := 0; i < n; i++ {
			u16[i] = binary.LittleEndian.Uint16(body[i*2:])
		}
		start := 0
		for i, ch := range u16 {
			if ch == 0 {
				if i == start {
					break
				}
				p := strings.TrimSpace(string(utf16.Decode(u16[start:i])))
				if p != "" {
					paths = append(paths, p)
				}
				start = i + 1
			}
		}
	} else {
		start := 0
		for i, b := range body {
			if b == 0 {
				if i == start {
					break
				}
				p := strings.TrimSpace(string(body[start:i]))
				if p != "" {
					paths = append(paths, p)
				}
				start = i + 1
			}
		}
	}
	return paths, nil
}

// DecodeDIB decodes a Windows CF_DIB payload (24-bit or 32-bit BI_RGB / BI_BITFIELDS,
// bottom-up or top-down) into an *image.NRGBA.
func DecodeDIB(dib []byte) (image.Image, error) {
	if len(dib) < bitmapInfoHeaderSize {
		return nil, fmt.Errorf("DIB payload too short: %d bytes", len(dib))
	}
	biSize := binary.LittleEndian.Uint32(dib[0:4])
	if biSize < bitmapInfoHeaderSize || int(biSize) > len(dib) {
		return nil, fmt.Errorf("unsupported DIB header size: %d", biSize)
	}

	w := int(int32(binary.LittleEndian.Uint32(dib[4:8])))
	rawH := int(int32(binary.LittleEndian.Uint32(dib[8:12])))
	bitCount := binary.LittleEndian.Uint16(dib[14:16])
	compression := binary.LittleEndian.Uint32(dib[16:20])
	clrUsed := binary.LittleEndian.Uint32(dib[32:36])

	topDown := false
	h := rawH
	if h < 0 {
		topDown = true
		h = -h
	}
	if w <= 0 || h <= 0 {
		return nil, fmt.Errorf("invalid DIB dimensions %dx%d", w, rawH)
	}
	if int64(w)*int64(h) > maxDIBPixels {
		return nil, fmt.Errorf("DIB dimensions %dx%d exceed limit", w, h)
	}
	if bitCount != 24 && bitCount != 32 {
		return nil, fmt.Errorf("unsupported DIB bit depth: %d", bitCount)
	}

	const (
		biRGB       = 0
		biBitfields = 3
	)
	if compression != biRGB && compression != biBitfields {
		return nil, fmt.Errorf("unsupported DIB compression: %d", compression)
	}

	pixelOffset := int(biSize)
	var rMask, gMask, bMask, aMask uint32
	if compression == biBitfields {
		if bitCount != 32 {
			return nil, fmt.Errorf("BI_BITFIELDS only supported for 32-bit DIB, got %d-bit", bitCount)
		}
		if biSize == bitmapInfoHeaderSize {
			if len(dib) < pixelOffset+12 {
				return nil, errors.New("truncated BI_BITFIELDS masks")
			}
			rMask = binary.LittleEndian.Uint32(dib[pixelOffset : pixelOffset+4])
			gMask = binary.LittleEndian.Uint32(dib[pixelOffset+4 : pixelOffset+8])
			bMask = binary.LittleEndian.Uint32(dib[pixelOffset+8 : pixelOffset+12])
			pixelOffset += 12
		} else if biSize >= 52 {
			rMask = binary.LittleEndian.Uint32(dib[40:44])
			gMask = binary.LittleEndian.Uint32(dib[44:48])
			bMask = binary.LittleEndian.Uint32(dib[48:52])
			if biSize >= 56 {
				aMask = binary.LittleEndian.Uint32(dib[52:56])
			}
		} else {
			return nil, fmt.Errorf("unexpected BI_BITFIELDS header size: %d", biSize)
		}
	}
	if clrUsed > 0 {
		pixelOffset += int(clrUsed) * 4
	}

	var rowStride int
	if bitCount == 24 {
		rowStride = ((w * 3) + 3) &^ 3
	} else {
		rowStride = w * 4
	}
	needed := pixelOffset + rowStride*h
	if needed < pixelOffset || needed > len(dib) {
		return nil, fmt.Errorf("DIB pixel data truncated: have %d bytes, need %d", len(dib), needed)
	}

	img := image.NewNRGBA(image.Rect(0, 0, w, h))

	if bitCount == 24 {
		for row := 0; row < h; row++ {
			srcY := row
			dstY := h - 1 - row
			if topDown {
				dstY = row
			}
			srcRow := dib[pixelOffset+srcY*rowStride:]
			dstRow := img.Pix[dstY*img.Stride:]
			for x := 0; x < w; x++ {
				si := x * 3
				di := x * 4
				dstRow[di] = srcRow[si+2]   // R
				dstRow[di+1] = srcRow[si+1] // G
				dstRow[di+2] = srcRow[si]   // B
				dstRow[di+3] = 0xFF         // A
			}
		}
		return img, nil
	}

	// 32-bit DIB: detect whether any pixel carries non-zero alpha.
	// Windows GDI screenshots (Win+Shift+S / PrtScn) commonly emit 32-bit BGRX with A=0 everywhere.
	hasNonZeroAlpha := false
	if compression == biRGB {
		for row := 0; row < h; row++ {
			dstY := h - 1 - row
			if topDown {
				dstY = row
			}
			srcRow := dib[pixelOffset+row*rowStride:]
			dstRow := img.Pix[dstY*img.Stride:]
			for x := 0; x < w; x++ {
				si := x * 4
				a := srcRow[si+3]
				if a != 0 {
					hasNonZeroAlpha = true
				}
				dstRow[si] = srcRow[si+2]   // R
				dstRow[si+1] = srcRow[si+1] // G
				dstRow[si+2] = srcRow[si]   // B
				dstRow[si+3] = a            // A
			}
		}
	} else {
		for row := 0; row < h; row++ {
			dstY := h - 1 - row
			if topDown {
				dstY = row
			}
			srcRow := dib[pixelOffset+row*rowStride:]
			dstRow := img.Pix[dstY*img.Stride:]
			for x := 0; x < w; x++ {
				si := x * 4
				px := binary.LittleEndian.Uint32(srcRow[si : si+4])
				r := extractMaskChannel(px, rMask)
				g := extractMaskChannel(px, gMask)
				b := extractMaskChannel(px, bMask)
				var a uint8
				if aMask != 0 {
					a = extractMaskChannel(px, aMask)
					if a != 0 {
						hasNonZeroAlpha = true
					}
				}
				dstRow[si] = r
				dstRow[si+1] = g
				dstRow[si+2] = b
				dstRow[si+3] = a
			}
		}
	}

	if !hasNonZeroAlpha {
		for i := 3; i < len(img.Pix); i += 4 {
			img.Pix[i] = 0xFF
		}
	}
	return img, nil
}

func extractMaskChannel(px, mask uint32) uint8 {
	if mask == 0 {
		return 0
	}
	shift := bits.TrailingZeros32(mask)
	maxVal := mask >> shift
	val := (px & mask) >> shift
	if maxVal == 255 {
		return uint8(val)
	}
	if maxVal == 0 {
		return 0
	}
	return uint8((val * 255) / maxVal)
}

// DecodeDIBToPNG decodes a Windows CF_DIB payload and encodes it as lossless PNG bytes.
func DecodeDIBToPNG(dib []byte) ([]byte, error) {
	pngBytes, _, err := DecodeDIBToPNGWithHash(dib)
	return pngBytes, err
}

// DecodeDIBToPNGWithHash decodes a Windows CF_DIB payload into lossless PNG bytes
// and returns the canonical EchoGuard image hash.
func DecodeDIBToPNGWithHash(dib []byte) ([]byte, string, error) {
	img, err := DecodeDIB(dib)
	if err != nil {
		return nil, "", err
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, "", fmt.Errorf("encode PNG: %w", err)
	}
	return buf.Bytes(), HashImage(img), nil
}
