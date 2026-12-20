package main

import (
	"bytes"
	"fmt"
	"image"
	"os"
	"runtime"
	"testing"
	"unsafe"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"golang.org/x/sys/windows"
)

// Isolate real focus changes on a private, non-input desktop. The desktop
// is never shown or switched to. Only the locked test thread is attached.
func privateChannel(t *testing.T) *channelDialog {
	t.Helper()
	runtime.LockOSThread()
	t.Cleanup(runtime.UnlockOSThread)
	original, _, _ := channelUser.NewProc("GetThreadDesktop").Call(uintptr(windows.GetCurrentThreadId()))
	name, _ := windows.UTF16PtrFromString(fmt.Sprintf("AirClipDialogTest-%d-%d", os.Getpid(), windows.GetCurrentThreadId()))
	desk, _, err := channelUser.NewProc("CreateDesktopW").Call(uintptr(unsafe.Pointer(name)), 0, 0, 0, 0x83, 0)
	if desk == 0 || original == 0 {
		t.Fatalf("isolated desktop: %v", err)
	}
	t.Cleanup(func() { channelUser.NewProc("CloseDesktop").Call(desk) })
	attach := func(desktop uintptr) {
		if ok, _, err := channelUser.NewProc("SetThreadDesktop").Call(desktop); ok == 0 {
			t.Fatalf("test desktop attachment: %v", err)
		}
	}
	attach(desk)
	t.Cleanup(func() { attach(original) })
	done := make(chan struct{})
	close(done) // WM_TIMER terminates a sequence of test messages without refreshing.
	d := &channelDialog{done: done}
	t.Cleanup(d.destroy)
	if !d.createHidden() {
		t.Fatal("hidden dialog")
	}
	return d
}

func postChannel(t *testing.T, window, message, key, data uintptr) {
	t.Helper()
	if ok, _, err := channelUser.NewProc("PostMessageW").Call(window, message, key, data); ok == 0 {
		t.Fatal(err)
	}
}

func TestDev22ChannelFocus(t *testing.T) {
	d := privateChannel(t)
	peer := protocol.DeviceInfo{DeviceID: "mock-peer-1664c8", Name: "小米 15", Platform: "android"}
	o := sendOffer{ID: "1", Target: peer.Name + " · " + peer.Hint(), platform: peer.Platform, Detail: "1 件 · 1.0 KB", CanWAN: true, Online: true, WANMask: config.Relay}
	offline := o
	offline.Online, offline.CanStore = false, true
	for _, dpi := range []uintptr{96, 120, 144, 192, 240} {
		for _, dark := range []bool{false, true} {
			for i, v := range []channelView{channelModel(o), channelModel(offline), pullChannelModel(peer)} {
				v.dark = dark
				name := fmt.Sprintf("%s-%t-%d", []string{"send", "store", "pull"}[i], dark, dpi)
				if !d.render(v, dpi) {
					t.Fatal(name)
				}
				channelUser.NewProc("SetFocus").Call(d.cancel)
				capture := func(mode string, want uintptr, ring bool) *image.RGBA {
					t.Helper()
					if focus, _, _ := channelUser.NewProc("GetFocus").Call(); focus != want || d.keyboardFocus != ring {
						t.Fatalf("%s %s focus=%x want=%x keyboard=%t", name, mode, focus, want, d.keyboardFocus)
					}
					img := captureChannel(t, d, "focus-"+name+"-"+mode)
					for _, button := range []uintptr{d.cancel, d.confirm} {
						checkChannelButton(t, d, img, button, ring && button == want)
					}
					return img
				}
				first := capture("initial", d.cancel, false)
				input := func(h, msg, w uintptr) {
					postChannel(t, h, msg, w, 0)
					postChannel(t, d.hwnd, 0x113, 0, 0)
					d.loop()
				}
				input(d.cancel, 0x100, 9)
				capture("tab-confirm", d.confirm, true)
				input(d.confirm, 0x100, 9)
				capture("tab-cancel", d.cancel, true)
				channelUser.NewProc("SetFocus").Call(0)
				blur := capture("blur", 0, true)
				if !bytes.Equal(first.Pix, blur.Pix) {
					t.Fatalf("%s focus ring survived blur", name)
				}
				channelUser.NewProc("SetFocus").Call(d.cancel)
				postChannel(t, d.cancel, 0x201, 1, 0xa000a)
				input(d.cancel, 0x202, 0) // release inside the same control
				mouse := capture("mouse", d.cancel, false)
				if !bytes.Equal(first.Pix, mouse.Pix) {
					t.Fatalf("%s first and mouse focus differ", name)
				}
			}
		}
	}
}

func TestDev22ChannelEscape(t *testing.T) {
	for _, offer := range []sendOffer{
		{ID: "online", CanWAN: true, Online: true, WANMask: config.Relay},
		{ID: "offline", CanStore: true},
	} {
		t.Run(offer.ID, func(t *testing.T) {
			d := privateChannel(t)
			stopped := false
			w := &sendSelection{offer: offer, choice: make(chan int, 1), stop: func() { stopped = true }}
			d.q, d.w = &windowsSends{pending: w}, w
			if !d.render(channelModel(offer), 96) {
				t.Fatal("render")
			}
			channelUser.NewProc("SetFocus").Call(d.confirm)
			postChannel(t, d.confirm, 0x100, 13, 0)
			postChannel(t, d.confirm, 0x100, 27, 0)
			postChannel(t, d.hwnd, 0x113, 0, 0)
			d.loop()
			if !stopped || d.q.pending != nil || len(w.choice) != 1 || <-w.choice != 0 || d.pressedID != "" {
				t.Fatal("Esc did not consume the visible offer as cancel")
			}
		})
	}
}

func TestDev22ChannelInput(t *testing.T) {
	type event struct{ message, key, data uintptr }
	enter, up, space, spaceUp := event{0x100, 13, 0}, event{0x101, 13, 0}, event{0x100, 32, 0}, event{0x101, 32, 0}
	mouse, click := event{0x201, 1, 0xa000a}, event{0x202, 0, 0xa000a}
	for _, tc := range []struct {
		name  string
		allow bool
		keys  []event
	}{
		{"enter", true, []event{enter, up}},
		{"space", true, []event{space, spaceUp}},
		{"click", true, []event{mouse, click}},
		{"escape", false, []event{enter, {0x100, 27, 0}, up}},
		{"down only", false, []event{enter}},
		{"up only", false, []event{up}},
		{"mismatch", false, []event{space, up, spaceUp}},
		{"mouse then key", false, []event{mouse, up}},
		{"key then mouse", false, []event{enter, click}},
		{"tab while held", false, []event{enter, {0x100, 9, 0}, up}},
		{"repeat only", false, []event{{0x100, 13, 1 << 30}, up}},
		{"drag outside", false, []event{mouse, {0x202, 0, 0xffff}}},
		{"unfocused", false, []event{enter, up}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := privateChannel(t)
			d.pull = pullChannelModel(protocol.DeviceInfo{DeviceID: "mock-peer-1664c8", Name: "小米 15", Platform: "android"})
			if !d.render(d.pull, 96) {
				t.Fatal("render")
			}
			if tc.name != "unfocused" {
				channelUser.NewProc("SetFocus").Call(d.confirm)
			}
			for _, k := range tc.keys {
				postChannel(t, d.confirm, k.message, k.key, k.data)
			}
			postChannel(t, d.hwnd, 0x113, 0, 0)
			d.loop()
			if d.approved != tc.allow {
				t.Fatalf("approved=%t, want=%t", d.approved, tc.allow)
			}
		})
	}
}

func checkChannelButton(t *testing.T, d *channelDialog, img *image.RGBA, button uintptr, ring bool) {
	t.Helper()
	px := func(n int) int { return (n*int(d.dpi) + 48) / 96 }
	left, width, face := px(21), px(132), d.button
	if button == d.confirm {
		left, width, face = px(165), px(186), d.accent
	}
	at := func(x, y int) uintptr {
		c := img.RGBAAt(left+x, px(196)+y)
		return uintptr(c.R) | uintptr(c.G)<<8 | uintptr(c.B)<<16
	}
	edge, gap := face, face
	if ring {
		edge, gap = d.accent, d.background
	}
	if at(0, 0) != d.background || at(px(12), 0) != edge || at(width/2, px(2)) != gap || at(width/2, px(4)) != face {
		t.Fatalf("dpi=%d dark=%t ring=%t top=%x gap=%x face=%x", d.dpi, d.view.dark, ring, at(px(12), 0), at(width/2, px(2)), at(width/2, px(4)))
	}
	mixed := 0
	for y := 0; y < px(12); y++ {
		for x := 0; x < px(12); x++ {
			p := at(x, y)
			if p != d.background && p != face && p != edge {
				mixed++
			}
			if p != at(width-1-x, y) || p != at(x, px(43)-1-y) {
				t.Fatal("asymmetric rounded corners")
			}
		}
	}
	if mixed < px(6) {
		t.Fatalf("missing antialiasing: %d", mixed)
	}
	for y := px(5); y < px(38); y++ {
		for x := px(14); x < px(30); x++ {
			if at(x, y) != face {
				t.Fatalf("unexpected inner focus border at %d,%d", x, y)
			}
		}
	}
}
