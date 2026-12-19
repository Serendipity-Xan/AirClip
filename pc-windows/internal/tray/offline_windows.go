package tray

import (
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The shell notification API cannot style just the body or suppress history.
// Keep this one transient message entirely on the existing tray UI thread.
const offlineLifetime = 2 * time.Second

var offlineProc = syscall.NewCallback(offlineWindowProc)
var drawOfflineIcon = modUser32.NewProc("DrawIconEx")

type offlineNotice struct {
	hwnd      uintptr
	title     string
	dpi, w, h int32
	dark      bool
	until     time.Time
}

func ShowNoOnlineDevices(title string) {
	activeAppMu.RLock()
	a := activeApp
	activeAppMu.RUnlock()
	if a != nil {
		a.postUI(func() { a.showOffline(title) })
	}
}

func offlineBox(work rect, dpi int32) rect {
	gap := scale(12, dpi)
	right, bottom := max(work.Left, work.Right-gap), max(work.Top, work.Bottom-gap)
	return rect{max(work.Left, right-scale(360, dpi)), max(work.Top, bottom-scale(110, dpi)), right, bottom}
}

func (a *App) showOffline(title string) {
	n := &a.offline
	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	mon := cursorMonitor(pt)
	mi := monitorInfo{cbSize: uint32(unsafe.Sizeof(monitorInfo{}))}
	if ok, _, _ := procGetMonitorInfoW.Call(mon, uintptr(unsafe.Pointer(&mi))); ok == 0 {
		return
	}
	var dx, dy int32
	if monitorDPI.Find() == nil {
		monitorDPI.Call(mon, 0, uintptr(unsafe.Pointer(&dx)), uintptr(unsafe.Pointer(&dy)))
	}
	if dx <= 0 {
		dx = 96
	}
	box := offlineBox(mi.rcWork, dx)
	n.title, n.dark, n.dpi, n.w, n.h = title, DarkTheme("system"), dx, box.Right-box.Left, box.Bottom-box.Top
	if n.hwnd == 0 {
		name, _ := windows.UTF16PtrFromString("AirClipNoOnlineDevices")
		wc := wndClassExW{cbSize: uint32(unsafe.Sizeof(wndClassExW{})), lpfnWndProc: offlineProc, hInstance: a.hInst, lpszClassName: name}
		procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
		n.hwnd, _, _ = procCreateWindowExW.Call(wsExTopmost|wsExToolWindow|wsExNoActivate, uintptr(unsafe.Pointer(name)), 0, wsPopup, uintptr(box.Left), uintptr(box.Top), uintptr(n.w), uintptr(n.h), a.hWnd, 0, a.hInst, 0)
		if n.hwnd == 0 {
			return
		}
	}
	radius := uintptr(scale(16, dx))
	region, _, _ := procCreateRoundRectRgn.Call(0, 0, uintptr(n.w+1), uintptr(n.h+1), radius, radius)
	if region != 0 {
		if ok, _, _ := procSetWindowRgn.Call(n.hwnd, region, 0); ok == 0 {
			procDeleteObject.Call(region)
		}
	}
	n.until = time.Now().Add(offlineLifetime)
	if ok, _, _ := procSetTimer.Call(n.hwnd, 1, uintptr(offlineLifetime.Milliseconds()), 0); ok == 0 {
		procDestroyWindow.Call(n.hwnd)
		return
	}
	procSetWindowPos.Call(n.hwnd, hwndTopmost, uintptr(box.Left), uintptr(box.Top), uintptr(n.w), uintptr(n.h), swpNoActivate|swpShowWindow)
	procInvalidateRect.Call(n.hwnd, 0, 0)
}

func offlineWindowProc(hwnd uintptr, msg uint32, w, l uintptr) uintptr {
	activeAppMu.RLock()
	a := activeApp
	activeAppMu.RUnlock()
	if a != nil && a.offline.hwnd == hwnd {
		n := &a.offline
		switch msg {
		case wmDestroy:
			n.hwnd = 0
			return 0
		case wmTimer:
			// A queued timer may belong to a previous invocation.
			if remain := time.Until(n.until); remain > 0 {
				procSetTimer.Call(hwnd, 1, uintptr(max(1, remain.Milliseconds())), 0)
			} else {
				procKillTimer.Call(hwnd, 1)
				procShowWindow.Call(hwnd, swHide)
			}
			return 0
		case wmEraseBkgnd:
			return 1
		case 0x21:
			return 3 // WM_MOUSEACTIVATE, MA_NOACTIVATE
		case wmPaint:
			var ps paintStruct
			dc, _, _ := procBeginPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
			if dc != 0 {
				n.paint(dc, a.iconApp)
			}
			procEndPaint.Call(hwnd, uintptr(unsafe.Pointer(&ps)))
			return 0
		}
	}
	res, _, _ := procDefWindowProcW.Call(hwnd, uintptr(msg), w, l)
	return res
}

func (n *offlineNotice) paint(dc, icon uintptr) {
	px := func(v int32) int32 { return scale(v, n.dpi) }
	bg, edge, ink, red := rgbColor(247, 248, 250), rgbColor(218, 220, 225), rgbColor(28, 30, 34), rgbColor(190, 28, 38)
	if n.dark {
		bg, edge, ink, red = rgbColor(41, 43, 48), rgbColor(65, 67, 73), rgbColor(249, 249, 251), rgbColor(255, 106, 111)
	}
	dropRound(dc, rect{0, 0, n.w, n.h}, px(16), bg, edge)
	procSetBkMode.Call(dc, transparentBk)
	drawOfflineIcon.Call(dc, uintptr(px(18)), uintptr(px(14)), icon, uintptr(px(18)), uintptr(px(18)), 0, 0, 3)
	var fonts dropZoneOverlay
	fonts.createFonts(n.dpi, 16, 14, 13)
	defer fonts.releaseFonts()
	dropText(dc, "AirClip", rect{px(44), px(10), n.w - px(16), px(36)}, fonts.fontSub, ink, 0)
	dropText(dc, n.title, rect{px(18), px(43), n.w - px(16), px(70)}, fonts.fontTitle, ink, 0)
	dropText(dc, "无在线设备", rect{px(18), px(70), n.w - px(16), px(99)}, fonts.fontDevice, red, 0)
}
