package main

import (
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unsafe"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

func TestDev21ChannelHeader(t *testing.T) {
	peer := protocol.DeviceInfo{DeviceID: "mock-peer-1664c8", Name: "Xiaomi 24129PN74C", Platform: "android", Online: true}
	w := &sendSelection{peer: peer.DeviceID, auth: config.Config{ServerURL: "http://127.0.0.1"}}
	q := windowsSends{pending: w}
	for _, label := range []string{peer.Name, "A & B · …123456 · " + strings.Repeat("长设备名", 15)} {
		peer.Name = label
		q.publish(w, peer, false)
		v := channelModel(w.offer)
		if v.peer != label || v.hint != "…1664c8" || v.platform != "android" || v.choice != explicitWAN || strings.Contains(v.peer, peer.DeviceID) {
			t.Fatal(v)
		}
	}
}

func TestDev21ChannelGestures(t *testing.T) {
	peer := protocol.DeviceInfo{DeviceID: "mock-peer-1664c8", Name: "Xiaomi 24129PN74C\x00\u202e", Platform: "android"}
	pull := pullChannelModel(peer)
	if pull.peer != "Xiaomi 24129PN74C" || pull.detail != "Android  ·  …1664c8" || pull.action != "使用公网拉取" || pull.choice != 0 {
		t.Fatal(pull)
	}
	for _, tc := range []struct {
		press        string
		release      uintptr
		close, allow bool
	}{
		{"old", 102, false, false}, {pull.id, 101, false, false}, {pull.id, 102, true, true},
	} {
		d := channelDialog{pull: pull, view: pull, cancel: 101, confirm: 102, pressedID: tc.press, pressedButton: 102}
		if d.release(tc.release) != tc.close || d.approved != tc.allow || d.release(tc.release) {
			t.Fatal(tc)
		}
	}
	d := channelDialog{pull: pull, view: pull, cancel: 101, confirm: 102, pressedID: pull.id, pressedButton: 101}
	if !d.release(d.cancel) || d.approved {
		t.Fatal("cancel should close and deny")
	}
}

// The real dialog remains hidden while its child controls are rendered.
// WM_PRINT includes PRF_NONCLIENT. Apply the actual HWND region to a private
// memory DIB because the DC has no desktop compositor to mask rounded corners.
func TestDev21ChannelWholeWindow(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	d := &channelDialog{}
	defer d.destroy()
	if !d.createHidden() {
		t.Fatal("create hidden native dialog")
	}
	peer := protocol.DeviceInfo{DeviceID: "mock-peer-1664c8", Name: "Xiaomi 24129PN74C", Platform: "android"}
	online := sendOffer{ID: "1", Target: peer.Name + " · " + peer.Hint(), platform: peer.Platform, Detail: "1 件 · 1.0 KB", CanWAN: true, Online: true, WANMask: config.Relay}
	offline := sendOffer{ID: "2", Target: "书房电脑 · …1664c8", platform: "windows", Detail: online.Detail, CanStore: true, WANMask: config.Relay}
	tablet := peer
	tablet.Name = "小米平板 · " + strings.Repeat("长名称", 15)
	for _, dpi := range []uintptr{96, 144, 240} {
		for _, dark := range []bool{true, false} {
			for i, v := range []channelView{channelModel(online), channelModel(offline), pullChannelModel(peer), pullChannelModel(tablet)} {
				v.dark = dark
				if !d.render(v, dpi) {
					t.Fatal("render", dpi)
				}
				name := fmt.Sprintf("%s-%t-%d", []string{"send", "store", "pull", "tablet"}[i], dark, dpi)
				captureChannel(t, d, name)
			}
		}
	}
}

func captureChannel(t *testing.T, d *channelDialog, name string) *image.RGBA {
	t.Helper()
	var outer, client channelRect
	channelUser.NewProc("GetWindowRect").Call(d.hwnd, uintptr(unsafe.Pointer(&outer)))
	channelUser.NewProc("GetClientRect").Call(d.hwnd, uintptr(unsafe.Pointer(&client)))
	width, height := outer.right-outer.left, outer.bottom-outer.top
	style, _, _ := channelUser.NewProc("GetWindowLongPtrW").Call(d.hwnd, ^uintptr(15))
	if style&(0x10000000|0x00c00000|0x00040000|0x80) != 0 || client != (channelRect{0, 0, width, height}) || width != 372*int32(d.dpi)/96 || height != 260*int32(d.dpi)/96 {
		t.Fatalf("%s visible or system frame style=%#x window=%v client=%v", name, style, outer, client)
	}
	rgn, _, _ := channelGDI.NewProc("CreateRectRgn").Call(0, 0, 0, 0)
	defer channelGDI.NewProc("DeleteObject").Call(rgn)
	if kind, _, _ := channelUser.NewProc("GetWindowRgn").Call(d.hwnd, rgn); kind != 3 {
		t.Fatal("round region", kind)
	}
	for _, p := range [][3]int32{{0, 0, 0}, {width - 1, 0, 0}, {0, height - 1, 0}, {width - 1, height - 1, 0}, {0, height / 2, 1}, {width - 1, height / 2, 1}, {width / 2, 0, 1}, {width / 2, height - 1, 1}} {
		if inside, _, _ := channelGDI.NewProc("PtInRegion").Call(rgn, uintptr(p[0]), uintptr(p[1])); (inside != 0) != (p[2] == 1) {
			t.Fatal("corner or side", p, inside)
		}
	}
	dc, _, _ := channelGDI.NewProc("CreateCompatibleDC").Call(0)
	defer channelGDI.NewProc("DeleteDC").Call(dc)
	header := [11]uint32{40, uint32(width), uint32(-height), 1 | 32<<16}
	var bits unsafe.Pointer
	bitmap, _, _ := channelGDI.NewProc("CreateDIBSection").Call(dc, uintptr(unsafe.Pointer(&header)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bitmap == 0 || bits == nil {
		t.Fatal("memory DIB")
	}
	defer channelGDI.NewProc("DeleteObject").Call(bitmap)
	old, _, _ := channelGDI.NewProc("SelectObject").Call(dc, bitmap)
	defer channelGDI.NewProc("SelectObject").Call(dc, old)
	channelGDI.NewProc("SelectClipRgn").Call(dc, rgn)
	channelUser.NewProc("SendMessageW").Call(d.hwnd, 0x317, dc, 0x1e) // non-client, client, erase, children
	channelGDI.NewProc("GdiFlush").Call()
	img := image.NewRGBA(image.Rect(0, 0, int(width), int(height)))
	for i, p := range unsafe.Slice((*uint32)(bits), int(width*height)) {
		if p != 0 {
			img.SetRGBA(i%int(width), i/int(width), color.RGBA{uint8(p >> 16), uint8(p >> 8), uint8(p), 255})
		}
	}
	if dir := os.Getenv("AIRCLIP_NATIVE_CAPTURE"); dir != "" {
		file, err := os.Create(filepath.Join(dir, name+".png"))
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		if err := png.Encode(file, img); err != nil {
			t.Fatal(err)
		}
	}
	pixel := func(x, y int32) uintptr {
		c := img.RGBAAt(int(x), int(y))
		return uintptr(c.R) | uintptr(c.G)<<8 | uintptr(c.B)<<16
	}
	// Every text row, icon and action has visible ink. The sample name must
	// extend past the previous ten-character limit without hitting the edge.
	px := func(v int32) int32 { return (v*int32(d.dpi) + 48) / 96 }
	for _, box := range []struct {
		left, top, right, bottom int32
		bg                       uintptr
	}{
		{30, 26, 56, 58, d.button}, {79, 19, 351, 44, d.background}, {79, 45, 351, 65, d.background},
		{21, 95, 351, 122, d.background}, {21, 126, 351, 148, d.background}, {21, 149, 351, 171, d.background},
		{45, 200, 125, 234, d.button}, {191, 200, 325, 234, d.accent},
	} {
		last := int32(-1)
		for y := px(box.top); y < px(box.bottom); y++ {
			for x := px(box.left); x < px(box.right); x++ {
				if pixel(x, y) != box.bg {
					last = max(last, x)
				}
			}
		}
		if last < 0 || box.top == 19 && d.view.peer == "Xiaomi 24129PN74C" && (last < px(195) || last >= px(350)) {
			t.Fatalf("%s missing or clipped content %v, last=%d", name, box, last)
		}
	}
	for _, p := range [][2]int32{{0, height / 2}, {width - 1, height / 2}, {width / 2, 0}, {width / 2, height - 1}} {
		if c := pixel(p[0], p[1]); c != d.stroke {
			t.Fatalf("%s edge at %v =%x expected=%x", name, p, c, d.stroke)
		}
	}
	for _, pt := range [][3]uintptr{{10, 10, d.background}, {48, 210, d.button}, {196, 210, d.accent}} {
		if c := pixel(int32(pt[0]*d.dpi/96), int32(pt[1]*d.dpi/96)); c != pt[2] {
			t.Fatalf("%s point %v =%x expected=%x", name, pt, c, pt[2])
		}
	}
	return img
}
