package main

import (
	"slices"
	"strings"
	"sync"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/tray"
	"golang.org/x/sys/windows"
)

type pickerPresence struct {
	online          bool
	platform, pin   string
	seen            int64
	relay, checking bool
}

// Read only the existing snapshots. A refresh must never renumber the rows,
// run discovery, or turn a presence change into a selection.
func livePeerPicker(s *windowsSends, show func(string, []pickerRow, bool) (string, bool)) func(string, []pickerRow, bool) (string, bool) {
	return func(title string, rows []pickerRow, allow bool) (string, bool) {
		rows = slices.Clone(rows)
		stale := make(map[string]pickerPresence)
		presence := func() map[string]pickerPresence {
			st := s.status()
			c := s.store.Network()
			out := map[string]pickerPresence{}
			for _, d := range peerList(c, st.Devices, s.local(), true) {
				if !c.Hidden(d.DeviceID) && !c.WindowsRemoved(d.DeviceID) {
					relay := st.Connected && d.Online
					out[d.DeviceID] = pickerPresence{online: d.LANFound || relay, platform: d.Platform, pin: d.LANCertFP, seen: d.LastSeen, relay: relay, checking: d.LANChecking}
				}
			}
			for id, old := range stale {
				if current := out[id]; current == old {
					current.online = false
					out[id] = current
				} else {
					delete(stale, id)
				}
			}
			return out
		}
		initial := presence()
		// A failed direct probe takes precedence over the same stale LAN hint.
		// Show recovery only after fresh evidence or an actual status transition.
		for i := range rows {
			r := &rows[i]
			if d := initial[r.ID]; !r.Online && d.online && !d.relay && r.guard != nil && r.matchesDefault(r.guard.auth) {
				stale[r.ID] = d
			}
			if r.Platform == "" {
				r.Platform = initial[r.ID].platform
			}
			if r.pin == "" {
				r.pin = initial[r.ID].pin
			}
			r.presence = presence
		}
		return show(strings.TrimSuffix(title, " · 默认设备已离线"), rows, allow)
	}
}

func pickerHint(offline, source bool) string {
	if offline {
		if source {
			return "默认拉取来源已离线"
		}
		return "默认设备已离线"
	}
	return "点击设备或按 Ctrl + 1–9"
}

func (r pickerRow) matchesDefault(c config.Config) bool {
	id := c.DefaultTargetID
	if r.source {
		id = c.DefaultPullID
	}
	return id != "" && r.ID == id
}

func (p *pickerSnapshot) defaultOffline(c config.Config) bool {
	for _, row := range p.rows {
		if row.matchesDefault(c) {
			return !row.Online && !row.checking && !row.disabled
		}
	}
	return false
}

func (p *pickerSnapshot) syncRows() ([]int, bool) {
	first := p.rows[0]
	if first.ctx != nil && first.ctx.Err() != nil {
		return nil, false
	}
	var c config.Config
	if first.guard != nil {
		c = first.guard.store.Network()
	}
	var current map[string]pickerPresence
	if first.presence != nil {
		current = first.presence()
	}
	var changed []int
	for i := range p.rows {
		r := &p.rows[i]
		if r.disabled {
			continue
		}
		was, checking, platform := r.Online, r.checking, r.Platform
		wasDefault := r.isDefault
		r.isDefault = r.matchesDefault(c)
		if r.guard != nil && !r.guard.valid(c, r.ID) {
			r.disabled = true
		}
		if current != nil && !r.disabled {
			live := current[r.ID]
			r.Online, r.checking = live.online, live.checking && !live.relay
			if live.platform != "" {
				if r.Platform != "" && !strings.EqualFold(live.platform, r.Platform) {
					r.disabled = true
				}
				r.Platform = live.platform
			}
			if r.source && r.guard != nil && (c.Routes[r.ID].Conflict != 0 || c.Allowed(r.ID) != r.guard.auth.Allowed(r.ID)) {
				r.disabled = true
			}
			if live.pin != "" {
				pin := c.Routes[r.ID].Fingerprint
				if r.pin != "" && !strings.EqualFold(r.pin, live.pin) || pin != "" && !strings.EqualFold(pin, live.pin) {
					r.disabled = true
				}
				r.pin = live.pin
			}
		}
		if r.disabled || r.Online != was || r.checking != checking || platform != r.Platform || wasDefault != r.isDefault {
			changed = append(changed, i)
		}
	}
	if p.view != nil {
		p.view.theme(c, p.defaultOffline(c))
	}
	return changed, true
}

var pickerViews sync.Map // HWND -> *pickerView, accessed on the owning thread
var pickerGDI = windows.NewLazySystemDLL("gdi32.dll")

type pickerColors struct{ bg, ink, muted, key, accent, online, warn, selected uintptr }

type pickerView struct {
	panel              *pickerSnapshot
	hwnd, brush        uintptr
	colors             pickerColors
	offline            bool
	hover              int
	width, height      int32
	title, name, small uintptr
}

func newPickerView(hwnd uintptr, p *pickerSnapshot) *pickerView {
	v := &pickerView{panel: p, hwnd: hwnd, hover: -1}
	v.setup()
	pickerViews.Store(hwnd, v)
	return v
}
func (v *pickerView) close() {
	pickerViews.Delete(v.hwnd)
	for _, h := range []uintptr{v.brush, v.title, v.name, v.small} {
		if h != 0 {
			pickerGDI.NewProc("DeleteObject").Call(h)
		}
	}
}

func pickerPalette(c config.Config) pickerColors {
	dark := tray.DarkTheme(c.Theme)
	colors := pickerColors{0xffffff, 0x211b1c, 0x726b66, 0xf8f3ef, 0xa95a46, 0x507814, 0x3023bd, 0xffece6}
	if dark {
		colors = pickerColors{0x231c1b, 0xfaf3f2, 0xcbb9b6, 0x524544, 0xfab6b1, 0xbddb64, 0x8885ff, 0x4c3330}
	}
	if accent, ok := map[string][2]uintptr{
		"violet": {0xb94866, 0xffbdce}, "teal": {0x616b00, 0xc9d580}, "green": {0x486d11, 0xaad983},
		"rose": {0x472aa9, 0xbeb2ff}, "amber": {0x00508c, 0x6bb8ff},
	}[c.Accent]; ok {
		colors.accent = accent[0]
		if dark {
			colors.accent = accent[1]
		}
	}
	return colors
}

func (v *pickerView) theme(c config.Config, offline bool) {
	colors := pickerPalette(c)
	if v.colors == colors && v.offline == offline {
		return
	}
	old := v.brush
	v.colors, v.offline = colors, offline
	v.brush, _, _ = pickerGDI.NewProc("CreateSolidBrush").Call(colors.bg)
	if old != 0 {
		pickerGDI.NewProc("DeleteObject").Call(old)
	}
	pickerUser.NewProc("RedrawWindow").Call(v.hwnd, 0, 0, 0x85) // invalidate/erase all children
}
func (v *pickerView) control(dc, hwnd uintptr) uintptr {
	color := v.colors.ink
	if hwnd != v.hwnd {
		color = v.colors.muted
	}
	pickerGDI.NewProc("SetTextColor").Call(dc, color)
	pickerGDI.NewProc("SetBkColor").Call(dc, v.colors.bg)
	return v.brush
}
