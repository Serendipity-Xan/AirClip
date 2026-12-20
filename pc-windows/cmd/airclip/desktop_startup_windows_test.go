package main

import (
	"runtime"
	"strings"
	"testing"
	"time"
	"unsafe"
)

func TestDev20StartupThemeBeforeScript(t *testing.T) {
	for _, tc := range []struct {
		dark bool
		argb string
		root string
		css  string
	}{
		{true, "FF121318", `<html lang="zh-CN" data-startup="native">`, "--bg: #121318;"},
		{false, "FFFFFFFF", `<html lang="zh-CN" data-startup="native" class="light">`, "--bg: white;"},
	} {
		head, _, ok := strings.Cut(startupDocument("fixture", tc.dark), "</head>")
		if !ok || startupARGB(tc.dark) != tc.argb || !strings.Contains(head, tc.root) ||
			!strings.Contains(head, tc.css) || !strings.Contains(head, "background: var(--bg);") {
			t.Errorf("WebView background or initial HTML theme missing for dark=%t", tc.dark)
		}
	}
}

// Use a private 32-bit bitmap only. No HWND, hooks, desktop surface or WebView.
func TestDev20StartupBackgroundHandoff(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	dc, _, err := startupGDI.NewProc("CreateCompatibleDC").Call(0)
	if dc == 0 {
		t.Fatal(err)
	}
	defer startupGDI.NewProc("DeleteDC").Call(dc)
	// BITMAPINFOHEADER: width 8, height 8, one plane, 32 bits, BI_RGB.
	header := [11]uint32{40, 8, 8, 1 | 32<<16}
	var bits uintptr
	bitmap, _, err := startupGDI.NewProc("CreateDIBSection").Call(dc,
		uintptr(unsafe.Pointer(&header)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bitmap == 0 {
		t.Fatal(err)
	}
	defer startupGDI.NewProc("DeleteObject").Call(bitmap)
	selectObject := startupGDI.NewProc("SelectObject")
	old, _, _ := selectObject.Call(dc, bitmap)
	defer selectObject.Call(dc, old)
	bounds := [4]int32{0, 0, 8, 8}
	check := func(phase string, want uintptr) {
		t.Helper()
		for _, xy := range [][2]uintptr{{0, 0}, {4, 4}, {7, 7}} {
			got, _, _ := startupGDI.NewProc("GetPixel").Call(dc, xy[0], xy[1])
			if got != want {
				t.Fatalf("%s %v: color %#x, want %#x", phase, xy, got, want)
			}
		}
	}
	for _, dark := range []bool{true, false} {
		want, opposite := uintptr(0x181312), uintptr(0xffffff)
		if !dark {
			want, opposite = opposite, want
		}
		s := desktopStartup{dark: dark, start: time.Now().Add(time.Hour)}
		s.paint(dc, bounds)
		check("before fade", want)
		// Simulate a theme change between native creation and the first snapshot.
		s.dark = !dark
		s.cover = 1 // synthetic control ID, used only for the equality check
		brush := s.windowProc(0, 0x138, dc, s.cover, 0, 0)
		s.cover = 0
		uiUser.NewProc("FillRect").Call(dc, uintptr(unsafe.Pointer(&bounds)), brush)
		check("cover erase", opposite)
		s.reveal()
		s.reveal()
		s.start = time.Now().Add(-time.Hour)
		s.dark = dark
		s.paint(dc, bounds)
		check("after handoff", want)
		if !s.revealed || s.icon != 0 {
			t.Fatal("late paint revived the startup icon")
		}
		s.finish()
	}
}

func TestDev20StartupFadeThreshold(t *testing.T) {
	for _, tc := range []struct {
		ms    int
		alpha uintptr
	}{{-1, 0}, {299, 0}, {300, 0}, {301, 1}, {375, 127}, {450, 255}, {1000, 255}} {
		s := desktopStartup{start: time.Unix(1, 0)}
		at := s.start.Add(time.Duration(tc.ms) * time.Millisecond)
		if got := s.iconAlpha(at); got != tc.alpha {
			t.Errorf("%dms: icon opacity %d, want %d", tc.ms, got, tc.alpha)
		}
		s.reveal()
		if s.iconAlpha(at) != 0 || s.iconAlpha(at.Add(time.Hour)) != 0 {
			t.Errorf("%dms: ready window retained or restarted the fade", tc.ms)
		}
	}
}
