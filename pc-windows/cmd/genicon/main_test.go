package main

import (
	"bytes"
	"encoding/binary"
	"image/png"
	"testing"
)

func TestBuildICOAndSYSO(t *testing.T) {
	frames := make([]iconFrame, 0, len(icoSizes))
	for _, sz := range icoSizes {
		img := renderAirClipIcon(sz)
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatalf("encode %d PNG: %v", sz, err)
		}
		frames = append(frames, iconFrame{Width: sz, Height: sz, PNG: buf.Bytes()})
	}

	ico := buildPNGICO(frames)
	if len(ico) < 6+len(icoSizes)*16 {
		t.Fatalf("ICO too small: %d", len(ico))
	}
	if binary.LittleEndian.Uint16(ico[0:2]) != 0 || binary.LittleEndian.Uint16(ico[2:4]) != 1 {
		t.Fatalf("invalid ICO header: %x", ico[:4])
	}
	if got := int(binary.LittleEndian.Uint16(ico[4:6])); got != len(icoSizes) {
		t.Fatalf("ICO count = %d, want %d", got, len(icoSizes))
	}

	syso := buildAMD64RsrcSYSO(frames, buildManifestXML())
	if len(syso) < 60 {
		t.Fatalf("SYSO too small: %d", len(syso))
	}
	if machine := binary.LittleEndian.Uint16(syso[0:2]); machine != imageFileMachineAMD64 {
		t.Fatalf("COFF machine = 0x%x, want 0x%x", machine, imageFileMachineAMD64)
	}
	if secName := string(bytes.TrimRight(syso[20:28], "\x00")); secName != ".rsrc" {
		t.Fatalf("COFF section = %q, want .rsrc", secName)
	}
	wantRelocs := uint16(len(frames) + 3) // RT_ICON + RT_GROUP_ICON + RT_VERSION + RT_MANIFEST
	if gotRelocs := binary.LittleEndian.Uint16(syso[52:54]); gotRelocs != wantRelocs {
		t.Fatalf("COFF relocations = %d, want %d", gotRelocs, wantRelocs)
	}
}
