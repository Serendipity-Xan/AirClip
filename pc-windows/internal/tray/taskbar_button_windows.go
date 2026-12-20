package tray

import (
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Owned exclusively by the tray STA. During a transfer the minimized proxy
// owns the taskbar button; the desktop remains a normal, usable window.
type taskbarButton struct {
	frame     TaskbarFrame
	desktop   uintptr
	pid       uint32
	detached  bool
	list      unsafe.Pointer
	lastClick time.Time
	retryAt   time.Time
}

var windowPID = modUser32.NewProc("GetWindowThreadProcessId")
var allowForeground = modUser32.NewProc("AllowSetForegroundWindow")

func (b *taskbarButton) valid() bool {
	if b.desktop == 0 || b.pid == 0 {
		return false
	}
	var pid uint32
	windowPID.Call(b.desktop, uintptr(unsafe.Pointer(&pid)))
	return pid == b.pid
}

// The handle is reported by the native child over its private pipe. Check
// process ownership again before every shell operation to avoid HWND reuse.
func (a *App) SetDesktopWindow(hwnd uintptr, pid uint32) {
	a.postUI(func() {
		p := &a.panel
		b := &p.button
		if b.desktop == hwnd && b.pid == pid {
			return
		}
		// Only the desktop binding changes. Keep the proxy's current
		// icon and debounce state across a desktop close/reopen.
		frame, lastClick := b.frame, b.lastClick
		b.close()
		b.frame, b.lastClick = frame, lastClick
		b.desktop, b.pid = hwnd, pid
		if p.active {
			b.sync(true)
		}
	})
}

func (b *taskbarButton) release() {
	if b.list != nil {
		syscall.SyscallN(comSlot(b.list, 2), uintptr(b.list))
		b.list = nil
	}
}

// ITaskbarList: HrInit, AddTab, DeleteTab. The tray has already called
// OleInitialize on this thread. Never change the main window's owner/style.
func (b *taskbarButton) sync(active bool) {
	if b.detached == active {
		return
	}
	if !b.valid() {
		b.detached = false
		return
	}
	if time.Now().Before(b.retryAt) {
		return
	}
	b.retryAt = time.Now().Add(time.Second)
	if b.list == nil {
		clsid := windows.GUID{Data1: 0x56fdf344, Data2: 0xfd6d, Data3: 0x11d0, Data4: [8]byte{0x95, 0x8a, 0, 0x60, 0x97, 0xc9, 0xa0, 0x90}}
		iid := clsid
		iid.Data1 = 0x56fdf342
		var obj unsafe.Pointer
		hr, _, _ := ole32.NewProc("CoCreateInstance").Call(uintptr(unsafe.Pointer(&clsid)), 0, 1, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&obj)))
		if int32(hr) < 0 || obj == nil {
			return
		}
		b.list = obj
		hr, _, _ = syscall.SyscallN(comSlot(obj, 3), uintptr(obj))
		if int32(hr) < 0 {
			b.release()
			return
		}
	}
	slot := 4
	if active {
		slot = 5
	}
	if !b.valid() {
		return
	}
	hr, _, _ := syscall.SyscallN(comSlot(b.list, slot), uintptr(b.list), b.desktop)
	if int32(hr) < 0 {
		b.release()
		return
	}
	b.retryAt = time.Time{}
	b.detached = active
}

func (b *taskbarButton) close() {
	b.retryAt = time.Time{}
	b.sync(false)
	b.release()
	*b = taskbarButton{}
}

func (p *progressPanel) shellRestart() {
	b := &p.button
	b.release()
	b.detached = false
	b.retryAt = time.Time{}
	if p.active && p.handle != 0 {
		procShowWindow.Call(p.handle, swHide)
		procShowWindow.Call(p.handle, 7)
		b.sync(true)
	}
}

func (p *progressPanel) present(frame TaskbarFrame) {
	if frame.State == "" {
		p.button.sync(false)
		// Do not remove the last usable button if Explorer failed to re-add
		// the live desktop. Retry on the next timer instead.
		if p.button.detached {
			return
		}
		if p.active {
			p.active = false
			if !p.opened {
				procShowWindow.Call(p.handle, swHide)
			}
		}
		return
	}
	p.setFrame(frame)
	if p.icon == 0 {
		return
	}
	if !p.active && !p.opened {
		if p.isProxy() {
			p.positionProxy()
		}
		procShowWindow.Call(p.handle, 7)
	}
	p.active = true
	p.button.sync(true)
}

func (p *progressPanel) activateTransfer() bool {
	if p.opened || p.app.cb.OnTransfers == nil {
		return false
	}
	if !p.active {
		return true
	}
	if time.Since(p.button.lastClick) < 200*time.Millisecond {
		return true
	}
	p.button.lastClick = time.Now()
	if p.button.valid() {
		allowForeground.Call(uintptr(p.button.pid))
	}
	// Queue after activation: avoid re-entering the window procedure while
	// Windows is processing a restore. Never open the legacy small panel.
	p.app.postUI(func() {
		if p.active && !p.opened {
			procShowWindow.Call(p.handle, 7)
		}
		go p.app.cb.OnTransfers()
	})
	return true
}
