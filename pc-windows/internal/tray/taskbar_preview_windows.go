package tray

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	wmDwmSendIconicThumbnail = 0x0323
	dwmForceIconic           = 7  // DWMWA_FORCE_ICONIC_REPRESENTATION
	dwmHasIconicBitmap       = 10 // DWMWA_HAS_ICONIC_BITMAP
	dwmDisallowPeek          = 11 // DWMWA_DISALLOW_PEEK
)

var (
	taskbarDWM      = windows.NewLazySystemDLL("dwmapi.dll")
	setDWMAttribute = taskbarDWM.NewProc("DwmSetWindowAttribute")
	invalidateDWM   = taskbarDWM.NewProc("DwmInvalidateIconicBitmaps")
	setDWMThumbnail = taskbarDWM.NewProc("DwmSetIconicThumbnail")
	getIconInfo     = modUser32.NewProc("GetIconInfo")
	monitorOfWindow = modUser32.NewProc("MonitorFromWindow")
)

// Never let Peek restore the auxiliary panel over the desktop. Only the
// minimized transfer proxy uses an iconic thumbnail. The desktop window and
// an explicitly opened legacy panel retain their normal shell behavior.
func (p *progressPanel) isProxy() bool {
	return !p.opened && p.app.cb.OnTransfers != nil
}

// On systems with one taskbar per monitor, anchor the button to the main
// window (including its restore monitor), or to the pointer for a cold start.
// This runs before the first show, never while hovering or updating progress.
func (p *progressPanel) positionProxy() {
	var mon uintptr
	if p.button.valid() {
		mon, _, _ = monitorOfWindow.Call(p.button.desktop, monitorDefaultNear)
	}
	if mon == 0 {
		var cur point
		procGetCursorPos.Call(uintptr(unsafe.Pointer(&cur)))
		mon = cursorMonitor(cur)
	}
	mi := monitorInfo{cbSize: uint32(unsafe.Sizeof(monitorInfo{}))}
	if ok, _, _ := procGetMonitorInfoW.Call(mon, uintptr(unsafe.Pointer(&mi))); ok != 0 {
		procSetWindowPos.Call(p.handle, 0, uintptr(mi.rcWork.Left), uintptr(mi.rcWork.Top), 1, 1, swpNoActivate|0x4) // SWP_NOZORDER
	}
}

func (p *progressPanel) configurePreview() {
	if setDWMAttribute.Find() != nil {
		return
	}
	var enabled uint32
	if p.isProxy() {
		enabled = 1
	}
	for _, attr := range []uintptr{dwmDisallowPeek, dwmHasIconicBitmap, dwmForceIconic} {
		setDWMAttribute.Call(p.handle, attr, uintptr(unsafe.Pointer(&enabled)), unsafe.Sizeof(enabled))
	}
	p.invalidatePreview()
}

func (p *progressPanel) invalidatePreview() {
	if p.isProxy() && invalidateDWM.Find() == nil {
		invalidateDWM.Call(p.handle)
	}
}

// Reuse the existing 32-bit progress icon. No window capture or transfer
// metadata is needed. GetIconInfo returns private copies of BOTH bitmaps.
func (p *progressPanel) sendThumbnail(size uintptr) bool {
	if !p.isProxy() || p.icon == 0 || uint16(size>>16) < 32 || uint16(size) < 32 || setDWMThumbnail.Find() != nil {
		return false
	}
	return withRingBitmap(p.icon, func(bitmap uintptr) bool {
		hr, _, _ := setDWMThumbnail.Call(p.handle, bitmap, 0)
		return int32(hr) >= 0
	})
}

func withRingBitmap(icon uintptr, use func(uintptr) bool) bool {
	var info struct {
		icon, x, y  uint32
		mask, color uintptr
	}
	if ok, _, _ := getIconInfo.Call(icon, uintptr(unsafe.Pointer(&info))); ok == 0 {
		return false
	}
	if info.mask != 0 {
		defer procDeleteObject.Call(info.mask)
	}
	if info.color == 0 {
		return false
	}
	defer procDeleteObject.Call(info.color)
	return use(info.color)
}
