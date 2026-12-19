package tray

import (
	"strconv"
	"strings"
)

func dropRound(dc uintptr, r rect, diameter int32, fill, stroke uintptr) {
	brush, _, _ := procCreateSolidBrush.Call(fill)
	pen, _, _ := procCreatePen.Call(psSolid, 1, stroke)
	ob, _, _ := procSelectObject.Call(dc, brush)
	op, _, _ := procSelectObject.Call(dc, pen)
	procRoundRect.Call(dc, uintptr(r.Left), uintptr(r.Top), uintptr(r.Right), uintptr(r.Bottom), uintptr(diameter), uintptr(diameter))
	procSelectObject.Call(dc, ob)
	procSelectObject.Call(dc, op)
	procDeleteObject.Call(brush)
	procDeleteObject.Call(pen)
}

func dropText(dc uintptr, s string, r rect, font, color, align uintptr) {
	old, _, _ := procSelectObject.Call(dc, font)
	procSetTextColor.Call(dc, color)
	drawWinText(dc, s, &r, align|dtSingleLine|dtVCenter|dtEndEllipsis)
	procSelectObject.Call(dc, old)
}

// Draw line icons instead of relying on an installed emoji font.
func (dz *dropZoneOverlay) deviceIcon(dc uintptr, platform string, x, y int32, ink, bg uintptr) {
	px := dz.px
	part := func(w, h, dy, radius int32, color uintptr) {
		top := y + px(dy)
		if dy < 0 {
			top = y - px(-dy)
		}
		r := rect{x - px(w)/2, top, x - px(w)/2 + px(w), top + px(h)}
		dropRound(dc, r, px(radius), color, color)
	}
	switch strings.ToLower(platform) {
	case "android", "ios", "iphone":
		part(16, 26, -13, 6, ink)
		part(12, 22, -11, 4, bg)
		part(6, 2, 7, 2, ink)
	case "windows", "macos", "darwin", "mac", "linux":
		part(26, 18, -11, 5, ink)
		part(22, 14, -9, 3, bg)
		part(4, 4, 6, 1, ink)
		part(14, 2, 9, 2, ink)
	default:
		part(22, 26, -13, 5, ink)
		part(18, 22, -11, 3, bg)
		part(3, 3, 6, 3, ink)
	}
}

func (s dropSlot) label() string {
	switch {
	case s.disabled:
		return "已失效"
	case s.offline:
		return "已离线"
	case s.primary:
		return "默认"
	}
	return ""
}

func (dz *dropZoneOverlay) paintDropPanel(dc uintptr) {
	px := dz.px
	procSetBkMode.Call(dc, transparentBk)
	c := dropColors(dz.dark, dz.accent)
	bg, tile := c.base, c.tile
	blue, ink := c.accent, c.ink
	line, muted := c.line, c.muted
	dropRound(dc, rect{0, 0, dz.lastWidth, dz.lastHeight}, px(26), bg, line)
	for i, s := range dz.slots {
		b := s.bounds
		fill, text, accent := c.card, ink, blue
		if s.primary {
			fill = c.primary
		}
		switch {
		case s.disabled:
			fill, text, accent = c.disabled, muted, muted
		case i == dz.hoverIndex:
			fill, text, accent = blue, c.onAccent, c.onAccent
		case s.offline:
			accent = c.offline
		}
		dropRound(dc, b, px(16), fill, fill)
		cx, cy := (b.Left+b.Right)/2, (b.Top+b.Bottom)/2
		num := strconv.Itoa(s.number)
		if s.primary || len(dz.slots) == 1 {
			x := b.Left + px(30)
			iconBox := rect{x - px(21), cy - px(21), x + px(21), cy + px(21)}
			dropRound(dc, iconBox, px(12), tile, tile)
			icon := blue
			if s.disabled {
				icon = muted
			} else if s.offline {
				icon = c.offline
			}
			dz.deviceIcon(dc, s.platform, x, cy, icon, tile)
			name := rect{b.Left + px(63), b.Top + px(6), b.Right - px(40), b.Bottom - px(6)}
			if label := s.label(); label != "" {
				name.Bottom = cy + px(2)
				dropText(dc, label, rect{name.Left, name.Bottom, name.Right, b.Bottom - px(6)}, dz.fontDevice, accent, 0)
			}
			dropText(dc, s.name, name, dz.fontTitle, text, 0)
			dropText(dc, num, rect{name.Right, b.Top, b.Right - px(5), b.Bottom}, dz.fontTitle, accent, dtCenter)
			continue
		}
		dropText(dc, num, rect{b.Left + px(6), b.Top + px(3), cx - px(8), b.Top + px(21)}, dz.fontSub, accent, 0)
		if label := s.label(); label != "" {
			dropText(dc, label, rect{b.Left, b.Top + px(19), b.Right, b.Bottom - px(23)}, dz.fontSub, accent, dtCenter)
		} else {
			dz.deviceIcon(dc, s.platform, cx, cy-px(10), accent, fill)
		}
		dropText(dc, s.name, rect{b.Left + px(4), b.Bottom - px(25), b.Right - px(4), b.Bottom - px(3)}, dz.fontDevice, text, dtCenter)
	}
	p := dz.picker
	if len(dz.slots) == 0 {
		mid := dz.lastWidth / 2
		dropText(dc, "暂无在线设备", rect{px(7), p.Top, mid - px(5), p.Bottom}, dz.fontDevice, muted, dtCenter)
		dropRound(dc, rect{mid, p.Top + px(4), mid + px(1), p.Bottom - px(4)}, 1, line, line)
	} else {
		dropRound(dc, rect{p.Left, p.Top - px(4), p.Right, p.Top - px(3)}, 1, line, line)
	}
	fill, label := c.button, blue
	if dz.stale {
		fill, label = bg, muted
	} else if dz.hoverIndex == pickerHit {
		fill, label = blue, c.onAccent
	}
	dropRound(dc, p, px(16), fill, fill)
	dropText(dc, "选设备发送", p, dz.fontDevice, label, dtCenter)
}
