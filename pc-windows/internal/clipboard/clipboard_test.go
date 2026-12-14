package clipboard

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"path/filepath"
	"testing"
	"time"
	"unicode/utf16"

	"golang.org/x/image/bmp"
)

func TestEncodeUTF16LE(t *testing.T) {
	input := "Hello 世界!"
	raw := EncodeUTF16LE(input)
	if len(raw)%2 != 0 {
		t.Fatalf("UTF-16LE byte length must be even, got %d", len(raw))
	}
	u16 := make([]uint16, len(raw)/2)
	for i := range u16 {
		u16[i] = binary.LittleEndian.Uint16(raw[i*2:])
	}
	if u16[len(u16)-1] != 0 {
		t.Fatalf("missing NUL terminator")
	}
	got := string(utf16.Decode(u16[:len(u16)-1]))
	if got != input {
		t.Fatalf("roundtrip mismatch: got %q, want %q", got, input)
	}
}

func TestEncodeDIBFromPNG(t *testing.T) {
	// 2x2 image:
	// (0,0) top-left = Red (255, 0, 0, 255)
	// (1,0) top-right = Green (0, 255, 0, 255)
	// (0,1) bottom-left = Blue (0, 0, 255, 255)
	// (1,1) bottom-right = Transparent (0, 0, 0, 0) -> BGRA white+A0 (255,255,255,0)
	img := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	img.SetNRGBA(0, 0, color.NRGBA{R: 255, G: 0, B: 0, A: 255})
	img.SetNRGBA(1, 0, color.NRGBA{R: 0, G: 255, B: 0, A: 255})
	img.SetNRGBA(0, 1, color.NRGBA{R: 0, G: 0, B: 255, A: 255})
	img.SetNRGBA(1, 1, color.NRGBA{R: 0, G: 0, B: 0, A: 0})

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}

	dib, err := EncodeDIB(buf.Bytes())
	if err != nil {
		t.Fatalf("EncodeDIB failed: %v", err)
	}
	if len(dib) != 40+2*2*4 {
		t.Fatalf("unexpected DIB size: got %d, want %d", len(dib), 40+16)
	}

	// Verify BITMAPINFOHEADER
	if got := binary.LittleEndian.Uint32(dib[0:4]); got != 40 {
		t.Fatalf("biSize = %d, want 40", got)
	}
	if got := int32(binary.LittleEndian.Uint32(dib[4:8])); got != 2 {
		t.Fatalf("biWidth = %d, want 2", got)
	}
	if got := int32(binary.LittleEndian.Uint32(dib[8:12])); got != 2 {
		t.Fatalf("biHeight = %d, want +2 (bottom-up)", got)
	}
	if got := binary.LittleEndian.Uint16(dib[12:14]); got != 1 {
		t.Fatalf("biPlanes = %d, want 1", got)
	}
	if got := binary.LittleEndian.Uint16(dib[14:16]); got != 32 {
		t.Fatalf("biBitCount = %d, want 32", got)
	}
	if got := binary.LittleEndian.Uint32(dib[16:20]); got != 0 {
		t.Fatalf("biCompression = %d, want 0 (BI_RGB)", got)
	}
	if got := binary.LittleEndian.Uint32(dib[20:24]); got != 16 {
		t.Fatalf("biSizeImage = %d, want 16", got)
	}

	// Bottom-up row 0 = image y=1: (0,1)=Blue -> BGRA(255,0,0,255), (1,1)=Transparent -> BGRA(255,255,255,0)
	pixels := dib[40:]
	want := []byte{
		255, 0, 0, 255, // (0,1) Blue in BGRA
		255, 255, 255, 0, // (1,1) Transparent white in BGRA
		0, 0, 255, 255, // (0,0) Red in BGRA
		0, 255, 0, 255, // (1,0) Green in BGRA
	}
	if !bytes.Equal(pixels, want) {
		t.Fatalf("pixel bytes mismatch:\ngot:  %v\nwant: %v", pixels, want)
	}
}

func TestEncodeDIBFromJPEGAndBMP(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 4, 3))
	for y := 0; y < 3; y++ {
		for x := 0; x < 4; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 120, G: 80, B: 200, A: 255})
		}
	}

	var jpgBuf bytes.Buffer
	if err := jpeg.Encode(&jpgBuf, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	dibJPG, err := EncodeDIB(jpgBuf.Bytes())
	if err != nil {
		t.Fatalf("EncodeDIB(JPEG) failed: %v", err)
	}
	if len(dibJPG) != 40+4*3*4 {
		t.Fatalf("unexpected JPEG DIB size: %d", len(dibJPG))
	}

	var bmpBuf bytes.Buffer
	if err := bmp.Encode(&bmpBuf, img); err != nil {
		t.Fatal(err)
	}
	dibBMP, err := EncodeDIB(bmpBuf.Bytes())
	if err != nil {
		t.Fatalf("EncodeDIB(BMP) failed: %v", err)
	}
	if len(dibBMP) != 40+4*3*4 {
		t.Fatalf("unexpected BMP DIB size: %d", len(dibBMP))
	}

	if _, err := EncodeDIB([]byte("not-an-image")); err == nil {
		t.Fatal("expected error for invalid image bytes")
	}
}

func TestEncodeDropFilesLayout(t *testing.T) {
	dir := t.TempDir()
	p1 := filepath.Join(dir, "a.png")
	p2 := filepath.Join(dir, "测试文件.mp4")

	raw, err := EncodeDropFiles([]string{p1, p2})
	if err != nil {
		t.Fatalf("EncodeDropFiles failed: %v", err)
	}
	if len(raw) <= 24 {
		t.Fatalf("DROPFILES payload unexpectedly short: %d", len(raw))
	}

	// Verify 20-byte DROPFILES header.
	if pFiles := binary.LittleEndian.Uint32(raw[0:4]); pFiles != 20 {
		t.Fatalf("pFiles = %d, want 20", pFiles)
	}
	if ptX := binary.LittleEndian.Uint32(raw[4:8]); ptX != 0 {
		t.Fatalf("pt.x = %d, want 0", ptX)
	}
	if ptY := binary.LittleEndian.Uint32(raw[8:12]); ptY != 0 {
		t.Fatalf("pt.y = %d, want 0", ptY)
	}
	if fNC := binary.LittleEndian.Uint32(raw[12:16]); fNC != 0 {
		t.Fatalf("fNC = %d, want 0", fNC)
	}
	if fWide := binary.LittleEndian.Uint32(raw[16:20]); fWide != 1 {
		t.Fatalf("fWide = %d, want 1", fWide)
	}

	// Decode UTF-16LE null-separated list starting at offset 20.
	body := raw[20:]
	if len(body)%2 != 0 {
		t.Fatalf("body byte length must be even: %d", len(body))
	}
	u16 := make([]uint16, len(body)/2)
	for i := range u16 {
		u16[i] = binary.LittleEndian.Uint16(body[i*2:])
	}
	if len(u16) < 2 || u16[len(u16)-1] != 0 || u16[len(u16)-2] != 0 {
		t.Fatalf("DROPFILES must end with double UTF-16 NUL, tail=%v", u16[len(u16)-2:])
	}

	var decoded []string
	start := 0
	for i, ch := range u16 {
		if ch == 0 {
			if i == start {
				break // double NUL reached
			}
			decoded = append(decoded, string(utf16.Decode(u16[start:i])))
			start = i + 1
		}
	}

	want1, _ := filepath.Abs(p1)
	want2, _ := filepath.Abs(p2)
	if len(decoded) != 2 || decoded[0] != want1 || decoded[1] != want2 {
		t.Fatalf("decoded paths = %v, want [%q, %q]", decoded, want1, want2)
	}

	// Verify DecodeDropFiles roundtrip directly.
	parsed, err := DecodeDropFiles(raw)
	if err != nil {
		t.Fatalf("DecodeDropFiles failed: %v", err)
	}
	if len(parsed) != 2 || parsed[0] != want1 || parsed[1] != want2 {
		t.Fatalf("DecodeDropFiles = %v, want [%q, %q]", parsed, want1, want2)
	}
}

func TestDecodeUTF16LEAndANSIHelper(t *testing.T) {
	in := "AirClip 剪贴板同步 🚀\nLine2"
	encoded := EncodeUTF16LE(in)
	// Append trailing padding after NUL to simulate oversized GlobalAlloc blocks.
	encoded = append(encoded, 0x41, 0x00, 0x42, 0x00)
	if got := DecodeUTF16LE(encoded); got != in {
		t.Fatalf("DecodeUTF16LE = %q, want %q", got, in)
	}

	// ANSI DROPFILES (fWide = 0)
	var ansi bytes.Buffer
	var hdr [20]byte
	binary.LittleEndian.PutUint32(hdr[0:4], 20)
	binary.LittleEndian.PutUint32(hdr[16:20], 0)
	ansi.Write(hdr[:])
	ansi.WriteString(`C:\temp\one.txt`)
	ansi.WriteByte(0)
	ansi.WriteString(`C:\temp\two.jpg`)
	ansi.Write([]byte{0, 0})

	got, err := DecodeDropFiles(ansi.Bytes())
	if err != nil {
		t.Fatalf("DecodeDropFiles(ANSI) failed: %v", err)
	}
	if len(got) != 2 || got[0] != `C:\temp\one.txt` || got[1] != `C:\temp\two.jpg` {
		t.Fatalf("unexpected ANSI paths: %v", got)
	}
}

func TestDecodeDIBToPNGRoundtripAndFormats(t *testing.T) {
	// 1. Roundtrip 32-bit bottom-up DIB from EncodeDIB (with opaque + transparent pixels).
	src := image.NewNRGBA(image.Rect(0, 0, 3, 2))
	src.SetNRGBA(0, 0, color.NRGBA{R: 250, G: 10, B: 20, A: 255})
	src.SetNRGBA(1, 0, color.NRGBA{R: 30, G: 240, B: 40, A: 255})
	src.SetNRGBA(2, 0, color.NRGBA{R: 50, G: 60, B: 230, A: 255})
	src.SetNRGBA(0, 1, color.NRGBA{R: 120, G: 130, B: 140, A: 128})
	src.SetNRGBA(1, 1, color.NRGBA{R: 0, G: 0, B: 0, A: 0}) // transparent -> white RGB in EncodeDIB
	src.SetNRGBA(2, 1, color.NRGBA{R: 200, G: 150, B: 50, A: 255})

	var srcPNG bytes.Buffer
	if err := png.Encode(&srcPNG, src); err != nil {
		t.Fatal(err)
	}
	dib, err := EncodeDIB(srcPNG.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	outPNG, outHash, err := DecodeDIBToPNGWithHash(dib)
	if err != nil {
		t.Fatalf("DecodeDIBToPNGWithHash failed: %v", err)
	}
	if !bytes.HasPrefix(outPNG, []byte{0x89, 'P', 'N', 'G'}) {
		t.Fatal("output is not valid PNG")
	}
	// Hash from original image bytes MUST match hash read back from DIB!
	origHash := HashImageBytes(srcPNG.Bytes())
	if outHash != origHash {
		t.Fatalf("EchoGuard image hash mismatch across EncodeDIB->DecodeDIB: got %s, want %s", outHash, origHash)
	}

	decoded, err := png.Decode(bytes.NewReader(outPNG))
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Bounds().Dx() != 3 || decoded.Bounds().Dy() != 2 {
		t.Fatalf("unexpected decoded bounds: %v", decoded.Bounds())
	}
	px := color.NRGBAModel.Convert(decoded.At(0, 0)).(color.NRGBA)
	if px != (color.NRGBA{R: 250, G: 10, B: 20, A: 255}) {
		t.Fatalf("pixel (0,0) = %+v, want red", px)
	}

	// 2. 32-bit top-down BGRX screenshot (all alpha bytes = 0, common from Win+Shift+S / GDI).
	bgrx := make([]byte, 40+2*2*4)
	binary.LittleEndian.PutUint32(bgrx[0:4], 40)
	binary.LittleEndian.PutUint32(bgrx[4:8], 2)
	hNeg := int32(-2)
	binary.LittleEndian.PutUint32(bgrx[8:12], uint32(hNeg)) // negative = top-down
	binary.LittleEndian.PutUint16(bgrx[12:14], 1)
	binary.LittleEndian.PutUint16(bgrx[14:16], 32)
	binary.LittleEndian.PutUint32(bgrx[16:20], 0) // BI_RGB
	// (0,0) BGRX = (10, 20, 30, 0)
	copy(bgrx[40:44], []byte{10, 20, 30, 0})
	imgBGRX, err := DecodeDIB(bgrx)
	if err != nil {
		t.Fatalf("DecodeDIB(BGRX) failed: %v", err)
	}
	c0 := color.NRGBAModel.Convert(imgBGRX.At(0, 0)).(color.NRGBA)
	if c0 != (color.NRGBA{R: 30, G: 20, B: 10, A: 255}) {
		t.Fatalf("BGRX pixel (0,0) = %+v, want opaque (30,20,10,255)", c0)
	}

	// 3. 32-bit BI_BITFIELDS (40-byte header + 12-byte RGB masks).
	bf := make([]byte, 40+12+1*1*4)
	binary.LittleEndian.PutUint32(bf[0:4], 40)
	binary.LittleEndian.PutUint32(bf[4:8], 1)
	binary.LittleEndian.PutUint32(bf[8:12], 1)
	binary.LittleEndian.PutUint16(bf[12:14], 1)
	binary.LittleEndian.PutUint16(bf[14:16], 32)
	binary.LittleEndian.PutUint32(bf[16:20], 3)          // BI_BITFIELDS
	binary.LittleEndian.PutUint32(bf[40:44], 0x00FF0000) // R mask
	binary.LittleEndian.PutUint32(bf[44:48], 0x0000FF00) // G mask
	binary.LittleEndian.PutUint32(bf[48:52], 0x000000FF) // B mask
	binary.LittleEndian.PutUint32(bf[52:56], 0x00AA55CC) // R=AA, G=55, B=CC
	imgBF, err := DecodeDIB(bf)
	if err != nil {
		t.Fatalf("DecodeDIB(BI_BITFIELDS) failed: %v", err)
	}
	cBF := color.NRGBAModel.Convert(imgBF.At(0, 0)).(color.NRGBA)
	if cBF != (color.NRGBA{R: 0xAA, G: 0x55, B: 0xCC, A: 255}) {
		t.Fatalf("BI_BITFIELDS pixel = %+v, want (0xAA,0x55,0xCC,255)", cBF)
	}

	// 4. 24-bit bottom-up DIB with width=3 (row stride = 12 bytes due to 4-byte padding).
	dib24 := make([]byte, 40+12*2)
	binary.LittleEndian.PutUint32(dib24[0:4], 40)
	binary.LittleEndian.PutUint32(dib24[4:8], 3)
	binary.LittleEndian.PutUint32(dib24[8:12], 2)
	binary.LittleEndian.PutUint16(dib24[12:14], 1)
	binary.LittleEndian.PutUint16(dib24[14:16], 24)
	// Row 0 (bottom, y=1): x=2 BGR=(11,22,33)
	copy(dib24[40+6:40+9], []byte{11, 22, 33})
	// Row 1 (top, y=0): x=0 BGR=(44,55,66)
	copy(dib24[40+12:40+15], []byte{44, 55, 66})
	img24, err := DecodeDIB(dib24)
	if err != nil {
		t.Fatalf("DecodeDIB(24-bit) failed: %v", err)
	}
	cTop := color.NRGBAModel.Convert(img24.At(0, 0)).(color.NRGBA)
	cBot := color.NRGBAModel.Convert(img24.At(2, 1)).(color.NRGBA)
	if cTop != (color.NRGBA{R: 66, G: 55, B: 44, A: 255}) || cBot != (color.NRGBA{R: 33, G: 22, B: 11, A: 255}) {
		t.Fatalf("24-bit DIB mismatch: top=%+v bot=%+v", cTop, cBot)
	}
}

func TestEchoGuardTTLAndNormalization(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	g := NewEchoGuard(6 * time.Second)
	g.now = func() time.Time { return now }

	hCRLF := HashText("hello\r\nworld")
	hLF := HashText("hello\nworld")
	if hCRLF != hLF {
		t.Fatalf("CRLF/LF text hashes should match: %s vs %s", hCRLF, hLF)
	}

	g.Suppress(hCRLF)
	if !g.IsSuppressed(hLF) {
		t.Fatal("expected suppressed immediately after Suppress")
	}

	now = now.Add(5 * time.Second)
	if !g.IsSuppressed(hLF) {
		t.Fatal("expected still suppressed at t+5s")
	}

	now = now.Add(2 * time.Second) // t+7s > 6s TTL
	if g.IsSuppressed(hLF) {
		t.Fatal("expected expired after 6s TTL")
	}
}
