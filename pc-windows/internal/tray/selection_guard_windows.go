package tray

import (
	"syscall"
	"time"
	"unsafe"
)

// A top-level Explorer HWND is shared by tabs. Pin the focused file view
// before returning from the keyboard callback, without calling COM there.
type selectionOrigin struct {
	window, view, focus uintptr
	pid, thread         uint32
	desktop             bool
}

var (
	getGUIThreadInfo    = modUser32.NewProc("GetGUIThreadInfo")
	getSelectionParent  = modUser32.NewProc("GetAncestor")
	getLastInputInfo    = modUser32.NewProc("GetLastInputInfo")
	viewVisible         = modUser32.NewProc("IsWindowVisible")
	setSelectionHook    = modUser32.NewProc("SetWinEventHook")
	removeSelectionHook = modUser32.NewProc("UnhookWinEvent")
	selectionCallback   = syscall.NewCallback(selectionEvent)
)

var currentSelectionOrigin = focusedSelectionOrigin

func focusedSelectionOrigin(window uintptr) selectionOrigin {
	var info struct {
		size, flags                               uint32
		active, focus, capture, menu, move, caret uintptr
		rect                                      [4]int32
	}
	info.size = uint32(unsafe.Sizeof(info))
	ok, _, _ := getGUIThreadInfo.Call(0, uintptr(unsafe.Pointer(&info)))
	if ok == 0 || window == 0 || info.active != window || info.focus == 0 || info.capture != 0 || info.flags&0x1e != 0 {
		return selectionOrigin{}
	}
	class := windowClass(window)
	if !allowedShortcutClass(class) {
		return selectionOrigin{}
	}
	o := selectionOrigin{window: window, focus: info.focus, desktop: class == "Progman" || class == "WorkerW"}
	thread, _, _ := windowPID.Call(window, uintptr(unsafe.Pointer(&o.pid)))
	if thread == 0 || o.pid == 0 {
		return selectionOrigin{}
	}
	o.thread = uint32(thread)
	return bindSelectionView(o, inspectSelectionWindow)
}

type selectionWindow struct {
	parent  uintptr
	pid     uint32
	class   string
	visible bool
}

func inspectSelectionWindow(h uintptr) selectionWindow {
	var node selectionWindow
	windowPID.Call(h, uintptr(unsafe.Pointer(&node.pid)))
	node.class = windowClass(h)
	node.parent, _, _ = getSelectionParent.Call(h, 1) // GA_PARENT, never follow an owner
	visible, _, _ := viewVisible.Call(h)
	node.visible = visible != 0
	return node
}

// Require a visible focus chain inside one file view. Address/search bars
// outside the view and the standard inline rename editor are not file lists.
func bindSelectionView(o selectionOrigin, inspect func(uintptr) selectionWindow) selectionOrigin {
	for h, depth := o.focus, 0; h != 0 && depth < 32; depth++ {
		if h == o.window {
			if o.view != 0 {
				return o
			}
			break
		}
		node := inspect(h)
		if !node.visible || node.pid != o.pid {
			break
		}
		switch node.class {
		case "Edit", "":
			return selectionOrigin{}
		case "SHELLDLL_DefView":
			if o.view != 0 {
				return selectionOrigin{}
			}
			o.view = h
		}
		h = node.parent
	}
	return selectionOrigin{}
}

func lastInputAtMost(keyTime uint32) bool {
	info := struct{ size, tick uint32 }{size: 8}
	ok, _, _ := getLastInputInfo.Call(uintptr(unsafe.Pointer(&info)))
	return ok != 0 && inputPrecedesShortcut(info.tick, keyTime)
}

// Both timestamps use the wrapping 32-bit Windows millisecond clock. The
// hook can run before Windows publishes its own input as the latest event.
func inputPrecedesShortcut(input, key uint32) bool { return int32(input-key) <= 0 }

const selectionTimeout = 4 * time.Second

// UI thread owns the request and WinEvent handles. Only the immutable origin
// and timestamp are passed to the COM worker. No idle selection monitoring.
type selectionRequest struct {
	origin  selectionOrigin
	started time.Time
	hooks   [2]uintptr
	timer   *time.Timer
	changed bool
}

func selectionEvent(hook, event, hwnd uintptr, object, child int32, thread, stamp uint32) uintptr {
	activeAppMu.RLock()
	a := activeApp
	activeAppMu.RUnlock()
	if a != nil {
		if r := a.shortcuts.selection; r != nil {
			r.invalidate(hook)
		}
	}
	return 0
}

func (r *selectionRequest) invalidate(hook uintptr) {
	if hook != 0 && (hook == r.hooks[0] || hook == r.hooks[1]) {
		r.changed = true
	}
}

func (r *selectionRequest) valid(current selectionOrigin, elapsed time.Duration) bool {
	return !r.changed && r.hooks[0] != 0 && r.hooks[1] != 0 && elapsed < selectionTimeout &&
		r.origin.view != 0 && r.origin == current
}

var detachSelectionHook = func(h uintptr) bool {
	ok, _, _ := removeSelectionHook.Call(h)
	return ok != 0
}

func (a *App) stopSelection() bool {
	r := a.shortcuts.selection
	if r == nil {
		return true
	}
	r.changed = true
	if r.timer != nil {
		r.timer.Stop()
	}
	for i, h := range r.hooks {
		if h != 0 && detachSelectionHook(h) {
			r.hooks[i] = 0
		}
	}
	// Keep failed handles so the next request can retry cleanup.
	if r.hooks != [2]uintptr{} {
		return false
	}
	a.shortcuts.selection = nil
	return true
}

func (a *App) selectionRejected() {
	a.ShowNotification("未发送文件", "无法确认按键时的选择。请在桌面或资源管理器选中文件，保持选择不变后重试。")
}

func (a *App) beginSelection(window uintptr, stamp uint32) {
	origin := currentSelectionOrigin(window)
	if !a.stopSelection() || a.shortcuts.readingSelection || origin.view == 0 || !lastInputAtMost(stamp) {
		a.selectionRejected()
		return
	}
	r := &selectionRequest{origin: origin, started: time.Now()}
	a.shortcuts.selection = r
	// Install on the message loop outside WH_KEYBOARD_LL. Selection events
	// from this Explorer process also catch A -> B -> A between reads.
	a.postUI(func() {
		if a.shortcuts.selection != r || r.changed {
			return
		}
		r.hooks[0], _, _ = setSelectionHook.Call(3, 3, 0, selectionCallback, 0, 0, 0)                             // EVENT_SYSTEM_FOREGROUND
		r.hooks[1], _, _ = setSelectionHook.Call(0x8005, 0x8009, 0, selectionCallback, uintptr(origin.pid), 0, 0) // FOCUS through SELECTIONWITHIN
		if !r.valid(currentSelectionOrigin(window), time.Since(r.started)) || !lastInputAtMost(stamp) {
			a.finishSelection(r, nil)
			return
		}
		// Do not accumulate locked COM threads if the Shell or a volume stalls.
		a.shortcuts.readingSelection = true
		r.timer = time.AfterFunc(time.Until(r.started.Add(selectionTimeout)), func() { a.postUI(func() { a.finishSelection(r, nil) }) })
		go func() {
			paths := selectedFiles(origin, stamp)
			a.postUI(func() {
				a.shortcuts.readingSelection = false
				a.finishSelection(r, paths)
			})
		}()
	})
}

func (a *App) finishSelection(r *selectionRequest, paths []string) {
	if a.acceptSelection(r, paths) {
		go a.cb.OnSendSelection(paths)
	}
}

// Decide synchronously on the UI thread, before handing off to the sender.
func (a *App) acceptSelection(r *selectionRequest, paths []string) bool {
	if a.shortcuts.selection != r {
		return false
	}
	valid := len(paths) != 0 && !a.shortcuts.capture && !r.changed && verifiedShellWindow(r.origin.window) &&
		r.valid(currentSelectionOrigin(r.origin.window), time.Since(r.started))
	if !a.stopSelection() || !valid {
		a.selectionRejected()
		return false
	}
	return true
}
