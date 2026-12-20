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
var startupDefSubclassProc = startupControls.NewProc("DefSubclassProc")

// go-webview2 shows its own HWND before Embed enters the nested message loop.
// Watch this UI thread through Embed and navigation. A child may move to
// HWND_TOP before NewWithOptions returns or after the initial Resize.
type desktopStartup struct {
	dark                              bool
	start                             time.Time
	hook, host, subclass, cover, icon uintptr
	revealed                          bool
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
	next := uiUser.NewProc("CallNextHookEx")
	cb := windows.NewCallback(func(code int32, w uintptr, m *cwpStruct) uintptr {
		if code >= 0 && m != nil && s.host == 0 && (m.message == 1 || m.message == 0x18 && m.wParam != 0) { // WM_CREATE or WM_SHOWWINDOW
			var name [32]uint16
			uiUser.NewProc("GetClassNameW").Call(m.hwnd, uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)))
			if windows.UTF16ToString(name[:]) == "webview" {
				s.attach(m.hwnd)
			}
		}
		if code >= 0 && m != nil && m.message == 0x47 { // WM_WINDOWPOSCHANGED
			s.raiseAbove(m.hwnd)
		}
		r, _, _ := next.Call(0, uintptr(code), w, uintptr(unsafe.Pointer(m)))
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
	themeCaption(hwnd, s.dark)
	s.subclass = windows.NewCallback(s.windowProc)
	ok, _, _ := startupControls.NewProc("SetWindowSubclass").Call(hwnd, s.subclass, startupTimer, 0)
	if ok == 0 {
		s.host = 0 // Retry on first show or after Embed.
		return
	}
	// The library creates a plain WS_OVERLAPPEDWINDOW. Never let host
	// background erasure paint through an already visible child.
	const styleIndex, clipChildren = ^uintptr(15), 0x02000000
	if style, _, _ := uiUser.NewProc("GetWindowLongPtrW").Call(hwnd, styleIndex); style != 0 {
		uiUser.NewProc("SetWindowLongPtrW").Call(hwnd, styleIndex, style|clipChildren)
	}
	class := windows.StringToUTF16Ptr("STATIC")
	// WS_CHILD | WS_DISABLED | WS_CLIPSIBLINGS | SS_OWNERDRAW
	// Keep an opaque, independently redirected surface over WebView2's
	// composited child. Fall back to normal owner drawing if unsupported.
	const layered = 0x80000
	create := func(ex uintptr) uintptr {
		h, _, _ := uiUser.NewProc("CreateWindowExW").Call(ex, uintptr(unsafe.Pointer(class)), 0, 0x4c00000d,
			0, 0, 0, 0, hwnd, startupTimer, 0, 0)
		return h
	}
	s.cover = create(layered)
	if s.cover != 0 {
		if ok, _, _ := uiUser.NewProc("SetLayeredWindowAttributes").Call(s.cover, 0, 255, 2); ok == 0 {
			uiUser.NewProc("DestroyWindow").Call(s.cover)
			s.cover = 0
		}
	}
	if s.cover == 0 {
		s.cover = create(0)
	}
	if s.cover == 0 {
		return
	}
	s.resize()
	uiUser.NewProc("SetTimer").Call(hwnd, startupTimer, uintptr(startupDelay/time.Millisecond), 0)
}

func (s *desktopStartup) raiseAbove(child uintptr) {
	if s.cover == 0 || child == s.cover || child == s.host {
		return
	}
	parent, _, _ := uiUser.NewProc("GetAncestor").Call(child, 1) // GA_PARENT
	if parent != s.host {
		return
	}
	if top, _, _ := uiUser.NewProc("GetTopWindow").Call(s.host); top != s.cover {
		// HWND_TOP within the host only. Never activate or promote the host.
		uiUser.NewProc("SetWindowPos").Call(s.cover, 0, 0, 0, 0, 0, 0x13)
	}
}

func (s *desktopStartup) resize() {
	if s.cover == 0 {
		return
	}
	var r [4]int32
	uiUser.NewProc("GetClientRect").Call(s.host, uintptr(unsafe.Pointer(&r)))
	uiUser.NewProc("SetWindowPos").Call(s.cover, 0, 0, 0, uintptr(r[2]), uintptr(r[3]), 0x50)
	uiUser.NewProc("UpdateWindow").Call(s.cover)
}

func (s *desktopStartup) windowProc(hwnd, msg, w, l, id, ref uintptr) uintptr {
	switch msg {
	case 0x14: // WM_ERASEBKGND, including UpdateWindow before the first child paint
		var bounds [4]int32
		uiUser.NewProc("GetClientRect").Call(hwnd, uintptr(unsafe.Pointer(&bounds)))
		s.paint(w, bounds)
		return 1
	case 0x138: // WM_CTLCOLORSTATIC: match the cover's own default erase.
		if l != 0 && l == s.cover {
			bg := startupColor(s.dark)
			startupGDI.NewProc("SetBkColor").Call(w, bg)
			startupGDI.NewProc("SetDCBrushColor").Call(w, bg)
			brush, _, _ := startupGDI.NewProc("GetStockObject").Call(18) // DC_BRUSH
			return brush
		}
	case 0x210: // WM_PARENTNOTIFY, also covers creation on another thread.
		if uint16(w) == 1 {
			s.raiseAbove(l)
		}
	case 0x47: // WM_WINDOWPOSCHANGED: the initial resize may have run hidden.
		if s.cover != 0 {
			uiUser.NewProc("UpdateWindow").Call(s.cover)
		}
	case 5: // WM_SIZE: let WebView2 resize first.
		v, _, _ := startupDefSubclassProc.Call(hwnd, msg, w, l)
		s.resize()
		return v
	case 0x113: // WM_TIMER
		if w == startupTimer && s.cover != 0 {
			if s.iconAlpha(time.Now()) < 255 {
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
		s.unhook()
		s.host, s.cover = 0, 0
		startupControls.NewProc("RemoveWindowSubclass").Call(hwnd, s.subclass, startupTimer)
	}
	v, _, _ := startupDefSubclassProc.Call(hwnd, msg, w, l)
	return v
}

func startupColor(dark bool) uintptr {
	if dark {
		return 0x181312 // COLORREF, BGR
	}
	return 0xffffff
}

func (s *desktopStartup) iconAlpha(now time.Time) uintptr {
	if s.revealed {
		return 0
	}
	return startupAlpha(now.Sub(s.start))
}

func (s *desktopStartup) paint(dc uintptr, bounds [4]int32) {
	brush, _, _ := startupGDI.NewProc("CreateSolidBrush").Call(startupColor(s.dark))
	defer startupGDI.NewProc("DeleteObject").Call(brush)
	fill := uiUser.NewProc("FillRect")
	fill.Call(dc, uintptr(unsafe.Pointer(&bounds)), brush)
	alpha := s.iconAlpha(time.Now())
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

// Keep the host erase handler until destruction. Removing it before the
// child can expose the unthemed client area during the handoff.
func (s *desktopStartup) reveal() {
	if s.revealed {
		return
	}
	s.revealed = true
	s.unhook()
	if s.host != 0 {
		uiUser.NewProc("KillTimer").Call(s.host, startupTimer)
		if cover := s.cover; cover != 0 {
			s.cover = 0 // DestroyWindow may synchronously re-enter windowProc.
			uiUser.NewProc("DestroyWindow").Call(cover)
		}
	}
	if s.icon != 0 {
		uiUser.NewProc("DestroyIcon").Call(s.icon)
		s.icon = 0
	}
}

func (s *desktopStartup) finish() {
	s.reveal()
	if s.host != 0 {
		startupControls.NewProc("RemoveWindowSubclass").Call(s.host, s.subclass, startupTimer)
		s.host = 0
	}
}
