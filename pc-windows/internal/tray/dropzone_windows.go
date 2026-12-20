//go:build windows

package tray

import (
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"airclip/pc-windows/internal/config"
)

const (
	whMouseLL = 14

	wmLButtonDown = 0x0201
	wmRButtonDown = 0x0204
	wmMButtonDown = 0x0207
	wmMButtonUp   = 0x0208
	wmMouseMove   = 0x0200
	wmPaint       = 0x000F
	wmEraseBkgnd  = 0x0014
	wmDropFiles   = 0x0233
	wmCopyData    = 0x004A
	wmCopyGlobal  = 0x0049
	wmKeyDown     = 0x0100

	vkControl = 0x11
	vkShift   = 0x10
	vkMenu    = 0x12 // Alt
	vkEscape  = 0x1B

	wsPopup            = 0x80000000
	wsExTopmost        = 0x00000008
	wsExAcceptFiles    = 0x00000010
	wsExToolWindow     = 0x00000080
	wsExLayered        = 0x00080000
	wsExNoActivate     = 0x08000000
	swHide             = 0
	lwaAlpha           = 0x00000002
	msgfltAllow        = 1
	monitorDefaultNear = 2

	swpNoActivate = 0x0010
	swpShowWindow = 0x0040
	hwndTopmost   = ^uintptr(0) // (HWND)-1

	dtCenter       = 0x00000001
	dtVCenter      = 0x00000004
	dtSingleLine   = 0x00000020
	dtEndEllipsis  = 0x00008000
	transparentBk  = 1
	psSolid        = 0
	fwNormal       = 400
	fwSemibold     = 600
	fwBold         = 700
	defaultCharset = 1
	cleartypeQual  = 5

	timerIDDropZonePeers    = 13
	timerIDDropZoneHover    = 11
	timerIDDropZoneAutoHide = 12

	dropDragThresholdPx = 12
)

var (
	modGdi32 = windows.NewLazySystemDLL("gdi32.dll")

	procSetWindowsHookExW         = modUser32.NewProc("SetWindowsHookExW")
	procUnhookWindowsHookEx       = modUser32.NewProc("UnhookWindowsHookEx")
	procCallNextHookEx            = modUser32.NewProc("CallNextHookEx")
	procGetAsyncKeyState          = modUser32.NewProc("GetAsyncKeyState")
	procShowWindow                = modUser32.NewProc("ShowWindow")
	procSetWindowPos              = modUser32.NewProc("SetWindowPos")
	procSetLayeredWindowAttrs     = modUser32.NewProc("SetLayeredWindowAttributes")
	procSetWindowRgn              = modUser32.NewProc("SetWindowRgn")
	procInvalidateRect            = modUser32.NewProc("InvalidateRect")
	procBeginPaint                = modUser32.NewProc("BeginPaint")
	procEndPaint                  = modUser32.NewProc("EndPaint")
	procFillRect                  = modUser32.NewProc("FillRect")
	procDrawTextW                 = modUser32.NewProc("DrawTextW")
	procScreenToClient            = modUser32.NewProc("ScreenToClient")
	procMonitorFromPoint          = modUser32.NewProc("MonitorFromPoint")
	procGetMonitorInfoW           = modUser32.NewProc("GetMonitorInfoW")
	procChangeWindowMessageFilter = modUser32.NewProc("ChangeWindowMessageFilterEx")

	procDragAcceptFiles = modShell32.NewProc("DragAcceptFiles")
	procDragQueryFileW  = modShell32.NewProc("DragQueryFileW")
	procDragQueryPoint  = modShell32.NewProc("DragQueryPoint")
	procDragFinish      = modShell32.NewProc("DragFinish")

	procCreateSolidBrush   = modGdi32.NewProc("CreateSolidBrush")
	procCreatePen          = modGdi32.NewProc("CreatePen")
	procSelectObject       = modGdi32.NewProc("SelectObject")
	procDeleteObject       = modGdi32.NewProc("DeleteObject")
	procRoundRect          = modGdi32.NewProc("RoundRect")
	procCreateRoundRectRgn = modGdi32.NewProc("CreateRoundRectRgn")
	procSetBkMode          = modGdi32.NewProc("SetBkMode")
	procSetTextColor       = modGdi32.NewProc("SetTextColor")
	procCreateFontW        = modGdi32.NewProc("CreateFontW")
)

type rect struct {
	Left   int32
	Top    int32
	Right  int32
	Bottom int32
}

type monitorInfo struct {
	cbSize    uint32
	rcMonitor rect
	rcWork    rect
	dwFlags   uint32
}

type msllHookStruct struct {
	pt          point
	mouseData   uint32
	flags       uint32
	time        uint32
	dwExtraInfo uintptr
}

type paintStruct struct {
	hdc         uintptr
	fErase      int32
	rcPaint     rect
	fRestore    int32
	fIncUpdate  int32
	rgbReserved [32]byte
}

type dropZoneOverlay struct {
	group         uint64
	session       uint64
	refreshing    bool
	stale         bool
	app           *App
	hWnd          uintptr
	visible       bool
	dragDriven    bool
	preview       bool
	position      config.DropPosition
	dark          bool
	accent        string
	picker        rect
	slots         []dropSlot
	sideFonts     bool
	hoverIndex    int
	lastWidth     int32
	lastHeight    int32
	geometryDirty bool
	monitor       uintptr
	dpi           int32
	fontTitle     uintptr
	fontDevice    uintptr
	fontSub       uintptr
}

// rgbColor builds a Win32 COLORREF (0x00BBGGRR).
func rgbColor(r, g, b byte) uintptr {
	return uintptr(r) | uintptr(g)<<8 | uintptr(b)<<16
}

func newDropZoneOverlay(app *App, hInst uintptr) (*dropZoneOverlay, error) {
	className, _ := windows.UTF16PtrFromString("AirClipDropZoneWindowClass")
	winTitle, _ := windows.UTF16PtrFromString("发送至 AirClip")

	wc := wndClassExW{
		cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		lpfnWndProc:   syscall.NewCallback(dropZoneWndProc),
		hInstance:     hInst,
		hIcon:         app.iconApp,
		hIconSm:       app.iconApp,
		lpszClassName: className,
	}
	// Ignore already-registered error if class exists in process.
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

	exStyle := uintptr(wsExTopmost | wsExToolWindow | wsExNoActivate | wsExLayered | wsExAcceptFiles)
	hWnd, _, err := procCreateWindowExW.Call(
		exStyle,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(winTitle)),
		wsPopup,
		0, 0, 320, 128,
		0, 0, hInst, 0,
	)
	if hWnd == 0 {
		return nil, fmt.Errorf("CreateWindowExW dropzone: %w", err)
	}

	procSetLayeredWindowAttrs.Call(hWnd, 0, 255, lwaAlpha)
	procDragAcceptFiles.Call(hWnd, 1)
	// Allow WM_DROPFILES across privilege boundaries if needed.
	procChangeWindowMessageFilter.Call(hWnd, wmDropFiles, msgfltAllow, 0)
	procChangeWindowMessageFilter.Call(hWnd, wmCopyData, msgfltAllow, 0)
	procChangeWindowMessageFilter.Call(hWnd, wmCopyGlobal, msgfltAllow, 0)

	return &dropZoneOverlay{app: app, hWnd: hWnd, hoverIndex: -1}, nil
}

// The progress panel also uses this font owner, at its original sizes.
func (dz *dropZoneOverlay) setFonts(dpi int32) {
	dz.createFonts(dpi, 20, 21, 16)
}

func (dz *dropZoneOverlay) setDropFonts(dpi int32) {
	dz.sideFonts = dropSide(dz.position)
	if dz.sideFonts {
		dz.createFonts(dpi, 14, 12, 10)
		return
	}
	dz.createFonts(dpi, 15, 12, 11)
}

func (dz *dropZoneOverlay) createFonts(dpi, title, device, sub int32) {
	dz.releaseFonts()
	dz.dpi = dpi
	fontFace, _ := windows.UTF16PtrFromString("Microsoft YaHei UI")
	makeFont := func(height int32, weight int32) uintptr {
		h, _, _ := procCreateFontW.Call(
			uintptr(height), 0, 0, 0,
			uintptr(weight),
			0, 0, 0,
			defaultCharset, 0, 0, cleartypeQual, 0,
			uintptr(unsafe.Pointer(fontFace)),
		)
		return h
	}

	dz.fontTitle = makeFont(-dz.px(title), fwBold)
	dz.fontDevice = makeFont(-dz.px(device), fwSemibold)
	dz.fontSub = makeFont(-dz.px(sub), fwNormal)
}

func (dz *dropZoneOverlay) destroy() {
	if dz == nil {
		return
	}
	if dz.hWnd != 0 {
		dz.visible = false
		procKillTimer.Call(dz.hWnd, timerIDDropZonePeers)
		procKillTimer.Call(dz.hWnd, timerIDDropZoneHover)
		procKillTimer.Call(dz.hWnd, timerIDDropZoneAutoHide)
		procDestroyWindow.Call(dz.hWnd)
		dz.hWnd = 0
	}
	dz.releaseFonts()
}

func (dz *dropZoneOverlay) releaseFonts() {
	for _, f := range []uintptr{dz.fontTitle, dz.fontDevice, dz.fontSub} {
		if f != 0 {
			procDeleteObject.Call(f)
		}
	}
	dz.fontTitle = 0
	dz.fontDevice = 0
	dz.fontSub = 0
}

func (dz *dropZoneOverlay) show(dragDriven bool) {
	if dz == nil || dz.hWnd == 0 || dz.preview {
		return
	}
	dz.showPanel(dragDriven)
}

func (dz *dropZoneOverlay) showPanel(dragDriven bool) {
	dz.syncAppearance()
	procKillTimer.Call(dz.hWnd, timerIDDropZoneAutoHide)

	var state MenuState
	if dz.app.cb.GetMenuState != nil {
		state = dz.app.cb.GetMenuState()
	}
	dz.session++
	dz.stale, dz.refreshing = false, false
	dz.group = state.GroupGeneration
	dz.slots = dz.panelSlots(state)
	var cur point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&cur)))

	dz.dragDriven = dragDriven
	dz.hoverIndex = -1
	dz.visible = true
	// Discovery may change the status of existing cards, never their identity.
	if discover := dz.app.cb.DiscoverLAN; !dz.preview && discover != nil {
		go discover()
	}

	// place uses SWP_SHOWWINDOW | SWP_NOACTIVATE. Never reveal stale
	// coordinates when the monitor disappeared during the lookup.
	dz.place(cursorMonitor(cur))
	procSetTimer.Call(dz.hWnd, timerIDDropZoneHover, 35, 0)
	procSetTimer.Call(dz.hWnd, timerIDDropZonePeers, 400, 0)
}

func (dz *dropZoneOverlay) hide() {
	if dz == nil || dz.hWnd == 0 || dz.preview {
		return
	}
	procKillTimer.Call(dz.hWnd, timerIDDropZoneHover)
	procKillTimer.Call(dz.hWnd, timerIDDropZoneAutoHide)
	procKillTimer.Call(dz.hWnd, timerIDDropZonePeers)
	dz.visible = false
	dz.dragDriven = false
	dz.hoverIndex = -1
	procShowWindow.Call(dz.hWnd, swHide)
}

func (dz *dropZoneOverlay) scheduleAutoHide(delayMs uint32) {
	if dz == nil || dz.hWnd == 0 || !dz.visible || dz.preview {
		return
	}
	procSetTimer.Call(dz.hWnd, timerIDDropZoneAutoHide, uintptr(delayMs), 0)
}

func (dz *dropZoneOverlay) updateHoverFromCursor() {
	if dz == nil || !dz.visible || dz.hWnd == 0 {
		return
	}
	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	if mon := cursorMonitor(pt); mon != 0 && (mon != dz.monitor || dz.geometryDirty) {
		dz.place(mon)
	}
	procScreenToClient.Call(dz.hWnd, uintptr(unsafe.Pointer(&pt)))
	idx := dz.hitTestSlot(pt.x, pt.y)
	if idx != dz.hoverIndex {
		dz.hoverIndex = idx
		procInvalidateRect.Call(dz.hWnd, 0, 0)
	}
}

// Do not block the mouse hook on menu construction or apply a late result to
// the next drag. The actual drop is checked again even between timer ticks.
func (dz *dropZoneOverlay) refreshPeers() {
	get := dz.app.cb.GetMenuState
	if !dz.visible || dz.refreshing || dz.stale || get == nil {
		return
	}
	dz.refreshing = true
	session := dz.session
	go func() {
		st := get()
		dz.app.postUI(func() {
			if !dz.visible || session != dz.session {
				return
			}
			dz.refreshing = false
			if dz.preview {
				dz.refreshPreview(st)
				return
			}
			if dz.refreshSlots(st) {
				dz.updateHoverFromCursor()
				procInvalidateRect.Call(dz.hWnd, 0, 0)
			}
		})
	}()
}

const pickerHit = -2

// The clipped corners of a rounded card are background, not drop targets.
func (r rect) contains(x, y, radius int32) bool {
	if x < r.Left || x >= r.Right || y < r.Top || y >= r.Bottom {
		return false
	}
	dx := max(0, radius-min(x-r.Left, r.Right-1-x))
	dy := max(0, radius-min(y-r.Top, r.Bottom-1-y))
	return dx*dx+dy*dy <= radius*radius
}

func (dz *dropZoneOverlay) hitTestSlot(x, y int32) int {
	if dz.preview || dz.stale {
		return -1
	}
	if dz.picker.contains(x, y, dz.dropRadius(dz.picker, true)) {
		return pickerHit
	}
	for i, s := range dz.slots {
		if !s.disabled && s.bounds.contains(x, y, dz.dropRadius(s.bounds, false)) {
			return i
		}
	}
	return -1
}

// Only the picker may dispatch a successful drop with an empty ID.
func (dz *dropZoneOverlay) dropTarget(x, y int32) (string, uint64, bool) {
	switch idx := dz.hitTestSlot(x, y); idx {
	case pickerHit:
		return "", 0, true
	case -1:
		return "", 0, false
	default:
		s := dz.slots[idx]
		return s.deviceID, s.version, s.deviceID != ""
	}
}

func (dz *dropZoneOverlay) handleDropFiles(hDrop uintptr) {
	defer procDragFinish.Call(hDrop)
	if dz.preview {
		return
	}

	var pt point
	client, _, _ := procDragQueryPoint.Call(hDrop, uintptr(unsafe.Pointer(&pt)))
	visible := dz.visible
	dz.hide()
	if !visible || client == 0 || dz.app.cb.OnDropFiles == nil || dz.app.cb.GetMenuState == nil {
		return
	}
	dz.refreshSlots(dz.app.cb.GetMenuState())
	targetID, version, hit := dz.dropTarget(pt.x, pt.y)
	if !hit {
		return
	}

	count, _, _ := procDragQueryFileW.Call(hDrop, 0xFFFFFFFF, 0, 0)
	n := int(count)
	if n <= 0 {
		return
	}

	paths := make([]string, 0, n)
	for i := 0; i < n; i++ {
		reqLen, _, _ := procDragQueryFileW.Call(hDrop, uintptr(i), 0, 0)
		if reqLen == 0 {
			continue
		}
		buf := make([]uint16, reqLen+1)
		procDragQueryFileW.Call(hDrop, uintptr(i), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
		if p := windows.UTF16ToString(buf); p != "" {
			paths = append(paths, p)
		}
	}

	if len(paths) == n {
		go dz.app.cb.OnDropFiles(dz.group, version, targetID, paths)
	}
}

func (dz *dropZoneOverlay) paint() {
	var ps paintStruct
	hdc, _, _ := procBeginPaint.Call(dz.hWnd, uintptr(unsafe.Pointer(&ps)))
	if hdc == 0 {
		return
	}
	defer procEndPaint.Call(dz.hWnd, uintptr(unsafe.Pointer(&ps)))

	dz.paintDropPanel(hdc)
}

func drawWinText(hdc uintptr, text string, r *rect, flags uintptr) {
	p, err := windows.UTF16FromString(text)
	if err != nil || len(p) <= 1 {
		return
	}
	procDrawTextW.Call(
		hdc,
		uintptr(unsafe.Pointer(&p[0])),
		uintptr(len(p)-1),
		uintptr(unsafe.Pointer(r)),
		flags|0x800, // DT_NOPREFIX keeps ampersands in device names literal.
	)
}

func dropZoneWndProc(hWnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	activeAppMu.RLock()
	app := activeApp
	activeAppMu.RUnlock()

	if app != nil && app.dropZone != nil && app.dropZone.hWnd == hWnd {
		dz := app.dropZone
		switch msg {
		case 0x1a, 0x31a, 0x7e, 0x2e0: // settings/theme/display/DPI change
			if dz.visible {
				dz.syncDropSettings(false)
				// Defer layout to the hover timer. DPI can change during SetWindowPos.
				dz.geometryDirty = true
				procInvalidateRect.Call(hWnd, 0, 0)
			}
		case wmEraseBkgnd:
			return 1
		case wmPaint:
			dz.paint()
			return 0
		case wmDropFiles:
			dz.handleDropFiles(wParam)
			return 0
		case wmTimer:
			if wParam == timerIDDropZonePeers {
				dz.refreshPeers()
				return 0
			}
			if wParam == timerIDDropZoneHover {
				dz.updateHoverFromCursor()
				return 0
			}
			if wParam == timerIDDropZoneAutoHide {
				dz.hide()
				return 0
			}
		case wmKeyDown:
			if wParam == vkEscape {
				dz.hide()
				return 0
			}
		case wmLButtonDown, wmRButtonDown:
			// Clicking outside or clicking manually opened overlay hides it cleanly.
			if !dz.dragDriven {
				dz.hide()
			}
			return 0
		}
	}

	ret, _, _ := procDefWindowProcW.Call(hWnd, uintptr(msg), wParam, lParam)
	return ret
}

// Low-level mouse hook (WH_MOUSE_LL) state accessed strictly on the tray UI thread.
type mouseHookState struct {
	hookHandle  uintptr
	spec        config.HotkeySpec
	btnDown     bool
	downPt      point
	dragVisible bool
}

func isVKDown(vk uintptr) bool {
	r, _, _ := procGetAsyncKeyState.Call(vk)
	return (uint16(r) & 0x8000) != 0
}

func modifiersMatch(spec config.HotkeySpec) bool {
	if isVKDown(vkControl) != spec.Ctrl || isVKDown(vkShift) != spec.Shift || isVKDown(vkMenu) != spec.Alt {
		return false
	}
	return true
}

func absInt32(v int32) int32 {
	if v < 0 {
		return -v
	}
	return v
}

var lowLevelMouseProcCallback = syscall.NewCallback(lowLevelMouseProc)

func lowLevelMouseProc(nCode int32, wParam, lParam uintptr) uintptr {
	if nCode >= 0 && lParam != 0 {
		activeAppMu.RLock()
		app := activeApp
		activeAppMu.RUnlock()

		if app != nil && app.mouseHook.hookHandle != 0 {
			st := &app.mouseHook
			spec := st.spec
			info := (*msllHookStruct)(*(*unsafe.Pointer)(unsafe.Pointer(&lParam)))

			switch spec.MouseButton {
			case config.MouseTriggerLeft:
				switch uint32(wParam) {
				case wmLButtonDown:
					st.btnDown = true
					st.downPt = info.pt
					st.dragVisible = false
				case wmMouseMove:
					if st.btnDown && !st.dragVisible && modifiersMatch(spec) {
						dx := absInt32(info.pt.x - st.downPt.x)
						dy := absInt32(info.pt.y - st.downPt.y)
						if dx >= dropDragThresholdPx || dy >= dropDragThresholdPx {
							st.dragVisible = true
							procPostMessageW.Call(app.hWnd, wmShowDropZone, 1, 0)
						}
					}
				case wmLButtonUp:
					if st.dragVisible {
						st.dragVisible = false
						procPostMessageW.Call(app.hWnd, wmHideDropZoneDelayed, 0, 0)
					}
					st.btnDown = false
				}

			case config.MouseTriggerRight:
				switch uint32(wParam) {
				case wmRButtonDown:
					st.btnDown = true
					st.downPt = info.pt
					st.dragVisible = false
				case wmMouseMove:
					if st.btnDown && !st.dragVisible && modifiersMatch(spec) {
						dx := absInt32(info.pt.x - st.downPt.x)
						dy := absInt32(info.pt.y - st.downPt.y)
						if dx >= dropDragThresholdPx || dy >= dropDragThresholdPx {
							st.dragVisible = true
							procPostMessageW.Call(app.hWnd, wmShowDropZone, 1, 0)
						}
					}
				case wmRButtonUp:
					if st.dragVisible {
						st.dragVisible = false
						procPostMessageW.Call(app.hWnd, wmHideDropZoneDelayed, 0, 0)
					}
					st.btnDown = false
				}

			case config.MouseTriggerMiddle:
				if uint32(wParam) == wmMButtonDown && modifiersMatch(spec) {
					procPostMessageW.Call(app.hWnd, wmQuickSendHotkey, 0, 0)
				}
			}
		}
	}

	ret, _, _ := procCallNextHookEx.Call(0, uintptr(nCode), wParam, lParam)
	return ret
}
