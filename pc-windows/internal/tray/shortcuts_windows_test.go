//go:build windows

package tray

import (
	"errors"
	"testing"
)

// All system operations are replaced: tests never register a real hotkey or hook.
func mockShortcutOS(t *testing.T) (map[uintptr]uintptr, *bool) {
	t.Helper()
	oldReg, oldUnreg, oldInstall, oldRemove, oldMouseInstall := shortcutRegister, shortcutUnregister, shortcutInstallHook, shortcutRemoveHook, installLegacyMouseHook
	t.Cleanup(func() {
		shortcutRegister, shortcutUnregister, shortcutInstallHook, shortcutRemoveHook, installLegacyMouseHook = oldReg, oldUnreg, oldInstall, oldRemove, oldMouseInstall
	})
	registered := make(map[uintptr]uintptr)
	fail := false
	shortcutRegister = func(_, id, mods, vk uintptr) error {
		if fail {
			return errors.New("occupied")
		}
		registered[id] = mods<<16 | vk
		return nil
	}
	shortcutUnregister = func(_, id uintptr) error { delete(registered, id); return nil }
	shortcutInstallHook = func(uintptr) (uintptr, error) { return 99, nil }
	shortcutRemoveHook = func(uintptr) error { return nil }
	installLegacyMouseHook = func(uintptr) (uintptr, error) { return 98, nil }
	return registered, &fail
}

func TestShortcutRegistrationFailureKeepsOld(t *testing.T) {
	registered, fail := mockShortcutOS(t)
	app := &App{hWnd: 1}
	original := []shortcutBinding{{mods: modControl, vk: 'F', action: 0}}
	first, err := app.prepareShortcuts(original, false)
	if err != nil {
		t.Fatal(err)
	}
	app.commitShortcutStage(first)
	*fail = true
	_, err = app.prepareShortcuts([]shortcutBinding{{mods: modControl, vk: 'G', action: 1}}, false)
	if err == nil || len(registered) != 1 || len(app.shortcuts.ids) != 1 || app.shortcuts.active[0] != original[0] {
		t.Fatalf("failed transaction changed active state: %v %#v", err, app.shortcuts)
	}
}

func TestShortcutCaptureRestoreFailureCanRetry(t *testing.T) {
	registered, fail := mockShortcutOS(t)
	app := &App{hWnd: 1}
	stage, err := app.prepareShortcuts([]shortcutBinding{{mods: modControl, vk: 'F', action: 0}}, false)
	if err != nil {
		t.Fatal(err)
	}
	app.commitShortcutStage(stage)
	if err = app.setShortcutCaptureOnUI(true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if app.shortcuts.captureTimer != nil {
			app.shortcuts.captureTimer.Stop()
		}
	})
	if len(registered) != 0 {
		t.Fatal("capture did not suspend global key")
	}
	*fail = true
	if err = app.setShortcutCaptureOnUI(false); err == nil || !app.shortcuts.capture {
		t.Fatal("failed restore must stay suspended")
	}
	*fail = false
	if err = app.setShortcutCaptureOnUI(false); err != nil || app.shortcuts.capture || len(registered) != 1 {
		t.Fatalf("restore retry failed: %v", err)
	}
}

func TestConfigChangeDoesNotReactivateDuringCapture(t *testing.T) {
	_, _ = mockShortcutOS(t)
	app := &App{hWnd: 1}
	app.shortcuts.capture = true
	// The mock would not protect other legacy Win32 operations: this call must
	// return before reaching any of them while recording.
	app.applyHotkeyOnUIThread(true, "Ctrl+Shift+F")
	if app.hotkeyRegistered || app.mouseHook.hookHandle != 0 {
		t.Fatal("reactivated a shortcut during capture")
	}
}

func TestFailedPostNeverExecutesLater(t *testing.T) {
	old := shortcutPost
	t.Cleanup(func() { shortcutPost = old })
	shortcutPost = func(uintptr) error { return errors.New("post failed") }
	app := &App{hWnd: 1, stopped: make(chan struct{})}
	ran := false
	if err := app.shortcutOnUI(func() error { ran = true; return nil }); err == nil {
		t.Fatal("expected post failure")
	}
	app.drainUIActions()
	if ran {
		t.Fatal("canceled action executed later")
	}
}

func TestShellIdentityMustMatch(t *testing.T) {
	if !shellIdentityMatches("CabinetWClass", 42, 42) {
		t.Fatal("same shell process rejected")
	}
	if shellIdentityMatches("CabinetWClass", 7, 42) || shellIdentityMatches("CabinetWClass", 0, 0) || shellIdentityMatches("Notepad", 42, 42) {
		t.Fatal("accepted unverified foreground")
	}
}

func TestShortcutForegroundClasses(t *testing.T) {
	for _, c := range []string{"Progman", "WorkerW", "CabinetWClass", "ExploreWClass"} {
		if !allowedShortcutClass(c) {
			t.Fatalf("rejected %s", c)
		}
	}
	for _, c := range []string{"", "Chrome_WidgetWin_1", "Notepad", "ApplicationFrameWindow"} {
		if allowedShortcutClass(c) {
			t.Fatalf("accepted %s", c)
		}
	}
}

func TestCaptureUnregisterFailureDoesNotStart(t *testing.T) {
	_, _ = mockShortcutOS(t)
	app := &App{hWnd: 1}
	old := shortcutBinding{mods: modControl, vk: 'F'}
	app.shortcuts.ids = map[uintptr]shortcutBinding{100: old}
	shortcutUnregister = func(_, _ uintptr) error { return errors.New("unregister failed") }
	err := app.setShortcutCaptureOnUI(true)
	if err == nil || app.shortcuts.capture || len(app.shortcuts.ids) != 1 {
		t.Fatalf("capture incorrectly started: %v", err)
	}
}

func TestDetachFailureAndRollbackFailureReported(t *testing.T) {
	_, _ = mockShortcutOS(t)
	app := &App{hWnd: 1}
	b := shortcutBinding{mods: modControl, vk: 'F'}
	app.shortcuts.ids = map[uintptr]shortcutBinding{100: b, 101: b}
	count := 0
	shortcutUnregister = func(_, _ uintptr) error {
		count++
		if count == 2 {
			return errors.New("unregister failed")
		}
		return nil
	}
	shortcutRegister = func(_, _, _, _ uintptr) error { return errors.New("rollback failed") }
	stage := &shortcutStage{local: true, ids: map[uintptr]shortcutBinding{}}
	if err := app.detachOldShortcuts(stage); err == nil {
		t.Fatal("expected detach failure")
	}
	if err := app.rollbackShortcuts(stage); err == nil || len(app.shortcuts.ids) != 1 {
		t.Fatal("failed rollback must be visible and state truthful")
	}
}

func TestLocalShortcutRestoredAfterCaptureSave(t *testing.T) {
	for _, name := range []string{"global-to-local", "empty-to-local"} {
		t.Run(name, func(t *testing.T) {
			_, _ = mockShortcutOS(t)
			app := &App{hWnd: 1}
			app.shortcuts.capture = true
			app.shortcuts.local = true
			app.shortcuts.active = []shortcutBinding{{mods: modControl, vk: 'F'}}
			if err := app.setShortcutCaptureOnUI(false); err != nil || app.shortcuts.hook == 0 || app.shortcuts.capture {
				t.Fatalf("local hook missing after capture: %v", err)
			}
		})
	}
}

func TestOrphanMustBeRecoveredBeforeCaptureEnds(t *testing.T) {
	_, _ = mockShortcutOS(t)
	app := &App{hWnd: 1}
	app.shortcuts.capture = true
	app.shortcuts.orphans = map[uintptr]bool{77: true}
	shortcutUnregister = func(_, _ uintptr) error { return errors.New("still registered") }
	if err := app.setShortcutCaptureOnUI(false); err == nil || !app.shortcuts.capture {
		t.Fatal("orphan failure must keep capture suspended")
	}
	shortcutUnregister = func(_, _ uintptr) error { return nil }
	if err := app.setShortcutCaptureOnUI(false); err != nil || app.shortcuts.capture || len(app.shortcuts.orphans) != 0 {
		t.Fatalf("orphan recovery failed: %v", err)
	}
}

func TestLegacyUnregisterFailureDisablesDeliveryAndRetries(t *testing.T) {
	_, _ = mockShortcutOS(t)
	app := &App{hWnd: 1, hotkeyRegistered: true, legacyHotkeyActive: true}
	shortcutUnregister = func(_, _ uintptr) error { return errors.New("unregister failed") }
	if err := app.applyHotkeyOnUIThread(false, ""); err == nil || !app.hotkeyRegistered || app.legacyHotkeyActive {
		t.Fatal("must preserve registration and suppress delivery")
	}
	shortcutUnregister = func(_, _ uintptr) error { return nil }
	if err := app.applyHotkeyOnUIThread(false, ""); err != nil || app.hotkeyRegistered || app.legacyHotkeyActive {
		t.Fatalf("retry failed: %v", err)
	}
}

func TestLegacyUnhookFailureDisablesDeliveryAndRetries(t *testing.T) {
	_, _ = mockShortcutOS(t)
	app := &App{hWnd: 1, legacyHotkeyActive: true, mouseHook: mouseHookState{hookHandle: 55}}
	app.mouseHook.spec.MouseButton = "MouseMiddle"
	shortcutRemoveHook = func(uintptr) error { return errors.New("unhook failed") }
	if err := app.applyHotkeyOnUIThread(false, ""); err == nil || app.mouseHook.hookHandle != 55 || app.mouseHook.spec.MouseButton != "" || app.legacyHotkeyActive {
		t.Fatal("failed unhook must preserve handle but suppress events")
	}
	shortcutRemoveHook = func(uintptr) error { return nil }
	if err := app.applyHotkeyOnUIThread(false, ""); err != nil || app.mouseHook.hookHandle != 0 {
		t.Fatalf("unhook retry failed: %v", err)
	}
}

func TestCaptureRestoreReportsMouseHookFailure(t *testing.T) {
	_, _ = mockShortcutOS(t)
	app := &App{hWnd: 1, cb: Callbacks{GetMenuState: func() MenuState { return MenuState{HotkeyEnabled: true, QuickSendHotkey: "Ctrl+Shift+MouseLeft"} }}}
	app.shortcuts.capture = true
	app.shortcuts.local = true
	installLegacyMouseHook = func(uintptr) (uintptr, error) { return 0, errors.New("mouse hook unavailable") }
	if err := app.setShortcutCaptureOnUI(false); err == nil || !app.shortcuts.capture || app.legacyHotkeyActive {
		t.Fatal("mouse hook failure must keep shortcuts suspended")
	}
	installLegacyMouseHook = func(uintptr) (uintptr, error) { return 98, nil }
	if err := app.setShortcutCaptureOnUI(false); err != nil || app.shortcuts.capture || !app.legacyHotkeyActive || app.mouseHook.hookHandle != 98 {
		t.Fatalf("mouse hook retry failed: %v", err)
	}
}
