//go:generate go run ../cmd/genicon -out ..

package assets

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"fmt"
	"image"
	"image/draw"
	"image/png"
)

// IconICO is the multi-resolution Windows ICO (16/24/32/48/64/128/256, PNG-encoded).
//
//go:embed airclip.ico
var IconICO []byte

// IconPNG256 is the 256x256 master AirClip icon PNG.
//
//go:embed airclip-256.png
var IconPNG256 []byte

// DecodeICOFrame extracts and decodes the PNG frame matching size x size from IconICO.
func DecodeICOFrame(size int) (*image.NRGBA, error) {
	if len(IconICO) < 6 {
		return nil, fmt.Errorf("airclip.ico too short: %d bytes", len(IconICO))
	}
	if binary.LittleEndian.Uint16(IconICO[0:2]) != 0 || binary.LittleEndian.Uint16(IconICO[2:4]) != 1 {
		return nil, fmt.Errorf("invalid ICO header")
	}
	count := int(binary.LittleEndian.Uint16(IconICO[4:6]))
	if len(IconICO) < 6+count*16 {
		return nil, fmt.Errorf("truncated ICO directory")
	}

	for i := 0; i < count; i++ {
		ent := IconICO[6+i*16 : 6+(i+1)*16]
		w := int(ent[0])
		h := int(ent[1])
		if w == 0 {
			w = 256
		}
		if h == 0 {
			h = 256
		}
		if w != size || h != size {
			continue
		}
		byteSize := int(binary.LittleEndian.Uint32(ent[8:12]))
		offset := int(binary.LittleEndian.Uint32(ent[12:16]))
		if offset < 0 || byteSize <= 0 || offset+byteSize > len(IconICO) {
			return nil, fmt.Errorf("invalid ICO entry %d bounds", i)
		}
		decoded, err := png.Decode(bytes.NewReader(IconICO[offset : offset+byteSize]))
		if err != nil {
			return nil, fmt.Errorf("decode %dx%d ICO frame: %w", size, size, err)
		}
		b := decoded.Bounds()
		out := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
		draw.Draw(out, out.Bounds(), decoded, b.Min, draw.Src)
		return out, nil
	}

	return nil, fmt.Errorf("size %dx%d not found in airclip.ico", size, size)
}
