package tray

import (
	"runtime"
	"slices"
	"testing"

	"airclip/pc-windows/internal/config"
)

func TestNativeDropTextMetrics(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	dc, _, _ := getDropDC.Call(0)
	if dc == 0 {
		t.Skip("no GDI display")
	}
	defer releaseDropDC.Call(0, dc)
	dz := dropZoneOverlay{}
	defer dz.releaseFonts()
	for _, dpi := range []int32{96, 120, 144, 192} {
		dz.setDropFonts(dpi)
		slots := make([]dropSlot, 4)
		slots[0].primary = true
		_, picker := dropLayout(rect{0, 0, 1920, 1080}, dpi, slots)
		for _, tc := range []struct {
			text          string
			font          uintptr
			width, height int32
		}{
			{"选设备发送", dz.fontDevice, picker.Right - picker.Left, picker.Bottom - picker.Top},
			{"暂无在线设备", dz.fontDevice, dz.px(110), dz.px(28)},
			{"Xiaomi 14", dz.fontTitle, dz.px(130), dz.px(27)},
			{"已离线", dz.fontSub, dz.px(65), dz.px(20)},
			{"我的平板", dz.fontDevice, slots[1].bounds.Right - slots[1].bounds.Left - dz.px(8), dz.px(22)},
		} {
			if tc.font == 0 {
				t.Fatal("font creation")
			}
			old, _, _ := procSelectObject.Call(dc, tc.font)
			var label rect
			drawWinText(dc, tc.text, &label, dtSingleLine|0x400)
			procSelectObject.Call(dc, old)
			if label.Right <= 0 || label.Right > tc.width || label.Bottom <= 0 || label.Bottom > tc.height {
				t.Fatalf("dpi=%d text=%q size=%v bounds=%dx%d", dpi, tc.text, label, tc.width, tc.height)
			}
		}
	}
}

// Memory bitmap only: no visible window, capture, real file or input event.
func TestDropZonePaintSnapshot(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	dc, _, _ := modGdi32.NewProc("CreateCompatibleDC").Call(0)
	if dc == 0 {
		t.Fatal("memory DC")
	}
	defer modGdi32.NewProc("DeleteDC").Call(dc)
	bitmap, _, _ := modGdi32.NewProc("CreateBitmap").Call(512, 384, 1, 32, 0)
	if bitmap == 0 {
		t.Fatal("memory bitmap")
	}
	defer procDeleteObject.Call(bitmap)
	old, _, _ := procSelectObject.Call(dc, bitmap)
	defer procSelectObject.Call(dc, old)
	pixel := modGdi32.NewProc("GetPixel")
	dz := dropZoneOverlay{hoverIndex: 1, slots: []dropSlot{
		{number: 5, name: "测试手机", platform: "android", primary: true},
		{number: 1, name: "A & B", platform: "windows"},
		{number: 2, name: "测试平板", offline: true},
		{number: 3, name: "测试电脑", disabled: true},
	}}
	defer dz.releaseFonts()
	for _, dpi := range []int32{96, 120, 144, 192} {
		dz.setDropFonts(dpi)
		box, picker := dropLayout(rect{0, 0, 1024, 720}, dpi, dz.slots)
		dz.lastWidth, dz.lastHeight, dz.picker = box.Right-box.Left, box.Bottom-box.Top, picker
		dz.paintDropPanel(dc)
		for i, want := range []uintptr{rgbColor(233, 239, 252), rgbColor(21, 94, 222), rgbColor(237, 242, 248), rgbColor(235, 236, 238)} {
			b := dz.slots[i].bounds
			x, y := b.Right-dz.px(12), b.Top+dz.px(6)
			got, _, _ := pixel.Call(dc, uintptr(x), uintptr(y))
			if got != want {
				t.Fatalf("dpi=%d card %d: fill %x want %x", dpi, i, got, want)
			}
			if (dz.hitTestSlot(x, y) == i) == dz.slots[i].disabled {
				t.Fatal("paint vs hit mismatch", i)
			}
		}
	}
}

func TestDropZoneScalingAndHitTests(t *testing.T) {
	for _, dpi := range []int32{96, 120, 144, 192, 240} {
		for n := 0; n <= 4; n++ {
			for _, primary := range []bool{false, true} {
				dz := dropZoneOverlay{slots: make([]dropSlot, n), dpi: dpi}
				if n > 0 {
					dz.slots[0].primary = primary
				}
				for _, work := range []rect{{-1920, 0, 0, 1040}, {0, -720, 1280, 0}, {0, 0, 900, 1440}, {0, 0, 512, 384}} {
					box, picker := dropLayout(work, dpi, dz.slots)
					dz.picker = picker
					if box.Left < work.Left || box.Top < work.Top || box.Right > work.Right || box.Bottom > work.Bottom || box.Right-box.Left > dz.px(248) || box.Bottom-box.Top > dz.px(182) {
						t.Fatal(work, box, dpi, n)
					}
					if picker.Left <= 0 || picker.Top <= 0 || picker.Right >= box.Right-box.Left || picker.Bottom >= box.Bottom-box.Top {
						t.Fatal("picker outside", picker, box)
					}
					if id, v, ok := dz.dropTarget((picker.Left+picker.Right)/2, (picker.Top+picker.Bottom)/2); !ok || id != "" || v != 0 {
						t.Fatal("picker not reachable")
					}
					for _, p := range []point{{picker.Left, picker.Top}, {picker.Right, picker.Top}, {picker.Left, picker.Bottom}, {0, 0}, {picker.Left - 1, picker.Top}, {picker.Left, picker.Top - 1}} {
						if _, _, ok := dz.dropTarget(p.x, p.y); ok {
							t.Fatal("blank dispatched", p)
						}
					}
					for i, s := range dz.slots {
						b := s.bounds
						if b.Left < picker.Left || b.Top <= 0 || b.Right > picker.Right || b.Bottom >= picker.Top || b.Right <= b.Left || b.Bottom <= b.Top {
							t.Fatal(b, box)
						}
						if dz.hitTestSlot((b.Left+b.Right)/2, (b.Top+b.Bottom)/2) != i || dz.hitTestSlot(b.Left, b.Top) != -1 || dz.hitTestSlot(b.Right, (b.Top+b.Bottom)/2) != -1 {
							t.Fatal("incorrect hit box", i, b)
						}
						if i == 0 && (n == 1 || primary) && (b.Left != picker.Left || b.Right != picker.Right) {
							t.Fatal("not a wide card")
						}
						if i > 0 && primary && b.Top <= dz.slots[0].bounds.Bottom {
							t.Fatal("secondary not below default")
						}
						if i > 0 && (!primary || i > 1) {
							prev := dz.slots[i-1].bounds
							if prev.Right-prev.Left != b.Right-b.Left || prev.Bottom-prev.Top != b.Bottom-b.Top {
								t.Fatal("unequal cards")
							}
						}
					}
				}
			}
		}
	}
}

func TestDropZoneOfflineAndEmptyPicker(t *testing.T) {
	st := MenuState{DefaultID: "offline", Targets: []TargetOption{
		{DeviceID: "offline", Allowed: config.Direct, LANFound: true},
		{DeviceID: "lanOnly", Allowed: config.Local, Online: true},
		{DeviceID: "blocked", Online: true, LANFound: true},
		{DeviceID: "  ", Allowed: config.Local, LANFound: true},
	}}
	dz := dropZoneOverlay{slots: dropSlots(st), dpi: 96}
	box, picker := dropLayout(rect{0, 0, 1280, 720}, 96, dz.slots)
	dz.picker = picker
	if len(dz.slots) != 0 || box.Bottom-box.Top > 48 {
		t.Fatal("expected only a small strip")
	}
	for x := int32(0); x < picker.Left; x++ {
		if _, _, ok := dz.dropTarget(x, 20); ok {
			t.Fatal("empty hint dispatched")
		}
	}
	if id, v, ok := dz.dropTarget(180, 20); !ok || id != "" || v != 0 {
		t.Fatal("picker not reachable")
	}
	st.Targets[1].LANFound = true
	if slots := dropSlots(st); len(slots) != 1 || slots[0].primary || slots[0].number != 2 {
		t.Fatal("single fallback must not be default")
	}
}

func TestDropZoneIdentityAndStability(t *testing.T) {
	st := MenuState{GroupGeneration: 9, DefaultID: "c", Targets: []TargetOption{
		{DeviceID: "a", Name: "Phone", Number: 1, PeerVersion: 5, Allowed: config.Local, LANFound: true},
		{DeviceID: "b", Name: "Phone", Number: 2, PeerVersion: 6, Allowed: config.Local, LANFound: true},
		{DeviceID: "c", Name: "Phone", Number: 3, PeerVersion: 7, Allowed: config.Local, LANFound: true},
	}}
	dz := dropZoneOverlay{slots: dropSlots(st), group: st.GroupGeneration, dpi: 96}
	_, dz.picker = dropLayout(rect{0, 0, 1280, 720}, 96, dz.slots)
	initial := slices.Clone(dz.slots)
	check := func(i int, id string, version uint64, ok bool) {
		t.Helper()
		b := initial[i].bounds
		if got, v, hit := dz.dropTarget((b.Left+b.Right)/2, (b.Top+b.Bottom)/2); got != id || v != version || hit != ok {
			t.Fatalf("slot %d: version=%d hit=%t", i, v, hit)
		}
	}
	st.Targets[1].LANFound = false
	if !dz.refreshSlots(st) || dz.slots[2].label() != "已离线" {
		t.Fatal("not marked offline")
	}
	check(2, "b", 6, true)
	st.Targets[1].LANFound = true
	if !dz.refreshSlots(st) || !slices.Equal(dz.slots, initial) {
		t.Fatal("recovery changed the snapshot")
	}
	st.Targets = slices.Delete(st.Targets, 1, 2)
	st.Targets[1].Number = 2
	st.DefaultID = "a"
	dz.refreshSlots(st)
	check(2, "", 0, false)
	check(0, "c", 7, true)
	check(1, "a", 5, true)
	if dz.slots[0] != initial[0] || dz.slots[1] != initial[1] || dz.slots[2].bounds != initial[2].bounds || !dz.slots[2].disabled || dz.slots[2].offline {
		t.Fatal("removal moved or repurposed a card")
	}
	if next := dropSlots(st); len(next) != 2 || next[1].deviceID != "c" || next[1].number != 2 || !next[0].primary {
		t.Fatal("incorrect new snapshot")
	}
	// Same ID removed and re-added entirely between two observations.
	st.Targets[1].PeerVersion++
	dz.refreshSlots(st)
	check(0, "", 0, false)
	st.Targets[1].PeerVersion--
	dz.refreshSlots(st)
	check(0, "", 0, false)
	st.GroupGeneration++
	dz.refreshSlots(st)
	check(1, "", 0, false)
	if _, _, ok := dz.dropTarget(125, dz.picker.Top+10); ok {
		t.Fatal("stale picker still active")
	}
}

func TestDropZoneDeviceOverrides(t *testing.T) {
	st := MenuState{DefaultID: "a", DefaultAllowed: config.Local, Targets: []TargetOption{
		{DeviceID: "a", Number: 10, Allowed: config.Direct, Online: true},
		{DeviceID: "b", Number: 8, Allowed: config.Direct, Online: true},
		{DeviceID: "c", Number: 4, Allowed: config.Local, LANFound: true},
		{DeviceID: "d", Number: 3, Allowed: config.Direct, Online: true},
		{DeviceID: "e", Number: 6, Allowed: config.Relay, Online: true},
	}}
	before := slices.Clone(st.Targets)
	slots := dropSlots(st)
	if len(slots) != 4 || !slots[0].primary || slots[0].number != 10 || slots[0].label() != "默认" || slots[1].number != 3 || slots[2].number != 4 || slots[3].number != 6 || !slices.Equal(st.Targets, before) {
		t.Fatal("default then fixed ascending numbers")
	}
	st.Targets[0].Online = false
	if next := dropSlots(st); len(next) != 4 || next[0].primary || next[0].number != 3 || next[3].number != 8 {
		t.Fatal("offline default reserved a spot")
	}
}
