package tray

import (
	"airclip/pc-windows/internal/config"
	"runtime"
	"strings"
	"testing"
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
		dz.setFonts(dpi)
		if dz.fontTitle == 0 || dz.fontDevice == 0 || dz.fontSub == 0 {
			t.Fatal("font creation")
		}
		old, _, _ := procSelectObject.Call(dc, dz.fontDevice)
		var name, sub rect
		drawWinText(dc, "Xiaomi 24129PN74C", &name, dtSingleLine|0x400)
		procSelectObject.Call(dc, dz.fontSub)
		drawWinText(dc, "局域网已发现", &sub, dtSingleLine|0x400)
		procSelectObject.Call(dc, old)
		slots := make([]dropSlot, 2)
		dropLayout(rect{0, 0, 1920, 1080}, dpi, name.Right, slots)
		b := slots[0].bounds
		if name.Right <= 0 || sub.Right <= 0 || max(name.Right, sub.Right) > b.Right-b.Left-dz.px(24) {
			t.Fatalf("dpi=%d name=%v sub=%v card=%v", dpi, name, sub, b)
		}
		t.Logf("dpi=%d name=%d subtitle=%d card=%dx%d", dpi, name.Right, sub.Right, b.Right-b.Left, b.Bottom-b.Top)
	}
}

func TestDropZoneScalingAndHitTests(t *testing.T) {
	for _, dpi := range []int32{96, 120, 144, 192} {
		for n := 1; n <= 4; n++ {
			for _, width := range []int32{scale(202, dpi), scale(1100, dpi)} {
				for _, work := range []rect{{-1920, 0, 0, 1040}, {0, -720, 1280, 0}, {0, 0, 900, 1440}} {
					dz := dropZoneOverlay{slots: make([]dropSlot, n)}
					box := dropLayout(work, dpi, width, dz.slots)
					if box.Left < work.Left || box.Top < work.Top || box.Right > work.Right || box.Bottom > work.Bottom {
						t.Fatal(work, box, dpi, n)
					}
					for i, s := range dz.slots {
						b := s.bounds
						if b.Left < 0 || b.Top < 0 || b.Right > box.Right-box.Left || b.Bottom > box.Bottom-box.Top || b.Right <= b.Left || b.Bottom <= b.Top {
							t.Fatal(b, box)
						}
						if dz.hitTestSlot((b.Left+b.Right)/2, (b.Top+b.Bottom)/2) != i || dz.hitTestSlot(b.Right, b.Top) != -1 {
							t.Fatal("incorrect hit box", i, b)
						}
					}
				}
			}
		}
	}
}

func TestDropZoneDeviceOverrides(t *testing.T) {
	local := TargetOption{DeviceID: "local", Online: true, Allowed: config.Local}
	remote := TargetOption{DeviceID: "remote", Name: "Phone", Online: true, LANFound: true, Allowed: config.Direct | config.Relay}
	st := MenuState{DefaultAllowed: config.Local, Targets: []TargetOption{local, remote}}
	if slots := dropSlots(st); len(slots) != 1 || slots[0].deviceID != "remote" || slots[0].subtitle() != "公网在线" {
		t.Fatalf("device override ignored: %+v", slots)
	}
	remote.Online = false
	st.Targets = []TargetOption{remote}
	if slots := dropSlots(st); len(slots) != 1 || slots[0].fallback != "Phone" {
		t.Fatalf("relay fallback missing: %+v", slots)
	}
	st.Targets[0].Allowed = config.Direct
	st.DefaultID = "remote"
	if slots := dropSlots(st); len(slots) != 1 || slots[0].subtitle() != "等待设备上线" {
		t.Fatalf("direct-only peer must not offer relay: %+v", slots)
	}
}

func TestDropZoneIdentityAndStability(t *testing.T) {
	a := TargetOption{Name: "Xiaomi 24129PN74C", DeviceID: "phone-123456", Online: true, Allowed: config.Local|config.Direct|config.Relay}
	b := TargetOption{Name: a.Name, DeviceID: "phone-654321", Online: true, Allowed: config.Local|config.Direct|config.Relay}
	dz := dropZoneOverlay{slots: dropSlots(MenuState{Targets: []TargetOption{a, b}})}
	box := dropLayout(rect{0, 0, 1920, 1080}, 96, 218, dz.slots)
	if box.Right-box.Left < 600 || box.Bottom-box.Top < 170 {
		t.Fatal(box)
	}
	bounds := dz.slots[0].bounds
	b.LANFound = true
	dz.refreshSlots(MenuState{Targets: []TargetOption{b, a}})
	if dz.slots[0].bounds != bounds || dz.slots[0].deviceID != a.DeviceID || !strings.Contains(dz.slots[1].subtitle(), "局域网已发现") {
		t.Fatal(dz.slots)
	}
	a.Online = false
	b.Online = false
	if slots := dropSlots(MenuState{Targets: []TargetOption{b, a}}); len(slots) != 1 || slots[0].deviceID != b.DeviceID {
		t.Fatal(slots)
	}
	b.LANFound = false
	dz.slots = dropSlots(MenuState{Targets: []TargetOption{a, b}})
	if len(dz.slots) != 1 || dz.slots[0].deviceID != "" {
		t.Fatal("conflicting offline history")
	}
	b.LANFound = true
	dz.refreshSlots(MenuState{Targets: []TargetOption{b, a}})
	if dz.slots[0].deviceID != b.DeviceID {
		t.Fatal("fresh peer not displayed")
	}
}
