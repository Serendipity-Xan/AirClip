package tray

import (
	"strconv"
	"strings"

	"airclip/pc-windows/internal/protocol"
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

// DevicePlatform is a display label only. Current Android peers share a
// platform string, so use a clear tablet name when drawing their icon.
func DevicePlatform(platform string) string {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "android", "android-tablet":
		return "Android"
	case "ios", "iphone":
		return "iOS"
	case "ipad", "ipados":
		return "iPadOS"
	case "tablet":
		return "平板"
	case "windows":
		return "Windows"
	case "macos", "darwin", "mac":
		return "macOS"
	case "linux":
		return "Linux"
	}
	return "设备"
}

func deviceShape(platform, name string) string {
	label := DevicePlatform(platform)
	if label == "Android" || label == "iOS" || label == "设备" {
		n := " " + strings.ToLower(name)
		if strings.EqualFold(platform, "android-tablet") || strings.Contains(n, "平板") || strings.Contains(n, "ipad") || strings.Contains(n, " pad") || strings.Contains(n, " tab") || strings.Contains(n, "matepad") {
			return "tablet"
		}
	}
	return strings.TrimSpace(platform)
}

// DrawDeviceIcon shares the native drop glyph with all consent windows.
func DrawDeviceIcon(dc uintptr, dpi int32, platform, name string, x, y int32, ink, bg uintptr) {
	dz := dropZoneOverlay{dpi: dpi}
	dz.deviceIcon(dc, deviceShape(platform, name), x, y, ink, bg)
}

func (dz *dropZoneOverlay) panelSlots(st MenuState) []dropSlot {
	slots := dropSlots(st)
	if dz.app == nil || dz.app.cb.GetKeys == nil {
		return slots
	}
	cfg := dz.app.cb.GetKeys()
	if cfg.GroupGeneration != st.GroupGeneration {
		return slots
	}
	for i := range slots {
		s := &slots[i]
		if cfg.Aliases[s.deviceID] == "" || cfg.WindowsPeerVersion(s.deviceID) != s.version {
			continue
		}
		for _, source := range []string{cfg.WindowsPeers[s.deviceID].Name, cfg.Routes[s.deviceID].Name} {
			raw := strings.Join(strings.Fields(source), " ")
			if raw != "" && raw != s.name && raw != s.deviceID {
				s.subtitle = raw
				break
			}
		}
	}
	return slots
}

func (s dropSlot) secondary() string {
	if s.disabled || s.offline {
		return s.label()
	}
	if s.subtitle != "" {
		return s.subtitle
	}
	if platform := DevicePlatform(s.platform); platform != "设备" {
		return platform
	}
	return protocol.IDHint(s.deviceID)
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

func (dz *dropZoneOverlay) paintSideCard(dc uintptr, s dropSlot, fill, text, accent, muted uintptr) {
	px, b := dz.px, s.bounds
	cx, height := (b.Left+b.Right)/2, b.Bottom-b.Top
	name := rect{b.Left + px(4), b.Top, b.Right - px(4), b.Bottom}
	// Keep the name and number on exceptionally short work areas. Do not
	// let a fixed-size icon paint over the next frozen target.
	if height < px(54) || b.Right-b.Left < px(82) {
		label := s.name
		if s.disabled {
			label = s.label()
		} else if s.offline {
			label = "离线 " + label
		}
		if s.primary {
			label = "默认 " + label
		}
		dropText(dc, strconv.Itoa(s.number)+" "+label, name, dz.fontSub, text, dtCenter)
		return
	}
	cy := b.Top + height*29/96
	num := rect{b.Left + px(2), b.Top + px(3), b.Left + px(28), b.Top + px(23)}
	dropText(dc, strconv.Itoa(s.number), num, dz.fontSub, muted, dtCenter)
	if s.primary {
		dropText(dc, "默认", rect{max(cx+px(14), b.Right-px(38)), num.Top, b.Right - px(3), num.Bottom}, dz.fontSub, accent, dtCenter)
	}
	DrawDeviceIcon(dc, dz.dpi, s.platform, s.name+" "+s.subtitle, cx, cy, accent, fill)
	name.Top = cy + px(14)
	if height < px(72) {
		label := s.name
		if s.disabled || s.offline {
			label = s.label() + " " + label
		}
		dropText(dc, label, name, dz.fontDevice, text, dtCenter)
		return
	}
	name.Top, name.Bottom = max(name.Top, b.Top+height*49/96), b.Top+height*70/96
	if height < px(90) {
		name.Top, name.Bottom = cy+px(14), b.Bottom-px(16)
	}
	dropText(dc, s.name, name, dz.fontTitle, text, dtCenter)
	name.Top, name.Bottom = name.Bottom, max(name.Bottom+px(15), b.Top+height*90/96)
	if s.disabled || s.offline {
		muted = accent
	}
	dropText(dc, s.secondary(), name, dz.fontSub, muted, dtCenter)
}

func (dz *dropZoneOverlay) paintDropPanel(dc uintptr) {
	px := dz.px
	procSetBkMode.Call(dc, transparentBk)
	c := dropColors(dz.dark, dz.accent)
	side := dropSide(dz.position)
	if side && dz.dark {
		c.base, c.line = rgbColor(19, 21, 30), rgbColor(57, 60, 75)
		c.card, c.primary, c.button = rgbColor(34, 36, 47), rgbColor(48, 55, 86), rgbColor(41, 44, 59)
	}
	bg, tile := c.base, c.tile
	blue, ink := c.accent, c.ink
	line, muted := c.line, c.muted
	dropRound(dc, rect{0, 0, dz.lastWidth, dz.lastHeight}, dz.panelDiameter(), bg, line)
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
		stroke, number := fill, muted
		if side && s.primary && !s.disabled {
			stroke = blue
		}
		if i == dz.hoverIndex && !s.disabled {
			number = c.onAccent
		}
		dropRound(dc, b, 2*dz.dropRadius(b, false), fill, stroke)
		if side {
			dz.paintSideCard(dc, s, fill, text, accent, number)
			continue
		}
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
	caption := "选设备发送"
	if side {
		if len(dz.slots) == 0 {
			dropText(dc, "暂无在线设备", rect{p.Left, px(3), p.Right, p.Top}, dz.fontSub, muted, dtCenter)
		}
	} else if len(dz.slots) == 0 {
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
	dropRound(dc, p, 2*dz.dropRadius(p, true), fill, fill)
	dropText(dc, caption, p, dz.fontDevice, label, dtCenter)
}
