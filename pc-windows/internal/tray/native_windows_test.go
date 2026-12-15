package tray

import (
	"golang.org/x/sys/windows"
	"runtime"
	"testing"
	"unsafe"
)

func TestNativeProgressAndDragProbe(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	a := NewApp(Callbacks{})
	a.hInst, _, _ = procGetModuleHandleW.Call(0)
	class, _ := windows.UTF16PtrFromString("STATIC")
	a.hWnd, _, _ = procCreateWindowExW.Call(wsExToolWindow, uintptr(unsafe.Pointer(class)), 0, wsPopup, 0, 0, 1, 1, 0, 0, a.hInst, 0)
	if a.hWnd == 0 {
		t.Skip("interactive desktop unavailable")
	}
	defer procDestroyWindow.Call(a.hWnd)
	cleanup := initDragProbe(a)
	defer cleanup()
	if dragProbe.hwnd == 0 {
		t.Fatal("OLE target did not register")
	}
	a.panel.init(a)
	defer a.panel.destroy()
	if a.panel.handle == 0 || a.panel.capacity < 1 {
		t.Fatal("panel creation failed")
	}
	a.panel.ring(55)
	h, _, _ := sendWindowMessage.Call(a.panel.handle, 0x7f, 1, 0)
	if h == 0 || h != a.panel.icon {
		t.Fatal("icon not installed")
	}
}
