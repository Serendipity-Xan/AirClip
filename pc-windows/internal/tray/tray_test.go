//go:build windows

package tray

import (
	"encoding/binary"
	"path/filepath"
	"runtime"
	"testing"
	"unicode/utf16"
	"unsafe"
)

func TestWin32StructABISizes(t *testing.T) {
	if runtime.GOARCH != "amd64" {
		t.Skip("ABI size assertions are for windows/amd64")
	}
	if got := unsafe.Sizeof(notifyIconDataW{}); got != 976 {
		t.Fatalf("sizeof(NOTIFYICONDATAW) = %d, want 976", got)
	}
	if got := unsafe.Sizeof(wndClassExW{}); got != 80 {
		t.Fatalf("sizeof(WNDCLASSEXW) = %d, want 80", got)
	}
	if got := unsafe.Sizeof(winMsg{}); got != 48 {
		t.Fatalf("sizeof(MSG) = %d, want 48", got)
	}
	if got := unsafe.Sizeof(openFileNameW{}); got != 152 {
		t.Fatalf("sizeof(OPENFILENAMEW) = %d, want 152", got)
	}
	if got := unsafe.Sizeof(rect{}); got != 16 {
		t.Fatalf("sizeof(RECT) = %d, want 16", got)
	}
	if got := unsafe.Sizeof(monitorInfo{}); got != 40 {
		t.Fatalf("sizeof(MONITORINFO) = %d, want 40", got)
	}
	if got := unsafe.Sizeof(msllHookStruct{}); got != 32 {
		t.Fatalf("sizeof(MSLLHOOKSTRUCT) = %d, want 32", got)
	}
	if got := unsafe.Sizeof(paintStruct{}); got != 72 {
		t.Fatalf("sizeof(PAINTSTRUCT) = %d, want 72", got)
	}
}

func TestParseOpenFileNames(t *testing.T) {
	encode := func(parts ...string) []uint16 {
		var out []uint16
		for _, p := range parts {
			out = append(out, utf16.Encode([]rune(p))...)
			out = append(out, 0)
		}
		out = append(out, 0)
		return out
	}

	// Single file selection
	single := ParseOpenFileNames(encode(`C:\Users\demo\pic.png`))
	if len(single) != 1 || single[0] != `C:\Users\demo\pic.png` {
		t.Fatalf("single parse mismatch: %v", single)
	}

	// Multi-file selection (dir + filenames)
	multi := ParseOpenFileNames(encode(`C:\Users\demo`, "a.png", "测试.pdf"))
	want1 := filepath.Join(`C:\Users\demo`, "a.png")
	want2 := filepath.Join(`C:\Users\demo`, "测试.pdf")
	if len(multi) != 2 || multi[0] != want1 || multi[1] != want2 {
		t.Fatalf("multi parse mismatch: got %v, want [%q, %q]", multi, want1, want2)
	}

	// Empty / cancelled
	if got := ParseOpenFileNames([]uint16{0, 0}); len(got) != 0 {
		t.Fatalf("expected empty slice, got %v", got)
	}
}

func TestBuildIconDIBResource(t *testing.T) {
	appDib := BuildAppIconDIBResource()
	if len(appDib) != 4264 {
		t.Fatalf("app icon DIB size = %d, want 4264", len(appDib))
	}

	var connDib, discDib []byte
	for _, connected := range []bool{true, false} {
		dib := BuildIconDIBResource(connected)
		// 40-byte header + 32*32*4 XOR + 32*4 AND = 40 + 4096 + 128 = 4264 bytes
		if len(dib) != 4264 {
			t.Fatalf("connected=%v: DIB size = %d, want 4264", connected, len(dib))
		}
		if biSize := binary.LittleEndian.Uint32(dib[0:4]); biSize != 40 {
			t.Fatalf("biSize = %d, want 40", biSize)
		}
		if w := binary.LittleEndian.Uint32(dib[4:8]); w != 32 {
			t.Fatalf("biWidth = %d, want 32", w)
		}
		if h := binary.LittleEndian.Uint32(dib[8:12]); h != 64 {
			t.Fatalf("biHeight = %d, want 64 (2*32 for XOR+AND)", h)
		}
		if bpp := binary.LittleEndian.Uint16(dib[14:16]); bpp != 32 {
			t.Fatalf("biBitCount = %d, want 32", bpp)
		}
		if connected {
			connDib = dib
		} else {
			discDib = dib
		}
	}
	diffCount := 0
	for i := 40; i < len(connDib); i++ {
		if connDib[i] != discDib[i] {
			diffCount++
		}
	}
	if diffCount == 0 {
		t.Fatal("expected connected and disconnected tray icons to differ visually")
	}
}
