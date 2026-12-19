package main

import (
	"os"
	"strings"
	"time"
	"unsafe"

	"airclip/pc-windows/internal/tray"
	"golang.org/x/sys/windows"
)

const (
	startupBackground = "WEBVIEW2_DEFAULT_BACKGROUND_COLOR"
	startupTimer      = 0xAC18
	startupDelay      = 300 * time.Millisecond
)

func startupARGB(dark bool) string {
	if dark {
		return "FF121318"
	}
	return "FFFFFFFF"
}

func startupDocument(key string, dark bool) string {
	root := `<html lang="zh-CN" data-startup="native"`
	if !dark {
		root += ` class="light"`
	}
	return strings.Replace(desktopDocument(key), `<html lang="zh-CN">`, root+">", 1)
}

func startupAlpha(elapsed time.Duration) uintptr {
	const fade = 150 * time.Millisecond
	return uintptr(min(fade, max(0, elapsed-startupDelay)) * 255 / fade)
}

var startupGDI = windows.NewLazySystemDLL("gdi32.dll")
var startupBlend = windows.NewLazySystemDLL("msimg32.dll").NewProc("AlphaBlend")
var startupControls = windows.NewLazySystemDLL("comctl32.dll")

// go-webview2 shows its own HWND before Embed enters the nested message loop.
// Observe just this UI thread until the host first shows, so native paint and
// the timer work even while the WebView2 environment is still being created.
type desktopStartup struct {
	dark                              bool
	start                             time.Time
	hook, host, subclass, cover, icon uintptr
}

func beginDesktopStartup() *desktopStartup {
	s := &desktopStartup{dark: os.Getenv(startupBackground) != startupARGB(false)}
	// Also cover standalone --desktop-ui and a fresh user data directory.
	_ = os.Setenv(startupBackground, startupARGB(s.dark))
	type cwpStruct struct {
		lParam, wParam uintptr
		message        uint32
		hwnd           uintptr
	}
	cb := windows.NewCallback(func(code int32, w uintptr, m *cwpStruct) uintptr {
		if code >= 0 && s.host == 0 && m != nil && m.message == 0x18 && m.wParam != 0 { // WM_SHOWWINDOW
			var name [32]uint16
			uiUser.NewProc("GetClassNameW").Call(m.hwnd, uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)))
			if windows.UTF16ToString(name[:]) == "webview" {
				s.attach(m.hwnd)
			}
		}
		r, _, _ := uiUser.NewProc("CallNextHookEx").Call(0, uintptr(code), w, uintptr(unsafe.Pointer(m)))
		return r
	})
	s.hook, _, _ = uiUser.NewProc("SetWindowsHookExW").Call(4, cb, 0, uintptr(windows.GetCurrentThreadId())) // WH_CALLWNDPROC
	return s
}

func (s *desktopStartup) unhook() {
	if s.hook != 0 {
		uiUser.NewProc("UnhookWindowsHookEx").Call(s.hook)
		s.hook = 0
	}
}

func (s *desktopStartup) attach(hwnd uintptr) {
	s.host = hwnd
	s.start = time.Now()
	s.unhook()
	themeCaption(hwnd, s.dark)
	s.subclass = windows.NewCallback(s.windowProc)
	ok, _, _ := startupControls.NewProc("SetWindowSubclass").Call(hwnd, s.subclass, startupTimer, 0)
	if ok == 0 {
		return
	}
	class := windows.StringToUTF16Ptr("STATIC")
	// WS_CHILD | WS_DISABLED | WS_CLIPSIBLINGS | SS_OWNERDRAW
	s.cover, _, _ = uiUser.NewProc("CreateWindowExW").Call(0, uintptr(unsafe.Pointer(class)), 0, 0x4c00000d,
		0, 0, 0, 0, hwnd, startupTimer, 0, 0)
	s.resize()
	uiUser.NewProc("SetTimer").Call(hwnd, startupTimer, uintptr(startupDelay/time.Millisecond), 0)
}

func (s *desktopStartup) resize() {
	if s.cover == 0 {
		return
	}
	var r [4]int32
	uiUser.NewProc("GetClientRect").Call(s.host, uintptr(unsafe.Pointer(&r)))
	uiUser.NewProc("SetWindowPos").Call(s.cover, 0, 0, 0, uintptr(r[2]), uintptr(r[3]), 0x50)
}

func (s *desktopStartup) windowProc(hwnd, msg, w, l, id, ref uintptr) uintptr {
	switch msg {
	case 0x14: // WM_ERASEBKGND, including UpdateWindow before the first child paint
		var bounds [4]int32
		uiUser.NewProc("GetClientRect").Call(hwnd, uintptr(unsafe.Pointer(&bounds)))
		s.paint(w, bounds)
		return 1
	case 5: // WM_SIZE
		s.resize()
	case 0x113: // WM_TIMER
		if w == startupTimer && s.cover != 0 {
			if startupAlpha(time.Since(s.start)) < 255 {
				uiUser.NewProc("SetTimer").Call(hwnd, startupTimer, 16, 0)
			} else {
				uiUser.NewProc("KillTimer").Call(hwnd, startupTimer)
			}
			uiUser.NewProc("InvalidateRect").Call(s.cover, 0, 0)
			return 0
		}
	case 0x2b: // WM_DRAWITEM
		if w == startupTimer && l != 0 {
			type drawItem struct {
				kind, id, item, action, state uint32
				control, dc                   uintptr
				bounds                        [4]int32
				data                          uintptr
			}
			d := (*drawItem)(*(*unsafe.Pointer)(unsafe.Pointer(&l)))
			if d.control == s.cover {
				s.paint(d.dc, d.bounds)
				return 1
			}
		}
	case 0x82: // WM_NCDESTROY
		s.host, s.cover = 0, 0
	}
	v, _, _ := startupControls.NewProc("DefSubclassProc").Call(hwnd, msg, w, l)
	return v
}

func (s *desktopStartup) paint(dc uintptr, bounds [4]int32) {
	bg := uintptr(0xffffff)
	if s.dark {
		bg = 0x181312
	} // COLORREF
	brush, _, _ := startupGDI.NewProc("CreateSolidBrush").Call(bg)
	defer startupGDI.NewProc("DeleteObject").Call(brush)
	fill := uiUser.NewProc("FillRect")
	fill.Call(dc, uintptr(unsafe.Pointer(&bounds)), brush)
	alpha := startupAlpha(time.Since(s.start))
	if alpha == 0 {
		return
	}
	if s.icon == 0 {
		dib := tray.BuildAppIconDIBResource()
		s.icon, _, _ = uiUser.NewProc("CreateIconFromResourceEx").Call(uintptr(unsafe.Pointer(&dib[0])), uintptr(len(dib)), 1, 0x30000, 32, 32, 0)
	}
	if s.icon == 0 {
		return
	}
	dpi := uintptr(96)
	if get := uiUser.NewProc("GetDpiForWindow"); get.Find() == nil {
		dpi, _, _ = get.Call(s.host)
	}
	size := max(32, dpi*32/96)
	mem, _, _ := startupGDI.NewProc("CreateCompatibleDC").Call(dc)
	if mem == 0 {
		return
	}
	defer startupGDI.NewProc("DeleteDC").Call(mem)
	bmp, _, _ := startupGDI.NewProc("CreateCompatibleBitmap").Call(dc, size, size)
	if bmp == 0 {
		return
	}
	defer startupGDI.NewProc("DeleteObject").Call(bmp)
	selectObject := startupGDI.NewProc("SelectObject")
	old, _, _ := selectObject.Call(mem, bmp)
	defer selectObject.Call(mem, old)
	r := [4]int32{0, 0, int32(size), int32(size)}
	fill.Call(mem, uintptr(unsafe.Pointer(&r)), brush)
	uiUser.NewProc("DrawIconEx").Call(mem, 0, 0, s.icon, size, size, 0, 0, 3)
	x, y := (bounds[2]-int32(size))/2, (bounds[3]-int32(size))/2
	startupBlend.Call(dc, uintptr(x), uintptr(y), size, size, mem, 0, 0, size, size, alpha<<16)
}

func (s *desktopStartup) finish() {
	s.unhook()
	if s.host != 0 {
		uiUser.NewProc("KillTimer").Call(s.host, startupTimer)
		startupControls.NewProc("RemoveWindowSubclass").Call(s.host, s.subclass, startupTimer)
		if s.cover != 0 {
			uiUser.NewProc("DestroyWindow").Call(s.cover)
		}
		s.host, s.cover = 0, 0
	}
	if s.icon != 0 {
		uiUser.NewProc("DestroyIcon").Call(s.icon)
		s.icon = 0
	}
}
