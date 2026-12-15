package main

import (
	"errors"
	"golang.org/x/sys/windows"
	"runtime"
	"syscall"
	"unsafe"
)

// IFileOperation::DeleteItem with FOFX_RECYCLEONDELETE. Never fall back to os.Remove.
func recycleFile(path string) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if e := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); e != nil && e != syscall.Errno(1) {
		return e
	}
	defer windows.CoUninitialize()
	type object struct{ table *[23]uintptr }
	var op, item *object
	call := func(o *object, n int, args ...uintptr) bool {
		hr, _, _ := syscall.SyscallN(o.table[n], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
		return int32(hr) >= 0
	}
	clsid, _ := windows.GUIDFromString("{3AD05575-8857-4850-9277-11B85BDB8E09}")
	iid, _ := windows.GUIDFromString("{947AAB5F-0A5C-4C13-B4D6-4BF7836FC9F8}")
	shell, _ := windows.GUIDFromString("{43826D1E-E718-42EE-BC55-A1E261C37BFE}")
	failed := errors.New("无法移入回收站")
	h, _, _ := windows.NewLazySystemDLL("ole32.dll").NewProc("CoCreateInstance").Call(uintptr(unsafe.Pointer(&clsid)), 0, 1, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&op)))
	if int32(h) < 0 || op == nil {
		return failed
	}
	defer call(op, 2)
	name, e := windows.UTF16PtrFromString(path)
	if e != nil {
		return e
	}
	h, _, _ = windows.NewLazySystemDLL("shell32.dll").NewProc("SHCreateItemFromParsingName").Call(uintptr(unsafe.Pointer(name)), 0, uintptr(unsafe.Pointer(&shell)), uintptr(unsafe.Pointer(&item)))
	if int32(h) < 0 || item == nil {
		return failed
	}
	defer call(item, 2)
	if !call(op, 5, 0x80000|0x40|0x4000|0x10|0x4) || !call(op, 18, uintptr(unsafe.Pointer(item)), 0) || !call(op, 21) {
		return failed
	}
	var aborted int32
	if !call(op, 22, uintptr(unsafe.Pointer(&aborted))) || aborted != 0 || identity(path) != "" {
		return failed
	}
	return nil
}
