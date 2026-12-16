package main

import (
	"encoding/binary"
	"unicode/utf16"

	"airclip/pc-windows/internal/version"
)

// VS_VERSIONINFO is a tree of DWORD-aligned blocks. Text lengths are in
// UTF-16 code units including the terminator, binary lengths are in bytes.
func buildVersionInfo() []byte {
	le := binary.LittleEndian
	text := func(s string) []byte {
		var b []byte
		for _, u := range utf16.Encode([]rune(s + "\x00")) {
			b = le.AppendUint16(b, u)
		}
		return b
	}
	block := func(key string, kind uint16, value []byte, children ...[]byte) []byte {
		n := len(value)
		if kind == 1 {
			n /= 2
		}
		b := le.AppendUint16([]byte{0, 0}, uint16(n))
		b = append(le.AppendUint16(b, kind), text(key)...)
		add := func(data []byte) {
			for len(b)%4 != 0 {
				b = append(b, 0)
			}
			b = append(b, data...)
		}
		add(value)
		for _, child := range children {
			add(child)
		}
		le.PutUint16(b, uint16(len(b)))
		return b
	}
	const hi, lo = version.Major<<16 | version.Minor, version.Patch << 16
	var fixed []byte
	// VS_FIXEDFILEINFO, VOS_NT_WINDOWS32, VFT_APP.
	for _, word := range []uint32{0xfeef04bd, 0x10000, hi, lo, hi, lo, 0x3f, 0, 0x40004, 1, 0, 0, 0} {
		fixed = le.AppendUint32(fixed, word)
	}
	strings := block("040904B0", 1, nil,
		block("FileDescription", 1, text("AirClip")),
		block("FileVersion", 1, text(version.String())),
		block("OriginalFilename", 1, text("AirClip.exe")),
		block("ProductName", 1, text("AirClip")),
		block("ProductVersion", 1, text(version.String())))
	translation := le.AppendUint16(le.AppendUint16(nil, langEnUS), 1200)
	return block("VS_VERSION_INFO", 0, fixed, block("StringFileInfo", 1, nil, strings),
		block("VarFileInfo", 1, nil, block("Translation", 0, translation)))
}
