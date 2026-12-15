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
	swShowNoActivate   = 4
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

type dropSlot struct {
	deviceID string
	name     string
	online   bool
	lanFound bool
	allowed int
	fallback string
	bounds   rect
}

type dropZoneOverlay struct {
	app        *App
	hWnd       uintptr
	visible    bool
	dragDriven bool
	generation uint64
	slots      []dropSlot
	hoverIndex int
	lastWidth  int32
	lastHeight int32
	monitor    uintptr
	dpi        int32
	fontTitle  uintptr
	fontDevice uintptr
	fontSub    uintptr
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

	procSetLayeredWindowAttrs.Call(hWnd, 0, 240, lwaAlpha)
	procDragAcceptFiles.Call(hWnd, 1)
	// Allow WM_DROPFILES across privilege boundaries if needed.
	procChangeWindowMessageFilter.Call(hWnd, wmDropFiles, msgfltAllow, 0)
	procChangeWindowMessageFilter.Call(hWnd, wmCopyData, msgfltAllow, 0)
	procChangeWindowMessageFilter.Call(hWnd, wmCopyGlobal, msgfltAllow, 0)

	return &dropZoneOverlay{app: app, hWnd: hWnd, hoverIndex: -1}, nil
}

func (dz *dropZoneOverlay) setFonts(dpi int32) {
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

	dz.fontTitle = makeFont(-dz.px(20), fwBold)
	dz.fontDevice = makeFont(-dz.px(21), fwSemibold)
	dz.fontSub = makeFont(-dz.px(16), fwNormal)
}

func (dz *dropZoneOverlay) destroy() {
	if dz == nil {
		return
	}
	if dz.hWnd != 0 {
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
	if dz == nil || dz.hWnd == 0 {
		return
	}
	procKillTimer.Call(dz.hWnd, timerIDDropZoneAutoHide)

	var state MenuState
	if dz.app.cb.GetMenuState != nil {
		state = dz.app.cb.GetMenuState()
	}
	dz.slots = dropSlots(state)
	var cur point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&cur)))

	dz.dragDriven = dragDriven
	dz.hoverIndex = -1
	dz.visible = true
	dz.generation++
	if discover := dz.app.cb.DiscoverLAN; discover != nil {
		generation := dz.generation
		go func() {
			discover()
			dz.app.postUI(func() {
				if !dz.visible || dz.generation != generation {
					return
				}
				if dz.app.cb.GetMenuState == nil {
					return
				}
				dz.refreshSlots(dz.app.cb.GetMenuState())
				procInvalidateRect.Call(dz.hWnd, 0, 0)
			})
		}()
	}

	dz.place(cursorMonitor(cur))
	procShowWindow.Call(dz.hWnd, swShowNoActivate)
	procInvalidateRect.Call(dz.hWnd, 0, 1)
	procSetTimer.Call(dz.hWnd, timerIDDropZoneHover, 35, 0)
}

// Never reassign an existing card during a drag, even if discovery changes ordering.
func (dz *dropZoneOverlay) refreshSlots(st MenuState) {
	for i := range dz.slots {
		s := &dz.slots[i]
		for _, t := range st.Targets {
			next := t.dropSlot()
			if t.DeviceID == s.deviceID || (s.deviceID == "" && next.lanFound && (st.DefaultID == "" || st.DefaultID == t.DeviceID)) {
				next.bounds = s.bounds
				*s = next
				break
			}
		}
	}
}

func (dz *dropZoneOverlay) hide() {
	if dz == nil || dz.hWnd == 0 {
		return
	}
	procKillTimer.Call(dz.hWnd, timerIDDropZoneHover)
	procKillTimer.Call(dz.hWnd, timerIDDropZoneAutoHide)
	dz.visible = false
	dz.dragDriven = false
	dz.hoverIndex = -1
	procShowWindow.Call(dz.hWnd, swHide)
}

func (dz *dropZoneOverlay) scheduleAutoHide(delayMs uint32) {
	if dz == nil || dz.hWnd == 0 || !dz.visible {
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
	if mon := cursorMonitor(pt); dz.dragDriven && mon != 0 && mon != dz.monitor {
		dz.place(mon)
	}
	procScreenToClient.Call(dz.hWnd, uintptr(unsafe.Pointer(&pt)))
	idx := dz.hitTestSlot(pt.x, pt.y)
	if idx != dz.hoverIndex {
		dz.hoverIndex = idx
		procInvalidateRect.Call(dz.hWnd, 0, 0)
	}
}

func (dz *dropZoneOverlay) hitTestSlot(x, y int32) int {
	for i, s := range dz.slots {
		if x >= s.bounds.Left && x < s.bounds.Right && y >= s.bounds.Top && y < s.bounds.Bottom {
			return i
		}
	}
	return -1
}

func (dz *dropZoneOverlay) handleDropFiles(hDrop uintptr) {
	defer procDragFinish.Call(hDrop)

	var pt point
	procDragQueryPoint.Call(hDrop, uintptr(unsafe.Pointer(&pt)))

	count, _, _ := procDragQueryFileW.Call(hDrop, 0xFFFFFFFF, 0, 0)
	n := int(count)
	if n <= 0 {
		dz.hide()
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

	// Gaps and the header must never silently send to a different default.
	slotIdx := dz.hitTestSlot(pt.x, pt.y)
	dz.hide()
	if slotIdx < 0 {
		return
	}
	targetID := dz.slots[slotIdx].deviceID

	if len(paths) > 0 && dz.app.cb.OnDropFiles != nil {
		go dz.app.cb.OnDropFiles(targetID, paths)
	}
}

func (dz *dropZoneOverlay) paint() {
	var ps paintStruct
	hdc, _, _ := procBeginPaint.Call(dz.hWnd, uintptr(unsafe.Pointer(&ps)))
	if hdc == 0 {
		return
	}
	defer procEndPaint.Call(dz.hWnd, uintptr(unsafe.Pointer(&ps)))

	// Background (#0F172A) + subtle outer border (#334155)
	bgBrush, _, _ := procCreateSolidBrush.Call(rgbColor(15, 23, 42))
	borderPen, _, _ := procCreatePen.Call(psSolid, uintptr(dz.px(2)), rgbColor(79, 70, 229))
	oldBrush, _, _ := procSelectObject.Call(hdc, bgBrush)
	oldPen, _, _ := procSelectObject.Call(hdc, borderPen)
	procRoundRect.Call(hdc, 0, 0, uintptr(dz.lastWidth), uintptr(dz.lastHeight), uintptr(dz.px(26)), uintptr(dz.px(26)))
	procSelectObject.Call(hdc, oldBrush)
	procSelectObject.Call(hdc, oldPen)
	procDeleteObject.Call(bgBrush)
	procDeleteObject.Call(borderPen)

	procSetBkMode.Call(hdc, transparentBk)

	// Header title: "发送至 AirClip"
	titleText := "AirClip · 拖到设备上松手发送"
	if len(dz.slots) == 1 && dz.slots[0].allowed == config.Local {
		titleText = "AirClip · 仅局域网发送"
	}
	oldFont, _, _ := procSelectObject.Call(hdc, dz.fontTitle)
	procSetTextColor.Call(hdc, rgbColor(248, 250, 252))
	titleRect := rect{Left: dz.px(12), Right: dz.lastWidth - dz.px(12), Bottom: dz.px(54)}
	drawWinText(hdc, titleText, &titleRect, dtCenter|dtVCenter|dtSingleLine|dtEndEllipsis)
	procSelectObject.Call(hdc, oldFont)

	// Device drop target cards
	for i, s := range dz.slots {
		hovered := i == dz.hoverIndex
		var fill, stroke, textCol, subCol uintptr
		if hovered {
			fill = rgbColor(55, 48, 163)     // Indigo 800
			stroke = rgbColor(129, 140, 248) // Indigo 400
			textCol = rgbColor(255, 255, 255)
			subCol = rgbColor(224, 231, 255)
		} else {
			fill = rgbColor(30, 41, 59)   // Slate 800
			stroke = rgbColor(51, 65, 85) // Slate 700
			textCol = rgbColor(241, 245, 249)
			subCol = rgbColor(148, 163, 184)
		}

		cb, _, _ := procCreateSolidBrush.Call(fill)
		cp, _, _ := procCreatePen.Call(psSolid, uintptr(dz.px(2)), stroke)
		ob, _, _ := procSelectObject.Call(hdc, cb)
		op, _, _ := procSelectObject.Call(hdc, cp)
		procRoundRect.Call(hdc, uintptr(s.bounds.Left), uintptr(s.bounds.Top), uintptr(s.bounds.Right), uintptr(s.bounds.Bottom), uintptr(dz.px(18)), uintptr(dz.px(18)))
		procSelectObject.Call(hdc, ob)
		procSelectObject.Call(hdc, op)
		procDeleteObject.Call(cb)
		procDeleteObject.Call(cp)

		// Device name
		of1, _, _ := procSelectObject.Call(hdc, dz.fontDevice)
		procSetTextColor.Call(hdc, textCol)
		mid := (s.bounds.Top + s.bounds.Bottom) / 2
		nameRect := rect{Left: s.bounds.Left + dz.px(12), Top: s.bounds.Top + dz.px(6), Right: s.bounds.Right - dz.px(12), Bottom: mid + dz.px(4)}
		drawWinText(hdc, s.name, &nameRect, dtCenter|dtVCenter|dtSingleLine|dtEndEllipsis)
		procSelectObject.Call(hdc, of1)

		// Subtitle
		sub := s.subtitle()
		if s.lanFound && !hovered {
			subCol = rgbColor(110, 231, 183)
		}
		of2, _, _ := procSelectObject.Call(hdc, dz.fontSub)
		procSetTextColor.Call(hdc, subCol)
		subRect := rect{Left: nameRect.Left, Top: mid, Right: nameRect.Right, Bottom: s.bounds.Bottom - dz.px(9)}
		drawWinText(hdc, sub, &subRect, dtCenter|dtVCenter|dtSingleLine|dtEndEllipsis)
		procSelectObject.Call(hdc, of2)
	}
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
		case wmEraseBkgnd:
			return 1
		case wmPaint:
			dz.paint()
			return 0
		case wmDropFiles:
			dz.handleDropFiles(wParam)
			return 0
		case wmTimer:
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
