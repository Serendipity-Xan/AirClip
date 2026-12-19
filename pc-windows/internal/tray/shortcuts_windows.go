//go:build windows

package tray

import (
	"fmt"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"airclip/pc-windows/internal/config"
)

const (
	shortcutFirstID    = 100
	whKeyboardLL       = 13
	llkhfInjected      = 0x10
	shortcutKeyDown    = 0x100
	shortcutKeyUp      = 0x101
	shortcutSysKeyDown = 0x104
	shortcutSysKeyUp   = 0x105
)

type shortcutBinding struct {
	mods   uintptr
	vk     uint32
	action int
}
type shortcutState struct {
	selection        *selectionRequest
	readingSelection bool
	active           []shortcutBinding
	ids              map[uintptr]shortcutBinding
	orphans          map[uintptr]bool
	orphanHook       bool
	local            bool
	hook             uintptr
	pressed          map[uint32]bool
	consumed         map[uint32]bool
	capture          bool
	captureTimer     *time.Timer
	nextID           uintptr
}
type keyboardHookData struct {
	vkCode, scanCode, flags, time uint32
	extraInfo                     uintptr
}

var keyboardCallback = syscall.NewCallback(keyboardHookProc)
var shortcutPost = func(hwnd uintptr) error {
	ok, _, err := procPostMessageW.Call(hwnd, wmInvokeUI, 0, 0)
	if ok == 0 {
		return err
	}
	return nil
}

// Indirection lets tests exercise registration without installing hooks or hotkeys.
var shortcutRegister = func(hwnd, id, mods, key uintptr) error {
	ok, _, err := procRegisterHotKey.Call(hwnd, id, mods, key)
	if ok == 0 {
		return err
	}
	return nil
}
var shortcutUnregister = func(hwnd, id uintptr) error {
	ok, _, err := procUnregisterHotKey.Call(hwnd, id)
	if ok == 0 {
		return err
	}
	return nil
}
var shortcutInstallHook = func(instance uintptr) (uintptr, error) {
	h, _, err := procSetWindowsHookExW.Call(whKeyboardLL, keyboardCallback, instance, 0)
	if h == 0 {
		return 0, err
	}
	return h, nil
}
var shortcutRemoveHook = func(h uintptr) error {
	ok, _, err := procUnhookWindowsHookEx.Call(h)
	if ok == 0 {
		return err
	}
	return nil
}

func parseShortcuts(cfg config.Config) ([]shortcutBinding, error) {
	values := []string{cfg.FilesKey, cfg.ClipboardKey, cfg.PullKey}
	out := make([]shortcutBinding, 0, 3)
	seen := make(map[[2]uintptr]bool)
	for i, raw := range values {
		if raw == "" {
			continue
		}
		spec, err := config.ParseShortcut(raw)
		if err != nil {
			return nil, fmt.Errorf("快捷键 %q: %w", raw, err)
		}
		mods := uintptr(0)
		if spec.Ctrl {
			mods |= modControl
		}
		if spec.Shift {
			mods |= modShift
		}
		if spec.Alt {
			mods |= modAlt
		}
		key := [2]uintptr{mods, uintptr(spec.VKCode)}
		if seen[key] {
			return nil, fmt.Errorf("快捷键 %q 重复", raw)
		}
		seen[key] = true
		out = append(out, shortcutBinding{mods, uint32(spec.VKCode), i})
	}
	return out, nil
}

func (a *App) shortcutOnUI(fn func() error) error {
	done := make(chan error, 1)
	a.mu.Lock()
	if a.hWnd == 0 {
		a.mu.Unlock()
		return fmt.Errorf("托盘尚未就绪")
	}
	var state atomic.Int32 // pending=0, executing=1, canceled=2
	a.pendingActions = append(a.pendingActions, func() {
		if state.CompareAndSwap(0, 1) {
			done <- fn()
		}
	})
	hwnd := a.hWnd
	a.mu.Unlock()
	if err := shortcutPost(hwnd); err != nil {
		if state.CompareAndSwap(0, 2) {
			return fmt.Errorf("投递快捷键操作失败: %w", err)
		}
		// A prior message already started it: return its actual outcome.
	}
	select {
	case err := <-done:
		return err
	case <-a.stopped:
		return fmt.Errorf("托盘已退出")
	}
}

type shortcutStage struct {
	bindings    []shortcutBinding
	local       bool
	ids         map[uintptr]shortcutBinding
	added       []uintptr
	newHook     bool
	removed     map[uintptr]shortcutBinding
	removedHook bool
}

func bindingKey(b shortcutBinding) [2]uintptr { return [2]uintptr{b.mods, uintptr(b.vk)} }
func (a *App) prepareShortcuts(bindings []shortcutBinding, local bool) (*shortcutStage, error) {
	s := &a.shortcuts
	stage := &shortcutStage{bindings: bindings, local: local, ids: make(map[uintptr]shortcutBinding)}
	if local {
		if s.hook == 0 && len(bindings) > 0 {
			h, err := shortcutInstallHook(a.hInst)
			if err != nil {
				return nil, fmt.Errorf("安装键盘监听失败: %w", err)
			}
			s.hook = h
			stage.newHook = true
		}
		return stage, nil
	}
	for _, b := range bindings {
		var id uintptr
		for oldID, old := range s.ids {
			if bindingKey(old) == bindingKey(b) {
				id = oldID
				break
			}
		}
		if id == 0 {
			s.nextID++
			if s.nextID < shortcutFirstID {
				s.nextID = shortcutFirstID
			}
			id = s.nextID
			err := shortcutRegister(a.hWnd, id, b.mods|modNoRepeat, uintptr(b.vk))
			if err != nil {
				if undo := a.discardShortcutStage(stage); undo != nil {
					return nil, fmt.Errorf("注册失败: %v；清理失败: %w", err, undo)
				}
				return nil, fmt.Errorf("快捷键已被占用或无法注册: %w", err)
			}
			stage.added = append(stage.added, id)
		}
		stage.ids[id] = b
	}
	return stage, nil
}
func (a *App) discardShortcutStage(stage *shortcutStage) error {
	var errors []string
	for _, id := range stage.added {
		if err := shortcutUnregister(a.hWnd, id); err != nil {
			if a.shortcuts.orphans == nil {
				a.shortcuts.orphans = make(map[uintptr]bool)
			}
			a.shortcuts.orphans[id] = true
			errors = append(errors, fmt.Sprintf("注销新快捷键 %d: %v", id, err))
		}
	}
	if stage.newHook && a.shortcuts.hook != 0 {
		if err := shortcutRemoveHook(a.shortcuts.hook); err != nil {
			a.shortcuts.orphanHook = true
			errors = append(errors, fmt.Sprintf("卸载新监听: %v", err))
		} else {
			a.shortcuts.hook = 0
		}
	}
	if len(errors) > 0 {
		return fmt.Errorf("%s", strings.Join(errors, "；"))
	}
	return nil
}

// Detach old OS resources before persistence so an OS failure never commits a new mode.
func (a *App) detachOldShortcuts(stage *shortcutStage) error {
	s := &a.shortcuts
	stage.removed = make(map[uintptr]shortcutBinding)
	for id, b := range s.ids {
		if _, retained := stage.ids[id]; retained {
			continue
		}
		if err := shortcutUnregister(a.hWnd, id); err != nil {
			return fmt.Errorf("注销旧快捷键 %d: %w", id, err)
		}
		stage.removed[id] = b
		delete(s.ids, id)
	}
	if !stage.local && s.hook != 0 {
		if err := shortcutRemoveHook(s.hook); err != nil {
			return fmt.Errorf("卸载键盘监听: %w", err)
		}
		s.hook = 0
		stage.removedHook = true
	}
	return nil
}
func (a *App) recoverShortcutOrphans() error {
	var failures []string
	for id := range a.shortcuts.orphans {
		if err := shortcutUnregister(a.hWnd, id); err != nil {
			failures = append(failures, fmt.Sprintf("注销残留快捷键 %d: %v", id, err))
		} else {
			delete(a.shortcuts.orphans, id)
		}
	}
	if a.shortcuts.orphanHook {
		if err := shortcutRemoveHook(a.shortcuts.hook); err != nil {
			failures = append(failures, fmt.Sprintf("卸载残留监听: %v", err))
		} else {
			a.shortcuts.orphanHook = false
			a.shortcuts.hook = 0
		}
	}
	if len(failures) > 0 {
		return fmt.Errorf("%s", strings.Join(failures, "；"))
	}
	return nil
}
func (a *App) rollbackShortcuts(stage *shortcutStage) error {
	var errors []string
	if err := a.discardShortcutStage(stage); err != nil {
		errors = append(errors, err.Error())
	}
	for id, b := range stage.removed {
		if err := shortcutRegister(a.hWnd, id, b.mods|modNoRepeat, uintptr(b.vk)); err != nil {
			errors = append(errors, fmt.Sprintf("恢复旧快捷键 %d: %v", id, err))
		} else {
			if a.shortcuts.ids == nil {
				a.shortcuts.ids = make(map[uintptr]shortcutBinding)
			}
			a.shortcuts.ids[id] = b
		}
	}
	if stage.removedHook {
		h, err := shortcutInstallHook(a.hInst)
		if err != nil {
			errors = append(errors, fmt.Sprintf("恢复旧监听: %v", err))
		} else {
			a.shortcuts.hook = h
		}
	}
	if len(errors) > 0 {
		return fmt.Errorf("%s", strings.Join(errors, "；"))
	}
	return nil
}
func (a *App) commitShortcutStage(stage *shortcutStage) {
	s := &a.shortcuts
	a.stopSelection()
	s.active, s.ids, s.local = stage.bindings, stage.ids, stage.local
	s.pressed, s.consumed = make(map[uint32]bool), make(map[uint32]bool)
}
func (a *App) initializeShortcutsOnUIThread(cfg config.Config) error {
	// Preserve old invalid values on disk, while still registering valid siblings.
	values := []string{cfg.FilesKey, cfg.ClipboardKey, cfg.PullKey}
	var bindings []shortcutBinding
	var warnings []string
	seen := make(map[[2]uintptr]bool)
	for i, raw := range values {
		if raw == "" {
			continue
		}
		one := config.Config{FilesKey: raw}
		parsed, err := parseShortcuts(one)
		if err != nil {
			warnings = append(warnings, err.Error())
			continue
		}
		b := parsed[0]
		b.action = i
		if seen[bindingKey(b)] {
			warnings = append(warnings, fmt.Sprintf("快捷键 %q 重复", raw))
			continue
		}
		seen[bindingKey(b)] = true
		bindings = append(bindings, b)
	}
	stage, err := a.prepareShortcuts(bindings, !cfg.HotkeysGlobal)
	if err != nil {
		warnings = append(warnings, err.Error())
	} else {
		a.commitShortcutStage(stage)
	}
	if len(warnings) != 0 {
		return fmt.Errorf("%s；请在设置中修改", strings.Join(warnings, "；"))
	}
	return nil
}

// ApplyShortcuts applies and persists a configuration as a serialized transaction.
// Call from a worker goroutine, never the tray UI thread. The persist callback must
// atomically save the config and return an error without publishing on failure.
func (a *App) ApplyShortcuts(next config.Config, persist func() error) error {
	a.shortcutMu.Lock()
	defer a.shortcutMu.Unlock()
	bindings, err := parseShortcuts(next)
	if err != nil {
		return err
	}
	var stage *shortcutStage
	err = a.shortcutOnUI(func() error {
		if err := a.recoverShortcutOrphans(); err != nil {
			return err
		}
		var e error
		stage, e = a.prepareShortcuts(bindings, !next.HotkeysGlobal)
		if e != nil {
			return e
		}
		if e = a.detachOldShortcuts(stage); e != nil {
			if undo := a.rollbackShortcuts(stage); undo != nil {
				return fmt.Errorf("%v；回滚失败: %w", e, undo)
			}
			return e
		}
		if a.shortcuts.capture {
			if e = a.discardShortcutStage(stage); e != nil {
				if undo := a.rollbackShortcuts(&shortcutStage{removed: stage.removed, removedHook: stage.removedHook}); undo != nil {
					return fmt.Errorf("%v；回滚失败: %w", e, undo)
				}
				return e
			}
			stage.added = nil
			stage.newHook = false
			stage.ids = nil
		}
		return nil
	})
	if err != nil {
		return err
	}
	if persist != nil {
		err = persist()
	}
	if err != nil {
		rollbackErr := a.shortcutOnUI(func() error { return a.rollbackShortcuts(stage) })
		if rollbackErr != nil {
			return fmt.Errorf("保存失败: %v；回滚失败: %w", err, rollbackErr)
		}
		return err
	}
	if err = a.shortcutOnUI(func() error {
		a.commitShortcutStage(stage)
		return nil
	}); err != nil {
		return fmt.Errorf("配置已保存，但快捷键应用失败: %w", err)
	}
	return nil
}

func (a *App) cleanupShortcutsOnUIThread() {
	a.stopSelection()
	s := &a.shortcuts
	if s.captureTimer != nil {
		s.captureTimer.Stop()
		s.captureTimer = nil
	}
	for id := range s.ids {
		_ = shortcutUnregister(a.hWnd, id)
	}
	for id := range s.orphans {
		_ = shortcutUnregister(a.hWnd, id)
	}
	s.ids = nil
	if s.hook != 0 {
		shortcutRemoveHook(s.hook)
		s.hook = 0
	}
}

// SetShortcutCapture suspends shortcuts while the settings editor records a key.
// Call off the tray thread and always end capture on editor closure. The timer
// warns without restoring if the editor disappears. Restoring global keys can fail if another
// application acquires one during capture; this error is returned to the caller.
func (a *App) SetShortcutCapture(capture bool) error {
	a.shortcutMu.Lock()
	defer a.shortcutMu.Unlock()
	return a.shortcutOnUI(func() error { return a.setShortcutCaptureOnUI(capture) })
}

func (a *App) setShortcutCaptureOnUI(capture bool) error {
	s := &a.shortcuts
	if err := a.recoverShortcutOrphans(); err != nil {
		return err
	}
	if s.capture == capture {
		return nil
	}
	if capture {
		a.stopSelection()
		stage := &shortcutStage{local: true, ids: map[uintptr]shortcutBinding{}}
		if err := a.detachOldShortcuts(stage); err != nil {
			if undo := a.rollbackShortcuts(stage); undo != nil {
				return fmt.Errorf("%v；回滚失败: %w", err, undo)
			}
			return err
		}
		hadLegacy := a.hotkeyRegistered
		if a.hotkeyRegistered {
			if err := shortcutUnregister(a.hWnd, hotkeyIDPushClipboard); err != nil {
				if undo := a.rollbackShortcuts(stage); undo != nil {
					return fmt.Errorf("注销拖拽快捷键: %v；回滚失败: %w", err, undo)
				}
				return fmt.Errorf("注销拖拽快捷键: %w", err)
			}
			a.hotkeyRegistered = false
		}
		if a.mouseHook.hookHandle != 0 {
			if err := shortcutRemoveHook(a.mouseHook.hookHandle); err != nil {
				undo := a.rollbackShortcuts(stage)
				if hadLegacy {
					var legacyErr error
					if a.cb.GetMenuState == nil {
						legacyErr = fmt.Errorf("拖拽配置不可用")
					} else {
						st := a.cb.GetMenuState()
						spec, e := config.ParseHotkey(st.QuickSendHotkey)
						if e != nil {
							legacyErr = e
						} else {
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
							legacyErr = shortcutRegister(a.hWnd, hotkeyIDPushClipboard, mods, uintptr(spec.VKCode))
							a.hotkeyRegistered = legacyErr == nil
						}
					}
					if legacyErr != nil {
						return fmt.Errorf("卸载拖拽监听: %v；旧键恢复失败: %v；其他回滚: %v", err, legacyErr, undo)
					}
				}
				if undo != nil {
					return fmt.Errorf("卸载拖拽监听: %v；回滚失败: %w", err, undo)
				}
				return fmt.Errorf("卸载拖拽监听: %w", err)
			}
			a.mouseHook = mouseHookState{}
		}
		s.capture = true
		a.legacyHotkeyActive = false
		if a.dropZone != nil && a.dropZone.visible && a.dropZone.dragDriven {
			a.dropZone.hide()
		}
		s.captureTimer = time.AfterFunc(30*time.Second, func() {
			a.ShowNotification("快捷键录制超时", "快捷键仍已暂停，请关闭录制窗口以恢复。")
		})
		return nil
	}
	if s.local && len(s.active) > 0 && s.hook == 0 {
		h, err := shortcutInstallHook(a.hInst)
		if err != nil {
			return fmt.Errorf("恢复键盘监听失败: %w", err)
		}
		s.hook = h
	}
	if !s.local {
		stage, err := a.prepareShortcuts(s.active, false)
		if err != nil {
			return err
		}
		a.commitShortcutStage(stage)
	}
	s.capture = false
	if a.cb.GetMenuState != nil {
		st := a.cb.GetMenuState()
		if err := a.applyHotkeyOnUIThread(st.HotkeyEnabled, st.QuickSendHotkey); err != nil {
			s.capture = true
			var failures []string
			for id := range s.ids {
				if e := shortcutUnregister(a.hWnd, id); e != nil {
					failures = append(failures, e.Error())
				} else {
					delete(s.ids, id)
				}
			}
			if len(failures) > 0 {
				return fmt.Errorf("拖拽快捷键恢复失败: %v；撤销新注册失败: %s", err, strings.Join(failures, "；"))
			}
			return fmt.Errorf("拖拽快捷键恢复失败: %v；快捷键仍暂停，请重试", err)
		}
	}
	if s.captureTimer != nil {
		s.captureTimer.Stop()
		s.captureTimer = nil
	}
	s.pressed, s.consumed = make(map[uint32]bool), make(map[uint32]bool)
	return nil
}

func allowedShortcutClass(class string) bool {
	return class == "Progman" || class == "WorkerW" || class == "CabinetWClass" || class == "ExploreWClass"
}
func shellIdentityMatches(class string, foregroundPID, shellPID uint32) bool {
	return allowedShortcutClass(class) && foregroundPID != 0 && foregroundPID == shellPID
}

var verifiedShellWindow = func(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	shell, _, _ := modUser32.NewProc("GetShellWindow").Call()
	if shell == 0 {
		return false
	}
	var foregroundPID, shellPID uint32
	windowPID.Call(hwnd, uintptr(unsafe.Pointer(&foregroundPID)))
	windowPID.Call(shell, uintptr(unsafe.Pointer(&shellPID)))
	return trustedShellPID(windowClass(hwnd), foregroundPID, shellPID)
}

func (a *App) fireShortcut(action int, foreground uintptr, keyTime uint32) {
	switch action {
	case 0:
		if a.cb.OnSendSelection != nil {
			a.beginSelection(foreground, keyTime)
		}
	case 1:
		if a.cb.OnPushClipboard != nil {
			go a.cb.OnPushClipboard()
		}
	case 2:
		if a.cb.OnPullClipboard != nil {
			go a.cb.OnPullClipboard()
		}
	}
}
func (a *App) handleRegisteredShortcut(id uintptr) {
	if a.shortcuts.capture {
		return
	}
	if b, ok := a.shortcuts.ids[id]; ok {
		stamp, _, _ := modUser32.NewProc("GetMessageTime").Call()
		fg, _, _ := foregroundWindow.Call()
		if b.action != 0 || verifiedShellWindow(fg) {
			a.fireShortcut(b.action, fg, uint32(stamp))
		}
	}
}
func keyboardHookProc(code int32, msg uintptr, data *keyboardHookData) uintptr {
	if code >= 0 && data != nil {
		activeAppMu.RLock()
		a := activeApp
		activeAppMu.RUnlock()
		if a != nil && a.shortcuts.local && !a.shortcuts.capture {
			s := &a.shortcuts
			if data.flags&llkhfInjected == 0 {
				vk := data.vkCode
				if msg == shortcutKeyUp || msg == shortcutSysKeyUp {
					delete(s.pressed, vk)
					consumed := s.consumed[vk]
					delete(s.consumed, vk)
					if consumed {
						return 1
					}
				} else if msg == shortcutKeyDown || msg == shortcutSysKeyDown {
					if s.pressed[vk] {
						if s.consumed[vk] {
							return 1
						}
					} else {
						s.pressed[vk] = true
						mods := uintptr(0)
						if isVKDown(0x11) {
							mods |= modControl
						}
						if isVKDown(0x10) {
							mods |= modShift
						}
						if isVKDown(0x12) {
							mods |= modAlt
						}
						for _, b := range s.active {
							if b.vk != vk || b.mods != mods || isVKDown(0x5b) || isVKDown(0x5c) {
								continue
							}
							// Never inspect process tokens for unrelated keystrokes.
							fg, _, _ := foregroundWindow.Call()
							if verifiedShellWindow(fg) || (b.action != 0 && fg != 0 && fg == a.panel.button.desktop && a.panel.button.valid()) {
								s.consumed[vk] = true
								a.fireShortcut(b.action, fg, data.time)
								return 1
							}
						}
					}
				}
			}
		}
	}
	ret, _, _ := procCallNextHookEx.Call(0, uintptr(code), msg, uintptr(unsafe.Pointer(data)))
	return ret
}
