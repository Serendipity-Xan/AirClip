package tray

import (
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"

	"github.com/go-ole/go-ole"
	"github.com/go-ole/go-ole/oleutil"
	"golang.org/x/sys/windows"
)

var foregroundWindow = modUser32.NewProc("GetForegroundWindow")

func windowClass(h uintptr) string {
	var buf [128]uint16
	modUser32.NewProc("GetClassNameW").Call(h, uintptr(unsafe.Pointer(&buf[0])), 128)
	return windows.UTF16ToString(buf[:])
}

// Use the shell view itself. Ctrl+C would corrupt the clipboard and could
// return stale or unrelated data when Explorer doesn't own the foreground.
func selectedFiles(foreground uintptr) []string {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	class := windowClass(foreground)
	desktop := class == "Progman" || class == "WorkerW"
	if !desktop && class != "CabinetWClass" && class != "ExploreWClass" {
		return nil
	}
	if err := ole.CoInitializeEx(0, ole.COINIT_APARTMENTTHREADED); err != nil {
		return nil
	}
	defer ole.CoUninitialize()
	obj, err := oleutil.CreateObject("Shell.Application")
	if err != nil {
		return nil
	}
	defer obj.Release()
	app, err := obj.QueryInterface(ole.IID_IDispatch)
	if err != nil {
		return nil
	}
	defer app.Release()
	v, err := oleutil.CallMethod(app, "Windows")
	if err != nil {
		return nil
	}
	defer v.Clear()
	collection := v.ToIDispatch()
	if collection == nil {
		return nil
	}
	var paths []string
	if desktop {
		// IShellWindows::FindWindowSW(CSIDL_DESKTOP, SWC_DESKTOP, SWFO_NEEDDISPATCH).
		sw, err := collection.QueryInterface(ole.NewGUID("{85CB6900-4D95-11CF-960C-0080C7F4EE85}"))
		if err != nil {
			return nil
		}
		defer sw.Release()
		var dispatch *ole.IDispatch
		var hwnd int32
		loc := ole.NewVariant(ole.VT_I4, 0)
		root := ole.NewVariant(ole.VT_EMPTY, 0)
		hr, _, _ := syscall.SyscallN(comSlot(unsafe.Pointer(sw), 15), uintptr(unsafe.Pointer(sw)), uintptr(unsafe.Pointer(&loc)), uintptr(unsafe.Pointer(&root)), 8, uintptr(unsafe.Pointer(&hwnd)), 1, uintptr(unsafe.Pointer(&dispatch)))
		if hr != 0 || dispatch == nil {
			return nil
		}
		defer dispatch.Release()
		paths = selectedFromView(dispatch)
	} else {
		count, err := oleutil.GetProperty(collection, "Count")
		if err != nil {
			return nil
		}
		defer count.Clear()
		matches := 0
		for i := 0; i < int(count.Val); i++ {
			item, err := oleutil.CallMethod(collection, "Item", i)
			if err != nil {
				continue
			}
			win := item.ToIDispatch()
			if win != nil {
				h, e := oleutil.GetProperty(win, "HWND")
				if e == nil {
					if uint32(h.Val) == uint32(foreground) && visibleShellView(win) {
						matches++
						paths = selectedFromView(win)
					}
					h.Clear()
				}
			}
			item.Clear()
		}
		if matches != 1 {
			return nil
		}
	}
	if current, _, _ := foregroundWindow.Call(); current != foreground {
		return nil
	}
	return paths
}

func comSlot(p unsafe.Pointer, slot int) uintptr { return (*[64]uintptr)(*(*unsafe.Pointer)(p))[slot] }

// Tabs share one top-level HWND. Only accept the visible IShellView.
func visibleShellView(win *ole.IDispatch) bool {
	sp, err := win.QueryInterface(ole.NewGUID("{6D5140C1-7436-11CE-8034-00AA006009FA}"))
	if err != nil {
		return false
	}
	defer sp.Release()
	sid := ole.NewGUID("{4C96BE40-915C-11CF-99D3-00AA004AE837}")
	iid := ole.NewGUID("{000214E2-0000-0000-C000-000000000046}")
	var browser, view *ole.IUnknown
	var hwnd uintptr
	syscall.SyscallN(comSlot(unsafe.Pointer(sp), 3), uintptr(unsafe.Pointer(sp)), uintptr(unsafe.Pointer(sid)), uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&browser)))
	if browser == nil {
		return false
	}
	defer browser.Release()
	syscall.SyscallN(comSlot(unsafe.Pointer(browser), 15), uintptr(unsafe.Pointer(browser)), uintptr(unsafe.Pointer(&view)))
	if view == nil {
		return false
	}
	defer view.Release()
	syscall.SyscallN(comSlot(unsafe.Pointer(view), 3), uintptr(unsafe.Pointer(view)), uintptr(unsafe.Pointer(&hwnd)))
	ok, _, _ := modUser32.NewProc("IsWindowVisible").Call(hwnd)
	return ok != 0
}

func selectedFromView(win *ole.IDispatch) []string {
	doc, e := oleutil.GetProperty(win, "Document")
	if e != nil {
		return nil
	}
	defer doc.Clear()
	if doc.ToIDispatch() == nil {
		return nil
	}
	items, e := oleutil.CallMethod(doc.ToIDispatch(), "SelectedItems")
	if e != nil {
		return nil
	}
	defer items.Clear()
	if items.ToIDispatch() == nil {
		return nil
	}
	count, e := oleutil.GetProperty(items.ToIDispatch(), "Count")
	if e != nil {
		return nil
	}
	defer count.Clear()
	var out []string
	for i := 0; i < int(count.Val); i++ {
		item, e := oleutil.CallMethod(items.ToIDispatch(), "Item", i)
		if e != nil {
			return nil
		}
		if item.ToIDispatch() == nil {
			item.Clear()
			return nil
		}
		path, e := oleutil.GetProperty(item.ToIDispatch(), "Path")
		item.Clear()
		if e != nil {
			return nil
		}
		name := path.ToString()
		path.Clear()
		if !filepath.IsAbs(name) {
			return nil
		}
		if _, err := os.Stat(name); err != nil {
			return nil
		}
		out = append(out, name)
	}
	return out
}
