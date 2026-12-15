package assets

import (
	"bytes"
	"encoding/binary"
	"image/png"
	"testing"
)

func TestEmbeddedIconAssets(t *testing.T) {
	if len(IconICO) < 6 {
		t.Fatalf("IconICO too small: %d", len(IconICO))
	}
	if binary.LittleEndian.Uint16(IconICO[0:2]) != 0 || binary.LittleEndian.Uint16(IconICO[2:4]) != 1 {
		t.Fatalf("unexpected ICO signature: %x", IconICO[:4])
	}
	wantSizes := []int{16, 24, 32, 48, 64, 128, 256}
	if got := int(binary.LittleEndian.Uint16(IconICO[4:6])); got != len(wantSizes) {
		t.Fatalf("ICO frame count = %d, want %d", got, len(wantSizes))
	}
	for _, sz := range wantSizes {
		img, err := DecodeICOFrame(sz)
		if err != nil {
			t.Fatalf("DecodeICOFrame(%d): %v", sz, err)
		}
		if img.Bounds().Dx() != sz || img.Bounds().Dy() != sz {
			t.Fatalf("frame %d dimensions = %dx%d", sz, img.Bounds().Dx(), img.Bounds().Dy())
		}
	}

	img256, err := png.Decode(bytes.NewReader(IconPNG256))
	if err != nil {
		t.Fatalf("decode IconPNG256: %v", err)
	}
	if img256.Bounds().Dx() != 256 || img256.Bounds().Dy() != 256 {
		t.Fatalf("IconPNG256 dimensions = %dx%d, want 256x256", img256.Bounds().Dx(), img256.Bounds().Dy())
	}
}
