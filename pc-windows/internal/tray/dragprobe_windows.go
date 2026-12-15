package tray

import (
	"airclip/pc-windows/internal/config"
	"golang.org/x/sys/windows"
	"syscall"
	"unsafe"
)

func registerKey(h, id uintptr, key string) bool {
	spec, err := config.ParseHotkey(key)
	if err != nil || spec.IsMouse() {
		return false
	}
	mods := uintptr(modNoRepeat)
	if spec.Ctrl {
		mods |= modControl
	}
	if spec.Shift {
		mods |= modShift
	}
	if spec.Alt {
		mods |= modAlt
	}
	r, _, _ := procRegisterHotKey.Call(h, id, mods, uintptr(spec.VKCode))
	return r != 0
}

// A short-lived, non-activating OLE drop target verifies the actual data format
// before we reveal the panel. It never accepts a drop or reads file contents.
var ole32 = windows.NewLazySystemDLL("ole32.dll")
var dragProbe struct {
	vt          *[7]uintptr
	hwnd, owner uintptr
	left        int
}

const probeTimer = 31
const wmFileDrag = wmApp + 10

func initDragProbe(a *App) func() {
	hr, _, _ := ole32.NewProc("OleInitialize").Call(0)
	if int32(hr) < 0 {
		return func() {}
	}
	name, _ := windows.UTF16PtrFromString("STATIC")
	h, _, _ := procCreateWindowExW.Call(wsExNoActivate|wsExTopmost|wsExToolWindow|wsExLayered, uintptr(unsafe.Pointer(name)), 0, wsPopup, 0, 0, 0, 0, 0, 0, a.hInst, 0)
	dragProbe.owner = a.hWnd
	dragProbe.vt = &[7]uintptr{
		syscall.NewCallback(func(self uintptr, iid *windows.GUID, out *uintptr) uintptr {
			*out = 0
			if (*iid == windows.GUID{Data4: [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}}) || (*iid == windows.GUID{Data1: 0x122, Data4: [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}}) {
				*out = self
				return 0
			}
			return 0x80004002
		}),
		syscall.NewCallback(func(self uintptr) uintptr { return 2 }), syscall.NewCallback(func(self uintptr) uintptr { return 1 }),
		syscall.NewCallback(func(self uintptr, data unsafe.Pointer, keys, pt uintptr, effect *uint32) uintptr {
			*effect = 0
			format := struct {
				cf     uint16
				device uintptr
				aspect uint32
				index  int32
				medium uint32
			}{15, 0, 1, -1, 1}
			hr, _, _ := syscall.SyscallN(comSlot(data, 5), uintptr(data), uintptr(unsafe.Pointer(&format)))
			procPostMessageW.Call(dragProbe.owner, wmFileDrag, hr, 0)
			return 0
		}),
		syscall.NewCallback(func(self, keys, pt uintptr, effect *uint32) uintptr { *effect = 0; return 0 }),
		syscall.NewCallback(func(self uintptr) uintptr { return 0 }),
		syscall.NewCallback(func(self, data, keys, pt uintptr, effect *uint32) uintptr { *effect = 0; return 0 }),
	}
	if h != 0 {
		procSetLayeredWindowAttrs.Call(h, 0, 1, lwaAlpha)
		hr, _, _ = ole32.NewProc("RegisterDragDrop").Call(h, uintptr(unsafe.Pointer(&dragProbe)))
		if hr == 0 {
			dragProbe.hwnd = h
		}
	}
	return func() {
		if dragProbe.hwnd != 0 {
			ole32.NewProc("RevokeDragDrop").Call(h)
		}
		if h != 0 {
			procDestroyWindow.Call(h)
		}
		dragProbe.hwnd = 0
		ole32.NewProc("OleUninitialize").Call()
	}
}
func stopDragProbe() {
	procKillTimer.Call(dragProbe.owner, probeTimer)
	dragProbe.left = 0
	if dragProbe.hwnd != 0 {
		procShowWindow.Call(dragProbe.hwnd, swHide)
	}
}
func moveDragProbe(a *App) {
	if !a.mouseHook.btnDown || dragProbe.left <= 0 || dragProbe.hwnd == 0 {
		stopDragProbe()
		return
	}
	dragProbe.left--
	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetWindowPos.Call(dragProbe.hwnd, hwndTopmost, uintptr(pt.x-32), uintptr(pt.y-32), 64, 64, swpNoActivate|swpShowWindow)
}
