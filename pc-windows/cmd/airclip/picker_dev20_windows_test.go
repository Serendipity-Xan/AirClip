package main

import (
	"runtime"
	"strings"
	"testing"
	"unicode/utf16"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

func TestDev20PickerNamesAndKeys(t *testing.T) {
	for _, source := range []bool{false, true} {
		for _, suffix := range []string{"123456", "abcdef"} {
			rows := []pickerRow{
				{ID: "same-prefix-A-123456", Number: 9, Label: "书房 · 手机", Platform: "android", Online: true},
				{ID: "same-prefix-B-" + suffix, Number: 2, Label: "书房 · 手机", Platform: "windows"},
				{ID: "peer-only", Number: 12, Label: "工作电脑", Platform: "windows"},
			}
			for i := range rows {
				r := &rows[i]
				r.source = source
				if source {
					r.Label += " · " + r.ID
				} else {
					r.Label += " " + r.Platform + " · " + protocol.IDHint(r.ID)
				}
			}
			p := newPickerSnapshot(rows, true)
			if p.rows[0].name != "书房 · 手机" || p.rows[1].name != p.rows[0].name || p.rows[2].name != "工作电脑" || p.rows[2].hint != "" {
				t.Fatal("wrong name presentation")
			}
			if p.rows[0].hint == p.rows[1].hint || len(p.rows[0].hint) != 6 || len(p.rows[1].hint) != 6 || p.keyLabel(2, " + ") != "12" {
				t.Fatal("short ID collision or invalid keycap")
			}
			for i, key := range []uintptr{'9', 0x62} {
				if !strings.Contains(p.line(i), p.rows[i].hint) || p.shortcut(key, 1<<30, true, false) >= 0 {
					t.Fatal("missing hint or repeated key accepted")
				}
				if got, keep := p.result(p.shortcut(key, 0, true, false), false); got != rows[i].ID || keep {
					t.Fatal("wrong full ID or implicit default")
				}
			}
		}
	}
}

func TestDev20PickerIndependentDefaults(t *testing.T) {
	cfg := config.Config{DefaultPullID: "B", DefaultTargetID: "A"}
	live := map[string]pickerPresence{"B": {online: true}}
	for _, source := range []bool{false, true} {
		p := newPickerSnapshot([]pickerRow{
			{ID: "A", Number: 3, source: source, presence: func() map[string]pickerPresence { return live }},
			{ID: "B", Number: 1, source: source},
		}, true)
		live["A"] = pickerPresence{checking: true}
		p.syncRows()
		if p.defaultOffline(cfg) || p.rows[0].status() != "确认中" {
			t.Fatal("pending status reported as offline")
		}
		delete(live, "A")
		p.syncRows()
		p.rows[0].isDefault = p.rows[0].matchesDefault(cfg)
		if p.defaultOffline(cfg) == source || strings.Contains(p.line(0), "默认离线") == source {
			t.Fatal("crossed send/pull defaults")
		}
		live["A"] = pickerPresence{online: true}
		p.syncRows()
		if id, keep := p.result(p.shortcut('1', 0, true, false), false); id != "B" || keep || p.defaultOffline(cfg) {
			t.Fatal("recovery hijacked selection")
		}
		title, option := "选择接收设备", pickerDefaultText
		if source {
			title, option = "选择拉取来源", pickerSourceText
		}
		template := pickerTemplate(title, 2, true)
		labels := string(utf16.Decode(template))
		if template[2]&8 != 0 || template[1]&0xc0 != 0 || !strings.Contains(labels, option) || !strings.Contains(labels, "关闭") || strings.Contains(labels, "知道了") {
			t.Fatal("unexpected frame, topmost style or controls")
		}
	}
}

// Draw to a synthetic bitmap without creating a dialog or accessing the display.
func TestDev20PickerMemoryPaint(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	g := pickerGDI.NewProc
	dc, _, _ := g("CreateCompatibleDC").Call(0)
	defer g("DeleteDC").Call(dc)
	bitmap, _, _ := g("CreateBitmap").Call(1024, 768, 1, 32, 0)
	defer g("DeleteObject").Call(bitmap)
	if dc == 0 || bitmap == 0 {
		t.Fatal("no memory bitmap")
	}
	old, _, _ := pickerSelect.Call(dc, bitmap)
	defer pickerSelect.Call(dc, old)
	pixel := g("GetPixel")
	p := newPickerSnapshot([]pickerRow{
		{ID: "test-1", Label: "卧室手机", Platform: "android", Number: 1},
		{ID: "test-2", Label: "电脑 & 平板", Platform: "windows", Number: 2, Online: true},
		{ID: "test-3", Label: "备用", Number: 3, disabled: true},
	}, true)
	for _, theme := range []string{"light", "dark"} {
		c := pickerPalette(config.Config{Theme: theme})
		for _, scale := range []int32{1, 2} {
			v := pickerView{panel: &p, colors: c, width: 436 * scale, height: 308 * scale, offline: true, hover: 1}
			v.createFonts()
			v.paintFrame(pickerCanvas(dc))
			check := func(x, y int32, want uintptr) {
				t.Helper()
				got, _, _ := pixel.Call(dc, uintptr(x*scale), uintptr(y*scale))
				if got != want {
					t.Fatalf("theme=%s scale=%d pixel=(%d,%d) got=%x want=%x", theme, scale, x, y, got, want)
				}
			}
			check(8, 40, c.bg)
			for i, status := range []uintptr{c.warn, c.online, c.muted} {
				y := 90 + 51*int32(i)
				b := pickerRect{12 * scale, (y - 25) * scale, 424 * scale, (y + 25) * scale}
				v.draw(&pickerDrawItem{id: pickerListID, dc: dc, index: uint32(i), rect: b})
				check(339, y, status)
				check(23, y, c.key)
				if i == 1 {
					check(300, y, c.selected)
					check(97, y, c.accent)
				} else {
					check(300, y, c.bg)
				}
			}
			v.close()
		}
	}
}
