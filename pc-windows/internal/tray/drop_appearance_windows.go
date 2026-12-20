package tray

import (
	"slices"

	"airclip/pc-windows/internal/config"
	"golang.org/x/sys/windows/registry"
)

type dropPalette struct {
	base, tile, ink, line, muted    uintptr
	card, primary, disabled, button uintptr
	accent, onAccent, offline       uintptr
}

// Match the desktop's resolved accent colors. Keep the original light
// defaults for a legacy caller without an accent preference.
func dropColors(dark bool, accent string) dropPalette {
	c := dropPalette{
		base: 0xfbfdff, tile: 0xffffff, ink: 0x0c1a32, line: 0xdae3ee, muted: 0x59647a,
		card: 0xedf2f8, primary: 0xe9effc, disabled: 0xebecee, button: 0xf1f6ff,
		accent: 0x155ede, onAccent: 0xffffff, offline: 0x904900,
	}
	if dark {
		c = dropPalette{
			base: 0x121318, tile: 0x201f25, ink: 0xe4e2eb, line: 0x434659, muted: 0xa3a5b4,
			card: 0x27262c, primary: 0x303346, disabled: 0x1c1b21, button: 0x222530,
			accent: 0xb9c3ff, onAccent: 0x121631, offline: 0xffb64a,
		}
	}
	if pair, ok := map[string][2]uintptr{
		"indigo": {0x465aa9, 0xb9c3ff}, "violet": {0x6648b9, 0xcebdff},
		"teal": {0x006b61, 0x80d5c9}, "green": {0x116d48, 0x83d9aa},
		"rose": {0xa92a47, 0xffb2be}, "amber": {0x8c5000, 0xffb86b},
	}[accent]; ok {
		c.accent = pair[0]
		if dark {
			c.accent = pair[1]
		}
	}
	for _, p := range []*uintptr{&c.base, &c.tile, &c.ink, &c.line, &c.muted, &c.card, &c.primary, &c.disabled, &c.button, &c.accent, &c.onAccent, &c.offline} {
		*p = rgbColor(byte(*p>>16), byte(*p>>8), byte(*p))
	}
	return c
}

// DarkTheme matches desktop.js, including the legacy empty (dark) mode.
// Also works before the first desktop process and after it has closed.
func DarkTheme(mode string) bool {
	if mode != "system" {
		return mode != "light"
	}
	key, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer key.Close()
	light, _, err := key.GetIntegerValue("AppsUseLightTheme")
	return err == nil && light == 0
}

func (dz *dropZoneOverlay) syncAppearance() {
	dz.syncDropSettings(true)
}

func (dz *dropZoneOverlay) syncDropSettings(opening bool) {
	if get := dz.app.cb.GetKeys; get != nil {
		cfg := get()
		dz.dark = DarkTheme(cfg.Theme)
		dz.accent = cfg.Accent
		// Re-read a saved edge on the next drag. A theme refresh must not
		// switch the orientation underneath an existing set of bounds.
		if opening && !dz.preview {
			dz.position = cfg.DropPosition
		}
	}
}

// Preview can track the current card count. An actual drag must instead
// freeze identities and geometry until the drop.
func (dz *dropZoneOverlay) refreshPreview(st MenuState) {
	slots := dz.panelSlots(st)
	if slices.EqualFunc(slots, dz.slots, func(a, b dropSlot) bool {
		a.bounds, b.bounds = rect{}, rect{}
		return a == b
	}) {
		return
	}
	dz.slots = slots
	dz.place(dz.monitor)
}

func (a *App) RefreshDropTheme() {
	a.postUI(func() {
		if dz := a.dropZone; dz != nil && dz.visible {
			dz.syncDropSettings(false)
			procInvalidateRect.Call(dz.hWnd, 0, 0)
		}
	})
}

// All changes to the actual HWND run on its owning thread. Preview is
// exclusive: a pending actual drop, mouse hook or timer cannot take it over.
func (a *App) PreviewDropZone(pos config.DropPosition, on bool) {
	a.postUI(func() {
		dz := a.dropZone
		if dz == nil || dz.hWnd == 0 {
			return
		}
		if !on {
			if dz.preview {
				dz.preview = false
				dz.hide()
				procDragAcceptFiles.Call(dz.hWnd, 1)
			}
			return
		}
		if dz.preview {
			if dz.position != pos {
				dz.position = pos
				dz.place(dz.monitor)
			}
			return
		}
		stopDragProbe()
		dz.preview, dz.position = true, pos
		procDragAcceptFiles.Call(dz.hWnd, 0)
		dz.showPanel(false)
	})
}
