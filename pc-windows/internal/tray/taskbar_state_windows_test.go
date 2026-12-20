package tray

import (
	"math"
	"runtime"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
	"time"

	"airclip/pc-windows/internal/transfer"
)

func TestTaskbarAggregate(t *testing.T) {
	type row = transfer.TaskbarSample
	const color = "#4599CC"
	head := row{Group: 1, Sending: true, Bytes: 20, Size: 100}
	tail := row{Group: 1, Sending: true, Queued: true, Size: 200}
	done := row{Group: 1, Sending: true, Done: true, Bytes: 100, Size: 100}
	old := row{Group: 3, Done: true, Bytes: 1000, Size: 1000}
	rx := row{Group: 2, Bytes: 300, Size: 600}
	check := func(scope string, waiting bool, state string, percent int, rows ...row) {
		t.Helper()
		got := TaskbarProgress(rows, waiting, scope, color)
		if got.State != state || got.Percent != percent || state != "" && got.Color != color {
			t.Fatalf("%s: %+v want %s/%d", scope, got, state, percent)
		}
	}
	check("all", false, "", 0, old, done)
	check("all", true, "waiting", 0, old, done)
	check("receive", true, "", 0, head, done)
	check("send", true, "waiting", 0, rx)
	check("all", false, "running", 42, head, tail, done, rx, old)
	check("send", false, "running", 30, head, tail, done, rx, old)
	check("receive", false, "running", 50, head, tail, done, rx, old)
	head.Paused = true
	check("send", true, "paused", 30, head, tail, done, rx)
	check("all", false, "running", 42, head, tail, done, rx)
	head.Paused = false
	head.Reconnecting = true
	check("send", false, "reconnecting", 30, head, tail, done)
	rx.Reconnecting = true
	check("all", false, "reconnecting", 42, head, tail, done, rx)
	check("all", false, "running", 0, row{Size: -1, Bytes: 1234})
	check("all", false, "running", 50, row{Bytes: math.MaxInt64, Size: math.MaxInt64}, row{Size: math.MaxInt64})
	check("all", false, "running", 99, row{Group: 3, Gap: true}, old)
	check("all", false, "running", 100, row{Bytes: 201, Size: 200})
}

func TestTaskbarPreviewUsesHiddenProxy(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	a := NewApp(Callbacks{OnTransfers: func() { t.Error("preview triggered navigation") }})
	a.hInst, _, _ = procGetModuleHandleW.Call(0)
	class, _ := windows.UTF16PtrFromString("STATIC")
	a.hWnd, _, _ = procCreateWindowExW.Call(wsExToolWindow, uintptr(unsafe.Pointer(class)), 0, wsPopup, 0, 0, 1, 1, 0, 0, a.hInst, 0)
	if a.hWnd == 0 {
		t.Fatal("test queue unavailable")
	}
	defer procDestroyWindow.Call(a.hWnd)
	p := &a.panel
	p.init(a)
	defer p.destroy()
	var bounds rect
	ok, _, _ := modUser32.NewProc("GetWindowRect").Call(p.handle, uintptr(unsafe.Pointer(&bounds)))
	visible, _, _ := modUser32.NewProc("IsWindowVisible").Call(p.handle)
	if ok == 0 || !p.isProxy() || visible != 0 || bounds.Right-bounds.Left > 1 || bounds.Bottom-bounds.Top > 1 || p.capacity != 0 {
		t.Fatalf("proxy allocated a panel: %+v, visible %d, capacity %d", bounds, visible, p.capacity)
	}
	p.ring(55)
	if p.icon == 0 || p.sendThumbnail(31<<16|32) || p.sendThumbnail(32<<16|31) {
		t.Fatal("missing ring or oversized thumbnail")
	}
	// Check the bitmap sent to DWM without manufacturing a shell request.
	var copyHandle uintptr
	getObject := modGdi32.NewProc("GetObjectW")
	if !withRingBitmap(p.icon, func(h uintptr) bool {
		copyHandle = h
		var bitmap struct {
			kind, width, height, stride int32
			planes, bits                uint16
			data                        uintptr
		}
		n, _, _ := getObject.Call(h, unsafe.Sizeof(bitmap), uintptr(unsafe.Pointer(&bitmap)))
		return n != 0 && bitmap.width == 32 && bitmap.height == 32 && bitmap.bits == 32
	}) {
		t.Fatal("invalid DWM ring bitmap")
	}
	var raw [32]byte
	if n, _, _ := getObject.Call(copyHandle, unsafe.Sizeof(raw), uintptr(unsafe.Pointer(&raw[0]))); n != 0 {
		t.Fatal("copied bitmap still allocated after use")
	}
	p.opened = true
	if p.isProxy() || p.sendThumbnail(120<<16|120) {
		t.Fatal("overrode explicit legacy panel")
	}
	p.opened = false
	a.cb.OnTransfers = nil
	if p.isProxy() {
		t.Fatal("legacy-only application treated as a transfer button")
	}
}

func TestTaskbarActivationRoutesToAll(t *testing.T) {
	called := make(chan struct{}, 2)
	a := NewApp(Callbacks{OnTransfers: func() { called <- struct{}{} }})
	// Use a hidden window for the UI message queue, never show a shell button.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	class, _ := windows.UTF16PtrFromString("STATIC")
	a.hWnd, _, _ = procCreateWindowExW.Call(wsExToolWindow, uintptr(unsafe.Pointer(class)), 0, wsPopup, 0, 0, 1, 1, 0, 0, 0, 0)
	if a.hWnd == 0 {
		t.Fatal("test queue unavailable")
	}
	defer procDestroyWindow.Call(a.hWnd)
	a.panel.app = a
	if !a.panel.activateTransfer() || len(a.pendingActions) != 0 {
		t.Fatal("idle activation")
	}
	a.panel.active = true
	if !a.panel.activateTransfer() || len(a.pendingActions) != 1 {
		t.Fatal("activation not queued")
	}
	if !a.panel.activateTransfer() || a.panel.opened || len(a.pendingActions) != 1 {
		t.Fatal("duplicate click")
	}
	a.panel.active = false // the transfer may finish before the UI processes the click
	a.drainUIActions()
	select {
	case <-called:
	case <-time.After(time.Second):
		t.Fatal("missing all-transfers callback")
	}
	if a.panel.opened || a.panel.pending {
		t.Fatal("legacy panel opened")
	}
}
