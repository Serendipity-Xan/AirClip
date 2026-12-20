package tray

import (
	"testing"

	"airclip/pc-windows/internal/config"
)

func TestDev18DropTravel(t *testing.T) {
	for _, work := range []rect{{-1920, -200, 0, 813}, {48, 0, 1536, 824}, {0, -1080, 1880, 0}, {0, 44, 512, 428}} {
		for _, dpi := range []int32{96, 120, 144, 192, 240} {
			for n := 0; n <= 4; n++ {
				slots := make([]dropSlot, n)
				if n > 0 {
					slots[0].primary = true
				}
				for _, edge := range []string{"top", "bottom", "left", "right"} {
					box, _ := dropLayout(work, dpi, slots)
					if edge == "left" || edge == "right" {
						box, _ = dropLayoutAt(work, dpi, slots, config.DropPosition{Edge: "left", Percent: 50})
					}
					w, h := box.Right-box.Left, box.Bottom-box.Top
					dx, dy := work.Right-work.Left-w, work.Bottom-work.Top-h
					for _, percent := range []int{0, 1, 50, 89, 100} {
						p := config.DropPosition{Edge: edge, Percent: percent}
						r, _ := dropLayoutAt(work, dpi, slots, p)
						if r.Left < work.Left || r.Top < work.Top || r.Right > work.Right || r.Bottom > work.Bottom || r.Right-r.Left != w || r.Bottom-r.Top != h {
							t.Fatal(work, r, p, dpi, n)
						}
						axis, span, margin, depth := r.Left-work.Left, dx, r.Top-work.Top, dy
						switch edge {
						case "bottom":
							margin = work.Bottom - r.Bottom
						case "left", "right":
							axis, span, margin, depth = r.Top-work.Top, dy, r.Left-work.Left, dx
							if edge == "right" {
								margin = work.Right - r.Right
							}
						}
						if margin != min(depth, scale(24, dpi)) || axis != span*int32(percent)/100 {
							t.Fatal(work, p, r, dpi, n)
						}
					}
				}
			}
		}
	}
}

func TestDev18DropAppearancePreservesDrag(t *testing.T) {
	mockShortcutOS(t)
	spec, err := config.ParseHotkey(config.DefaultQuickSendHotkey)
	if err != nil {
		t.Fatal(err)
	}
	app := &App{hWnd: 1, legacyHotkeyActive: true, mouseHook: mouseHookState{hookHandle: 1, spec: spec, btnDown: true}, dropZone: &dropZoneOverlay{visible: true, dragDriven: true}}
	if err := app.applyHotkeyOnUIThread(true, spec.Canonical()); err != nil || !app.mouseHook.btnDown || !app.dropZone.visible {
		t.Fatal("active drag was interrupted", err)
	}
}

func TestDev18DropPreviewIsolation(t *testing.T) {
	cfg := config.Config{Theme: "light", Accent: "teal", DropPosition: config.DropPosition{Edge: "right", Percent: 30}}
	dz := dropZoneOverlay{visible: true, preview: true, dpi: 96, app: &App{cb: Callbacks{GetKeys: func() config.Config { return cfg }}}, slots: []dropSlot{{deviceID: "A", version: 1}}}
	_, dz.picker = dropLayout(rect{0, 0, 800, 600}, 96, dz.slots)
	dz.syncAppearance()
	if dz.dark || dz.accent != "teal" {
		t.Fatal("light theme")
	}
	cfg.Theme = "dark"
	dz.syncAppearance()
	if !dz.dark || dz.position == cfg.DropPosition {
		t.Fatal("theme refresh replaced preview position")
	}
	for _, r := range []rect{dz.slots[0].bounds, dz.picker} {
		if _, _, ok := dz.dropTarget((r.Left+r.Right)/2, (r.Top+r.Bottom)/2); ok {
			t.Fatal("preview accepted a drop")
		}
	}
	dz.preview = false
	dz.syncAppearance()
	if dz.position != cfg.DropPosition || dz.hitTestSlot(60, 25) != 0 {
		t.Fatal("normal drag not restored")
	}
	for _, accent := range []string{"indigo", "violet", "teal", "green", "rose", "amber"} {
		a, b := dropColors(false, accent), dropColors(true, accent)
		if a.base == b.base || a.accent == b.accent || a.tile == b.tile || a.offline == b.offline || a.disabled == b.disabled || a.muted == b.muted || a.onAccent == b.onAccent || a.ink == b.ink {
			t.Fatal("unchanged state color", accent)
		}
	}
}
