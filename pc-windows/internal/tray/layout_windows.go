package tray

import (
	"unsafe"

	"airclip/pc-windows/internal/config"
	"golang.org/x/sys/windows"
)

var (
	setProcessDPI = modUser32.NewProc("SetProcessDpiAwarenessContext")
	monitorDPI    = windows.NewLazySystemDLL("shcore.dll").NewProc("GetDpiForMonitor")
	getDropDC     = modUser32.NewProc("GetDC")
	releaseDropDC = modUser32.NewProc("ReleaseDC")
)

func enableMonitorDPI() {
	if setProcessDPI.Find() == nil {
		setProcessDPI.Call(^uintptr(3))
	} // PER_MONITOR_AWARE_V2
}

func cursorMonitor(pt point) uintptr {
	packed := uintptr(uint32(pt.x)) | uintptr(uint32(pt.y))<<32
	h, _, _ := procMonitorFromPoint.Call(packed, monitorDefaultNear)
	return h
}

func scale(v, dpi int32) int32               { return (v*dpi + 48) / 96 }
func (dz *dropZoneOverlay) px(v int32) int32 { return scale(v, dz.dpi) }

// Work in client pixels, including hit testing. Wrap before squeezing cards.
func dropLayout(work rect, dpi, width int32, slots []dropSlot) rect {
	px := func(v int32) int32 { return scale(v, dpi) }
	n := int32(len(slots))
	w, h := work.Right-work.Left, work.Bottom-work.Top
	pad, gap, header := px(20), px(14), px(54)
	cardW := max(px(280), min(width+px(44), px(480)))
	if n == 1 {
		cardW = max(cardW, px(360))
	}
	cols := min(n, max(1, (w-pad*2+gap)/(cardW+gap)))
	if cols < n && n == 4 && cols == 3 {
		cols = 2
	}
	// Prefer two columns on short landscape screens.
	if n > 2 && cols == 1 && h < header+pad+n*px(104)+(n-1)*gap && w >= px(420) {
		cols = 2
	}
	rows := (n + cols - 1) / cols
	cardW = min(cardW, (w-2*pad-(cols-1)*gap)/cols)
	cardH := min(px(104), (h-header-pad-(rows-1)*gap)/rows)
	totalW := 2*pad + cols*cardW + (cols-1)*gap
	totalH := header + pad + rows*cardH + (rows-1)*gap
	for i := range slots {
		row, col := int32(i)/cols, int32(i)%cols
		left := pad + col*(cardW+gap)
		top := header + row*(cardH+gap)
		slots[i].bounds = rect{left, top, left + cardW, top + cardH}
	}
	x := work.Left + (w-totalW)/2
	y := work.Top + min(px(24), h-totalH)
	return rect{x, y, x + totalW, y + totalH}
}

func (dz *dropZoneOverlay) place(mon uintptr) {
	dz.monitor = mon
	mi := monitorInfo{cbSize: uint32(unsafe.Sizeof(monitorInfo{}))}
	if ok, _, _ := procGetMonitorInfoW.Call(mon, uintptr(unsafe.Pointer(&mi))); ok == 0 {
		mi.rcWork = rect{0, 0, 1920, 1080}
	}
	var x, y int32
	if monitorDPI.Find() == nil {
		monitorDPI.Call(mon, 0, uintptr(unsafe.Pointer(&x)), uintptr(unsafe.Pointer(&y)))
	}
	if x <= 0 {
		x = 96
	}
	if x != dz.dpi {
		dz.setFonts(x)
	}
	var width int32
	if dc, _, _ := getDropDC.Call(dz.hWnd); dc != 0 {
		old, _, _ := procSelectObject.Call(dc, dz.fontDevice)
		for _, s := range dz.slots {
			var r rect
			drawWinText(dc, s.name, &r, dtSingleLine|0x400) // DT_CALCRECT
			width = max(width, r.Right-r.Left)
		}
		procSelectObject.Call(dc, old)
		releaseDropDC.Call(dz.hWnd, dc)
	}
	box := dropLayout(mi.rcWork, x, width, dz.slots)
	dz.lastWidth, dz.lastHeight = box.Right-box.Left, box.Bottom-box.Top
	radius := uintptr(dz.px(26))
	rgn, _, _ := procCreateRoundRectRgn.Call(0, 0, uintptr(dz.lastWidth+1), uintptr(dz.lastHeight+1), radius, radius)
	if rgn != 0 {
		if ok, _, _ := procSetWindowRgn.Call(dz.hWnd, rgn, 0); ok == 0 {
			procDeleteObject.Call(rgn)
		}
	}
	procSetWindowPos.Call(dz.hWnd, hwndTopmost, uintptr(box.Left), uintptr(box.Top), uintptr(dz.lastWidth), uintptr(dz.lastHeight), swpNoActivate|swpShowWindow)
	procInvalidateRect.Call(dz.hWnd, 0, 1)
}

func (t TargetOption) dropSlot() dropSlot {
	return dropSlot{
		deviceID: t.DeviceID, name: t.Name, allowed: t.Allowed,
		online: t.Online && t.Allowed&(config.Direct|config.Relay) != 0,
		lanFound: t.LANFound && t.Allowed&config.Local != 0,
	}
}

func dropSlots(st MenuState) []dropSlot {
	var slots []dropSlot
	for _, t := range st.Targets {
		s := t.dropSlot()
		if !s.lanFound && !s.online {
			continue
		}
		slots = append(slots, s)
		if len(slots) == 4 {
			break
		}
	}
	if len(slots) > 0 {
		return slots
	}
	// No live targets. Never offer multiple stale identities as equivalent phones.
	if st.DefaultID != "" {
		for _, t := range st.Targets {
			if t.DeviceID == st.DefaultID {
				return []dropSlot{t.dropSlot()}
			}
		}
		return []dropSlot{{deviceID: st.DefaultID, name: "指定设备", allowed: st.DefaultAllowed}}
	}
	fallback := dropSlot{name: "自动选择设备", allowed: st.DefaultAllowed}
	if len(st.Targets) == 1 {
		fallback.allowed = st.Targets[0].Allowed
		if fallback.allowed&config.Relay != 0 {
			fallback.fallback = st.Targets[0].Name
		}
	}
	return []dropSlot{fallback}
}

func (s dropSlot) subtitle() string {
	if s.allowed == 0 {
		return "暂无可用通道"
	}
	lanOnly := s.allowed == config.Local
	if s.deviceID == "" {
		if lanOnly {
			return "仅局域网 · 请打开手机 AirClip"
		}
		if s.fallback != "" {
			return "未发现时可暂存至 " + s.fallback
		}
		return "松手时重新发现 · 优先局域网"
	}
	status := "离线 · 可公网暂存"
	switch {
	case s.lanFound:
		status = "局域网已发现"
	case lanOnly:
		status = "等待局域网发现"
	case s.online:
		status = "公网在线"
	case s.allowed&config.Relay == 0:
		status = "等待设备上线"
	}
	return status
}
