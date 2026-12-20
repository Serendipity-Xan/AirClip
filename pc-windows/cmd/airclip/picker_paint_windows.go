package main

import (
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Design coordinates are relative to the 436-wide panel. The native dialog
// manager scales the template using the actual dialog font on this display.
func (v *pickerView) px(n int32) int32 { return (n*v.width + 218) / 436 }

func (v *pickerView) setup() {
	var client pickerRect
	pickerUser.NewProc("GetClientRect").Call(v.hwnd, uintptr(unsafe.Pointer(&client)))
	v.width, v.height = client.right, client.bottom
	d := uintptr(v.px(32))
	rgn, _, _ := pickerGDI.NewProc("CreateRoundRectRgn").Call(0, 0, uintptr(v.width+1), uintptr(v.height+1), d, d)
	if rgn != 0 {
		if ok, _, _ := pickerUser.NewProc("SetWindowRgn").Call(v.hwnd, rgn, 0); ok == 0 {
			pickerGDI.NewProc("DeleteObject").Call(rgn)
		}
	}
	v.createFonts()
	if v.panel.allowDefault {
		// Keep native checkbox semantics, including Space and accessibility.
		// Classic rendering honors the foreground from WM_CTLCOLORBTN.
		check, _, _ := pickerUser.NewProc("GetDlgItem").Call(v.hwnd, pickerRadioID)
		var empty uint16
		windows.NewLazySystemDLL("uxtheme.dll").NewProc("SetWindowTheme").Call(check, uintptr(unsafe.Pointer(&empty)), uintptr(unsafe.Pointer(&empty)))
		pickerSend.Call(check, 0x30, v.small, 0) // WM_SETFONT
		pickerSend.Call(check, 0xf1, 0, 0)       // BM_SETCHECK, always start unchecked
	}
}

func (v *pickerView) createFonts() {
	font := func(height int32, weight uintptr) uintptr {
		face, _ := windows.UTF16PtrFromString("Microsoft YaHei UI")
		h, _, _ := pickerGDI.NewProc("CreateFontW").Call(uintptr(-v.px(height)), 0, 0, 0, weight, 0, 0, 0, 1, 0, 0, 5, 0, uintptr(unsafe.Pointer(face)))
		return h
	}
	v.title, v.name, v.small = font(19, 700), font(15, 600), font(13, 400)
}

func (v *pickerView) hoverRow(list uintptr, index int) {
	if v.hover == index {
		return
	}
	if v.hover < 0 {
		track := struct {
			size, flags uint32
			window      uintptr
			time        uint32
		}{flags: 2, window: list} // TME_LEAVE
		track.size = uint32(unsafe.Sizeof(track))
		pickerUser.NewProc("TrackMouseEvent").Call(uintptr(unsafe.Pointer(&track)))
	}
	v.hover = index
	pickerUser.NewProc("InvalidateRect").Call(list, 0, 0)
}

var (
	pickerBrushColor = pickerGDI.NewProc("SetDCBrushColor")
	pickerPenColor   = pickerGDI.NewProc("SetDCPenColor")
	pickerRoundRect  = pickerGDI.NewProc("RoundRect")
	pickerTextColor  = pickerGDI.NewProc("SetTextColor")
	pickerDrawText   = pickerUser.NewProc("DrawTextW")
	pickerSelect     = pickerGDI.NewProc("SelectObject")
)

type pickerCanvas uintptr

func (dc pickerCanvas) begin() func() {
	h := uintptr(dc)
	saved, _, _ := pickerGDI.NewProc("SaveDC").Call(h)
	pickerGDI.NewProc("SetBkMode").Call(h, 1)
	for _, id := range []uintptr{18, 19} { // DC_BRUSH, DC_PEN
		obj, _, _ := pickerGDI.NewProc("GetStockObject").Call(id)
		pickerSelect.Call(h, obj)
	}
	return func() { pickerGDI.NewProc("RestoreDC").Call(h, saved) }
}

func (dc pickerCanvas) box(b pickerRect, diameter int32, fill, stroke uintptr) {
	pickerBrushColor.Call(uintptr(dc), fill)
	pickerPenColor.Call(uintptr(dc), stroke)
	pickerRoundRect.Call(uintptr(dc), uintptr(b.left), uintptr(b.top), uintptr(b.right), uintptr(b.bottom), uintptr(diameter), uintptr(diameter))
}

func (dc pickerCanvas) text(s string, b pickerRect, font, color, align uintptr) {
	dc.write(s, b, font, color, 0x8824|align)
}

func (dc pickerCanvas) write(s string, b pickerRect, font, color, flags uintptr) {
	buf, err := windows.UTF16FromString(s)
	if err != nil || len(buf) <= 1 || b.right <= b.left {
		return
	}
	pickerSelect.Call(uintptr(dc), font)
	pickerTextColor.Call(uintptr(dc), color)
	pickerDrawText.Call(uintptr(dc), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)-1), uintptr(unsafe.Pointer(&b)), flags)
}

func (v *pickerView) paint() {
	var ps struct {
		dc              uintptr
		erase           int32
		dirty           pickerRect
		restore, update int32
		reserved        [32]byte
	}
	dc, _, _ := pickerUser.NewProc("BeginPaint").Call(v.hwnd, uintptr(unsafe.Pointer(&ps)))
	defer pickerUser.NewProc("EndPaint").Call(v.hwnd, uintptr(unsafe.Pointer(&ps)))
	if dc != 0 {
		v.paintFrame(pickerCanvas(dc))
	}
}

func (v *pickerView) paintFrame(dc pickerCanvas) {
	defer dc.begin()()
	px, c := v.px, v.colors
	w, h := v.width, v.height
	// Vertical positions follow the same dialog units as the list and checkbox.
	y := func(unit int32) int32 { return h * unit / (68 + 24*int32(min(9, len(v.panel.rows)))) }
	dc.box(pickerRect{0, 0, w, h}, px(32), c.bg, c.key)
	for _, line := range []int32{y(27), h - y(34)} {
		dc.box(pickerRect{px(22), line, w - px(22), line + max(1, px(1))}, 1, c.key, c.key)
	}
	source := v.panel.rows[0].source
	title := "发送到"
	if source {
		title = "拉取自"
	}
	color := c.muted
	if v.offline {
		color = c.warn
	}
	dc.text(title, pickerRect{px(22), y(2), px(100), y(28)}, v.title, c.ink, 0)
	dc.text(pickerHint(v.offline, source), pickerRect{px(110), y(2), w - px(56), y(28)}, v.small, color, 0)
	dc.text("Esc 取消", pickerRect{w - px(106), h - y(23), w - px(26), h - y(9)}, v.small, c.muted, 2)
}

func (v *pickerView) draw(d *pickerDrawItem) {
	dc := pickerCanvas(d.dc)
	defer dc.begin()()
	c, px, b := v.colors, v.px, d.rect
	if d.id == pickerCloseID {
		fill := c.bg
		if d.state&0x11 != 0 { // pressed or keyboard focus
			fill = c.selected
		}
		dc.box(b, px(12), fill, fill)
		dc.text("×", b, v.title, c.muted, 1)
		return
	}
	dc.box(b, 1, c.bg, c.bg)
	if d.index >= uint32(len(v.panel.rows)) {
		return
	}
	i := int(d.index)
	r := v.panel.rows[i]
	ink, icon, tone, fill := c.ink, c.accent, c.muted, c.bg
	if r.disabled || !r.Online {
		ink, icon = c.muted, c.muted
	}
	if !r.disabled && !r.checking {
		if r.Online {
			tone = c.online
		} else {
			tone = c.warn
		}
	}
	if !r.disabled && (v.hover == i || v.hover < 0 && d.state&1 != 0) {
		fill = c.selected
		dc.box(pickerRect{b.left, b.top + px(3), b.right, b.bottom - px(3)}, px(18), fill, fill)
	}
	cy := (b.top + b.bottom) / 2
	key := pickerRect{b.left + px(11), cy - px(13), b.left + px(69), cy + px(13)}
	dc.box(key, px(10), c.bg, c.key)
	keyInk := c.ink
	if r.disabled {
		keyInk = c.muted
	}
	dc.text(v.panel.keyLabel(i, " + "), key, v.small, keyInk, 1)
	v.deviceIcon(dc, r.Platform, b.left+px(95), cy, icon, fill)
	column := func(left, right int32) pickerRect { return pickerRect{left, b.top, right, b.bottom} }
	nameRight := b.right - px(100)
	if r.disabled && r.reason != "" {
		nameRight = b.right - px(157)
		area := column(nameRight+px(6), b.right-px(8))
		area.top += max(0, (area.bottom-area.top-px(38))/2)
		dc.write(r.reason, area, v.small, tone, 0x8812) // right aligned, allow two lines
	} else {
		if r.isDefault && !r.Online && !r.checking && !r.disabled {
			nameRight -= px(14)
		}
		cx := nameRight + px(15)
		dc.box(pickerRect{cx - px(3), cy - px(3), cx + px(3), cy + px(3)}, px(6), tone, tone)
		dc.text(r.status(), column(cx+px(10), b.right-px(29)), v.small, tone, 0)
		if !r.disabled {
			dc.text("→", column(b.right-px(31), b.right-px(8)), v.name, c.muted, 1)
		}
	}
	if r.hint != "" {
		dc.text("· "+r.hint, column(nameRight-px(76), nameRight), v.small, c.muted, 0)
		nameRight -= px(80)
	}
	dc.text(r.name, column(b.left+px(119), nameRight), v.name, ink, 0)
}

func (v *pickerView) deviceIcon(dc pickerCanvas, platform string, x, y int32, ink, fill uintptr) {
	px := v.px
	part := func(w, h int32, cy int32, color uintptr) {
		dc.box(pickerRect{x - px(w), cy - px(h), x + px(w), cy + px(h)}, px(4), color, color)
	}
	switch strings.ToLower(platform) {
	case "android", "ios", "iphone":
		part(6, 10, y, ink)
		part(4, 8, y, fill)
		part(2, 1, y+px(6), ink)
	case "windows", "macos", "darwin", "mac", "linux":
		part(11, 8, y-px(2), ink)
		part(9, 6, y-px(2), fill)
		part(1, 2, y+px(7), ink)
		part(6, 1, y+px(9), ink)
	default:
		part(9, 10, y, ink)
		part(7, 8, y, fill)
		part(2, 1, y+px(6), ink)
	}
}
