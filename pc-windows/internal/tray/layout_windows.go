package tray

import (
	"cmp"
	"slices"
	"strings"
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

// H: one wide online default above the other cards, or an equal grid.
// Client-pixel bounds are shared by paint and hit testing. Only a change of
// monitor may resize them during the drag, never a name or presence change.
func dropLayout(work rect, dpi int32, slots []dropSlot) (box, picker rect) {
	return dropLayoutAt(work, dpi, slots, config.DropPosition{})
}

func dropSide(pos config.DropPosition) bool {
	return pos.Valid() && (pos.Edge == "left" || pos.Edge == "right")
}

// The paint and hit paths use the same rounded regions, including on a
// monitor too short to fit four full-height side cards.
func (dz *dropZoneOverlay) dropRadius(r rect, button bool) int32 {
	radius := int32(8)
	if dropSide(dz.position) {
		radius = 11
		if button {
			radius = 9
		}
	}
	// contains measures from the last included pixel on the far edges.
	return max(0, min(dz.px(radius), (r.Right-r.Left-1)/2, (r.Bottom-r.Top-1)/2))
}

func (dz *dropZoneOverlay) panelDiameter() int32 {
	if dropSide(dz.position) {
		return dz.px(32)
	}
	return dz.px(26)
}

func dropSideLayout(work rect, dpi int32, slots []dropSlot, pos config.DropPosition) (box, picker rect) {
	px := func(v int32) int32 { return scale(v, dpi) }
	width := min(work.Right-work.Left, px(132))
	n := int32(len(slots))
	// Scale the full stack once so fractional DPI doesn't accumulate drift.
	height := min(work.Bottom-work.Top, px(47+101*n))
	if n == 0 {
		height = min(work.Bottom-work.Top, px(76)) // non-interactive empty hint
	}
	pad := min(px(6), width/4, height/8)
	bottom := height - pad
	picker = rect{pad, max(pad, bottom-px(34)), width - pad, bottom}
	for i := range slots {
		span := max(0, picker.Top-pad-px(1)) // 96 DIP cards, 5 DIP gaps and a 6 DIP footer gap
		top := pad + int32(i)*span/n
		end := pad + int32(i+1)*span/n
		gap := min(px(5), (end-top)/3)
		slots[i].bounds = rect{pad, top, width - pad, end - gap}
	}
	return positionDrop(work, width, height, dpi, pos), picker
}

func dropLayoutAt(work rect, dpi int32, slots []dropSlot, pos config.DropPosition) (box, picker rect) {
	if dropSide(pos) {
		return dropSideLayout(work, dpi, slots, pos)
	}
	px := func(v int32) int32 { return scale(v, dpi) }
	w, h := work.Right-work.Left, work.Bottom-work.Top
	width := min(w, px(248))
	pad, gap, footer := px(7), px(5), px(28)
	left, right := pad, width-pad
	y := pad
	n := len(slots)
	if n == 0 {
		left = width/2 + gap
	} else {
		wide := n == 1 || slots[0].primary
		rows := int32(1)
		if (wide && n > 1) || n == 4 {
			rows = 2
		}
		cardH := min(px(62), (h-2*pad-footer-(rows-1)*gap-px(8))/rows)
		if wide {
			slots[0].bounds = rect{pad, y, right, y + cardH}
			slots = slots[1:]
			y += cardH
			if len(slots) > 0 {
				y += gap
			}
		}
		if len(slots) > 0 {
			cols := int32(len(slots))
			if cols == 4 {
				cols = 2
			}
			cardW := (right - pad - (cols-1)*gap) / cols
			start := (width - cols*cardW - (cols-1)*gap) / 2
			for i := range slots {
				x := start + int32(i)%cols*(cardW+gap)
				top := y + int32(i)/cols*(cardH+gap)
				slots[i].bounds = rect{x, top, x + cardW, top + cardH}
			}
			y = slots[len(slots)-1].bounds.Bottom
		}
		y += px(8)
	}
	picker = rect{left, y, right, y + footer}
	height := picker.Bottom + pad
	return positionDrop(work, width, height, dpi, pos), picker
}

// Retain the original 24 DIP edge inset, clamped independently of the
// travel axis. Work coordinates can be negative on secondary monitors.
func positionDrop(work rect, width, height, dpi int32, pos config.DropPosition) rect {
	if !pos.Valid() {
		pos = config.DropPosition{Edge: "top", Percent: 50}
	}
	w, h := work.Right-work.Left, work.Bottom-work.Top
	width, height = min(w, width), min(h, height)
	dx, dy := w-width, h-height
	inset := scale(24, dpi)
	travel := func(space int32) int32 { return int32(int64(space) * int64(pos.Percent) / 100) }
	x, y := travel(dx), min(inset, dy)
	switch pos.Edge {
	case "bottom":
		y = dy - min(inset, dy)
	case "left":
		x, y = min(inset, dx), travel(dy)
	case "right":
		x, y = dx-min(inset, dx), travel(dy)
	}
	x, y = x+work.Left, y+work.Top
	return rect{x, y, x + width, y + height}
}

func (dz *dropZoneOverlay) place(mon uintptr) {
	mi := monitorInfo{cbSize: uint32(unsafe.Sizeof(monitorInfo{}))}
	if ok, _, _ := procGetMonitorInfoW.Call(mon, uintptr(unsafe.Pointer(&mi))); ok == 0 {
		dz.geometryDirty = true
		return // the monitor disappeared; retry with the next cursor sample
	}
	dz.monitor, dz.geometryDirty = mon, false
	var x, y int32
	if monitorDPI.Find() == nil {
		monitorDPI.Call(mon, 0, uintptr(unsafe.Pointer(&x)), uintptr(unsafe.Pointer(&y)))
	}
	if x <= 0 {
		x = 96
	}
	if x != dz.dpi || dz.sideFonts != dropSide(dz.position) {
		dz.setDropFonts(x)
	}
	box, picker := dropLayoutAt(mi.rcWork, x, dz.slots, dz.position)
	dz.picker = picker
	dz.lastWidth, dz.lastHeight = box.Right-box.Left, box.Bottom-box.Top
	radius := uintptr(dz.panelDiameter())
	rgn, _, _ := procCreateRoundRectRgn.Call(0, 0, uintptr(dz.lastWidth+1), uintptr(dz.lastHeight+1), radius, radius)
	if rgn != 0 {
		if ok, _, _ := procSetWindowRgn.Call(dz.hWnd, rgn, 0); ok == 0 {
			procDeleteObject.Call(rgn)
		}
	}
	procSetWindowPos.Call(dz.hWnd, hwndTopmost, uintptr(box.Left), uintptr(box.Top), uintptr(dz.lastWidth), uintptr(dz.lastHeight), swpNoActivate|swpShowWindow)
	procInvalidateRect.Call(dz.hWnd, 0, 1)
}

type dropSlot struct {
	deviceID                 string
	version                  uint64
	number                   int
	name, platform, subtitle string
	primary                  bool
	offline, disabled        bool
	bounds                   rect
}

func (t TargetOption) dropOnline() bool {
	return t.LANFound && t.Allowed&config.Local != 0 || t.Online && t.Allowed&(config.Direct|config.Relay) != 0
}

func dropSlots(st MenuState) []dropSlot {
	var slots []dropSlot
	for i, t := range st.Targets {
		if strings.TrimSpace(t.DeviceID) == "" || !t.dropOnline() {
			continue
		}
		number := t.Number
		if number <= 0 {
			number = i + 1
		}
		slots = append(slots, dropSlot{
			deviceID: t.DeviceID, version: t.PeerVersion, number: number,
			name: t.Name, platform: t.Platform, primary: t.DeviceID == st.DefaultID,
		})
	}
	slices.SortStableFunc(slots, func(a, b dropSlot) int {
		if a.primary != b.primary {
			if a.primary {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.number, b.number)
	})
	return slots[:min(len(slots), 4)]
}

// Targets includes known offline peers. Disappearance (hidden/removed), a
// changed identity or lost permission permanently invalidates this old card.
func (dz *dropZoneOverlay) refreshSlots(st MenuState) bool {
	changed := st.GroupGeneration != dz.group && !dz.stale
	dz.stale = dz.stale || changed
	for i := range dz.slots {
		s := &dz.slots[i]
		if s.disabled {
			continue
		}
		var peer TargetOption
		for _, t := range st.Targets {
			if t.DeviceID == s.deviceID && t.PeerVersion == s.version {
				peer = t
				break
			}
		}
		s.disabled = dz.stale || peer.Allowed == 0
		offline := !s.disabled && !peer.dropOnline()
		changed = changed || s.disabled || s.offline != offline
		s.offline = offline
	}
	return changed
}
