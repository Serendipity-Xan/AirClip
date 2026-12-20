package tray

import (
	"runtime"
	"slices"
	"strconv"
	"testing"

	"airclip/pc-windows/internal/config"
)

func dev20SideTargets(count int) MenuState {
	st := MenuState{GroupGeneration: 4, DefaultID: "peer-1"}
	for n := count; n > 0; n-- {
		st.Targets = append(st.Targets, TargetOption{DeviceID: "peer-" + strconv.Itoa(n), Name: "同名设备", Number: n, PeerVersion: uint64(n + 10), Allowed: config.Local, LANFound: true, Platform: "android"})
	}
	return st
}

func TestDev20DropFourEdges(t *testing.T) {
	for _, count := range []int{0, 1, 2, 3, 4, 7} {
		st := dev20SideTargets(count)
		for _, edge := range []string{"left", "right", "top", "bottom"} {
			pos := config.DropPosition{Edge: edge, Percent: 50}
			dz := dropZoneOverlay{slots: dropSlots(st), position: pos, group: st.GroupGeneration}
			if len(dz.slots) != min(count, 4) {
				t.Fatal("card limit", count)
			}
			for _, work := range []rect{{-1920, -300, -60, 1000}, {54, 10, 566, 394}} {
				for _, dpi := range []int32{96, 120, 144, 192, 240} {
					dz.dpi = dpi
					box, p := dropLayoutAt(work, dpi, dz.slots, pos)
					dz.picker = p
					width, height := box.Right-box.Left, box.Bottom-box.Top
					if edge == "top" || edge == "bottom" {
						if width != min(work.Right-work.Left, dz.px(248)) || height > dz.px(182) {
							t.Fatal("horizontal size changed", box)
						}
						continue
					}
					if width != dz.px(132) || p.Bottom-p.Top != dz.px(34) || box.Top != work.Top+(work.Bottom-work.Top-height)/2 {
						t.Fatal("side geometry", box, p, dpi, count)
					}
					if count > 0 && height != min(work.Bottom-work.Top, dz.px(47+101*int32(len(dz.slots)))) {
						t.Fatal("wrong side height", height, count)
					}
					prev := int32(0)
					for i, s := range dz.slots {
						b := s.bounds
						if b.Left != p.Left || b.Right != p.Right || b.Top <= prev || b.Bottom >= p.Top || s.number != i+1 || s.primary != (i == 0) {
							t.Fatal("not stacked", count, s)
						}
						for _, pt := range []point{{b.Left, (b.Top + b.Bottom) / 2}, {width / 2, b.Top}, {width / 2, b.Bottom - 1}, {b.Right - 1, (b.Top + b.Bottom) / 2}} {
							if id, version, ok := dz.dropTarget(pt.x, pt.y); !ok || id != s.deviceID || version != s.version {
								t.Fatal("card missed", s, pt)
							}
						}
						if dz.hitTestSlot(b.Left, b.Top) != -1 || dz.hitTestSlot(width/2, b.Bottom) != -1 {
							t.Fatal("gap accepted")
						}
						prev = b.Bottom
					}
					if id, version, ok := dz.dropTarget(width/2, p.Top); !ok || id != "" || version != 0 || dz.hitTestSlot(width/2, p.Top-1) != -1 {
						t.Fatal("picker mismatch")
					}
				}
			}
		}
	}
}

// Entirely synthetic memory bitmap. No HWND, display capture or input.
func TestDev20DropSidePaint(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	dc, _, _ := modGdi32.NewProc("CreateCompatibleDC").Call(0)
	defer modGdi32.NewProc("DeleteDC").Call(dc)
	bitmap, _, _ := modGdi32.NewProc("CreateBitmap").Call(384, 1024, 1, 32, 0)
	defer procDeleteObject.Call(bitmap)
	if dc == 0 || bitmap == 0 {
		t.Fatal("memory bitmap unavailable")
	}
	old, _, _ := procSelectObject.Call(dc, bitmap)
	defer procSelectObject.Call(dc, old)
	pixel := modGdi32.NewProc("GetPixel")
	dz := dropZoneOverlay{position: config.DropPosition{Edge: "left", Percent: 50}, hoverIndex: 1, dark: true}
	defer dz.releaseFonts()
	for _, dpi := range []int32{96, 120, 144, 192, 240} {
		dz.setDropFonts(dpi)
		dz.slots = dropSlots(dev20SideTargets(4))
		dz.slots[1].platform, dz.slots[2].offline, dz.slots[3].disabled = "windows", true, true
		box, p := dropLayoutAt(rect{0, 0, 1024, 1024}, dpi, dz.slots, dz.position)
		dz.lastWidth, dz.lastHeight, dz.picker = box.Right-box.Left, box.Bottom-box.Top, p
		dz.paintDropPanel(dc)
		c := dropColors(true, "")
		for i, want := range []uintptr{rgbColor(48, 55, 86), c.accent, rgbColor(34, 36, 47), c.disabled, rgbColor(41, 44, 59)} {
			b, hit := p, pickerHit
			if i < len(dz.slots) {
				b, hit = dz.slots[i].bounds, i
				if dz.slots[i].disabled {
					hit = -1
				}
			}
			x, y := b.Left+dz.px(4), (b.Top+b.Bottom)/2
			got, _, _ := pixel.Call(dc, uintptr(x), uintptr(y))
			if got != want || dz.hitTestSlot(x, y) != hit {
				t.Fatalf("dpi=%d slot=%d paint=%x want=%x hit=%d", dpi, i, got, want, dz.hitTestSlot(x, y))
			}
		}
	}
}

func TestDev21SideLabelsAndGeometry(t *testing.T) {
	state := dev20SideTargets(3)
	cfg := config.Config{GroupGeneration: 4, Aliases: map[string]string{"peer-1": "同名设备"}, WindowsPeers: map[string]config.PeerState{"peer-1": {Name: "Xiaomi 24129PN74C", Version: 11}}}
	dz := dropZoneOverlay{position: config.DropPosition{Edge: "left", Percent: 50}, app: &App{cb: Callbacks{GetKeys: func() config.Config { return cfg }}}}
	slots := dz.panelSlots(state)
	if slots[0].label() != "默认" || slots[0].secondary() != "Xiaomi 24129PN74C" || slots[1].secondary() != "Android" {
		t.Fatal(slots)
	}
	cfg.GroupGeneration++
	if dz.panelSlots(state)[0].secondary() != "Android" {
		t.Fatal("subtitle crossed groups")
	}
	for _, pair := range [][3]string{{"android", "小米平板", "tablet"}, {"android", "Galaxy Tab S9", "tablet"}, {"android", "Xiaomi 24129PN74C", "android"}, {"windows", "平板测试电脑", "windows"}} {
		if deviceShape(pair[0], pair[1]) != pair[2] {
			t.Fatal(pair)
		}
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	dc, _, _ := modGdi32.NewProc("CreateCompatibleDC").Call(0)
	if dc == 0 {
		t.Fatal("memory DC")
	}
	defer modGdi32.NewProc("DeleteDC").Call(dc)
	defer dz.releaseFonts()
	for _, dpi := range []int32{96, 120, 144, 192, 240} {
		dz.setDropFonts(dpi)
		box, picker := dropLayoutAt(rect{-1024, 0, 0, 1440}, dpi, slots, dz.position)
		b := slots[0].bounds
		if !dz.sideFonts || box.Right-box.Left != dz.px(132) || b.Bottom-b.Top < dz.px(96)-2 || b.Bottom-b.Top > dz.px(96)+2 {
			t.Fatal(dpi, box, b)
		}
		for _, row := range []struct {
			text          string
			font          uintptr
			width, height int32
		}{{"默认", dz.fontSub, dz.px(35), dz.px(20)}, {"小米平板", dz.fontTitle, b.Right - b.Left - dz.px(8), dz.px(21)}, {"Windows", dz.fontSub, dz.px(112), dz.px(20)}, {"选设备发送", dz.fontDevice, picker.Right - picker.Left, picker.Bottom - picker.Top}} {
			old, _, _ := procSelectObject.Call(dc, row.font)
			var bounds rect
			drawWinText(dc, row.text, &bounds, dtSingleLine|0x400)
			procSelectObject.Call(dc, old)
			if row.font == 0 || bounds.Right <= 0 || bounds.Right > row.width || bounds.Bottom <= 0 || bounds.Bottom > row.height {
				t.Fatalf("dpi %d text %s bounds %v", dpi, row.text, bounds)
			}
		}
	}
}

func TestDev20DropFrozenSide(t *testing.T) {
	st := dev20SideTargets(6)
	pos := config.DropPosition{Edge: "right", Percent: 72}
	dz := dropZoneOverlay{position: pos, slots: dropSlots(st), group: st.GroupGeneration, dpi: 120, app: &App{cb: Callbacks{GetKeys: func() config.Config {
		return config.Config{Theme: "dark", DropPosition: config.DropPosition{Edge: "bottom", Percent: 50}}
	}}}}
	_, dz.picker = dropLayoutAt(rect{0, 0, 900, 768}, dz.dpi, dz.slots, pos)
	initial := slices.Clone(dz.slots)
	dz.syncDropSettings(false)
	if dz.position != pos || !dz.dark {
		t.Fatal("theme refresh changed the drag")
	}
	dz.preview = true
	if dz.hitTestSlot(50, 30) != -1 || dz.hitTestSlot(50, dz.picker.Top+10) != -1 {
		t.Fatal("preview accepted drop")
	}
	dz.preview = false
	st.Targets = st.Targets[:5] // remove default between the last refresh and release
	st.DefaultID = "peer-6"
	if !dz.refreshSlots(st) || dz.hitTestSlot(50, 30) != -1 || dz.slots[0].bounds != initial[0].bounds || !slices.Equal(initial[1:], dz.slots[1:]) {
		t.Fatal("stale target reassigned")
	}
	dz.refreshSlots(dev20SideTargets(6))
	if dz.hitTestSlot(50, 30) != -1 {
		t.Fatal("removed card revived")
	}
	st.GroupGeneration++
	dz.refreshSlots(st)
	if dz.hitTestSlot(50, dz.picker.Top+10) != -1 {
		t.Fatal("group changed")
	}
}
