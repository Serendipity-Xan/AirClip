//go:build windows

package tray

import (
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	"airclip/pc-windows/internal/config"
	"strings"
)

const (
	wmApp                 = 0x8000
	wmTrayEvent           = wmApp + 1
	wmInvokeUI            = wmApp + 2
	wmShowDropZone        = wmApp + 3
	wmHideDropZoneDelayed = wmApp + 4
	wmQuickSendHotkey     = wmApp + 5

	wmDestroy   = 0x0002
	wmCommand   = 0x0111
	wmTimer     = 0x0113
	wmHotKey    = 0x0312
	wmNull      = 0x0000
	wmLButtonUp = 0x0202
	wmRButtonUp = 0x0205
	wmContextM  = 0x007B

	modAlt      = 0x0001
	modControl  = 0x0002
	modShift    = 0x0004
	modNoRepeat = 0x4000

	hotkeyIDPushClipboard = 1
	hotkeyIDFiles         = 2

	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004
	nifInfo    = 0x00000010

	niifInfo = 0x00000001

	mfString    = 0x00000000
	mfGrayed    = 0x00000001
	mfChecked   = 0x00000008
	mfPopup     = 0x00000010
	mfSeparator = 0x00000800

	tpmLeftAlign   = 0x0000
	tpmRightButton = 0x0002
	tpmBottomAlign = 0x0020

	swShowNormal = 1

	cmdPickFiles  = 1003
	cmdShowQR     = 1005
	cmdOpenConfig = 1006
	cmdToggleAuto = 1009
	cmdOpenCache  = 1011
	cmdClearCache = 1012
	cmdQuit       = 1013
	cmdAutomatic  = 1014

	cmdTargetBase = 2000
	cmdTargetMax  = 2199
)

var (
	modUser32   = windows.NewLazySystemDLL("user32.dll")
	modShell32  = windows.NewLazySystemDLL("shell32.dll")
	modKernel32 = windows.NewLazySystemDLL("kernel32.dll")

	procRegisterClassExW         = modUser32.NewProc("RegisterClassExW")
	procCreateWindowExW          = modUser32.NewProc("CreateWindowExW")
	procDestroyWindow            = modUser32.NewProc("DestroyWindow")
	procDefWindowProcW           = modUser32.NewProc("DefWindowProcW")
	procGetMessageW              = modUser32.NewProc("GetMessageW")
	procTranslateMessage         = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW         = modUser32.NewProc("DispatchMessageW")
	procPostMessageW             = modUser32.NewProc("PostMessageW")
	procPostQuitMessage          = modUser32.NewProc("PostQuitMessage")
	procCreatePopupMenu          = modUser32.NewProc("CreatePopupMenu")
	procAppendMenuW              = modUser32.NewProc("AppendMenuW")
	procTrackPopupMenu           = modUser32.NewProc("TrackPopupMenu")
	procDestroyMenu              = modUser32.NewProc("DestroyMenu")
	procGetCursorPos             = modUser32.NewProc("GetCursorPos")
	procSetForegroundWindow      = modUser32.NewProc("SetForegroundWindow")
	procCreateIconFromResourceEx = modUser32.NewProc("CreateIconFromResourceEx")
	procDestroyIcon              = modUser32.NewProc("DestroyIcon")
	procRegisterWindowMessageW   = modUser32.NewProc("RegisterWindowMessageW")
	procSetTimer                 = modUser32.NewProc("SetTimer")
	procKillTimer                = modUser32.NewProc("KillTimer")
	procRegisterHotKey           = modUser32.NewProc("RegisterHotKey")
	procUnregisterHotKey         = modUser32.NewProc("UnregisterHotKey")
	procShellNotifyIconW         = modShell32.NewProc("Shell_NotifyIconW")
	procShellExecuteW            = modShell32.NewProc("ShellExecuteW")
	procGetModuleHandleW         = modKernel32.NewProc("GetModuleHandleW")
	procCreateMutexW             = modKernel32.NewProc("CreateMutexW")
)

type point struct {
	x int32
	y int32
}

type winMsg struct {
	hWnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
}

type wndClassExW struct {
	cbSize        uint32
	style         uint32
	lpfnWndProc   uintptr
	cbClsExtra    int32
	cbWndExtra    int32
	hInstance     uintptr
	hIcon         uintptr
	hCursor       uintptr
	hbrBackground uintptr
	lpszMenuName  *uint16
	lpszClassName *uint16
	hIconSm       uintptr
}

type notifyIconDataW struct {
	cbSize           uint32
	hWnd             uintptr
	uID              uint32
	uFlags           uint32
	uCallbackMessage uint32
	hIcon            uintptr
	szTip            [128]uint16
	dwState          uint32
	dwStateMask      uint32
	szInfo           [256]uint16
	uVersion         uint32
	szInfoTitle      [64]uint16
	dwInfoFlags      uint32
	guidItem         windows.GUID
	hBalloonIcon     uintptr
}

// TargetOption describes a selectable remote device shown in the "默认发送目标" submenu.
type TargetOption struct {
	PeerVersion uint64 // Changes on removal or invalidation, not on renumbering.
	Number      int
	DeviceID    string
	Name        string
	Platform    string
	Online      bool
	LANFound    bool
	Presence    string
	Active      bool
	Allowed     int // Effective transport mask, including device overrides.
}

// MenuState holds the live status & checkmark state shown in the right-click menu.
type MenuState struct {
	GroupGeneration uint64
	Connected       bool
	Tooltip         string
	DefaultID       string
	DefaultAllowed  int
	Targets         []TargetOption
	HotkeyEnabled   bool
	QuickSendHotkey string
	AutoStart       bool
}

// Callbacks connects tray menu actions, floating drop-zone, and custom global hotkeys to application handlers.
type Callbacks struct {
	Outgoing            func(string) ([]PendingFile, error)
	DiscoverLAN         func()
	GetMenuState        func() MenuState
	OnPushClipboard     func()
	OnPullClipboard     func()
	GetKeys             func() config.Config
	OnPickFiles         func()
	OnDropFiles         func(group, peerVersion uint64, targetDeviceID string, paths []string) // Empty ID from overlay forces device picker.
	OnSendSelection     func(paths []string)                                                   // Hotkey uses normal default resolution, not the overlay picker.
	OnSelectTarget      func(group, peerVersion uint64, deviceID string)
	OnShowQR            func()
	OnHome, OnTransfers func()
	TaskbarFrame        func() (TaskbarFrame, bool)
	OnOpenConfig        func()
	OnToggleAuto        func()
	OnOpenCacheDir      func()
	OnClearCache        func()
	OnQuit              func()
}

// App manages the native Windows system tray icon, popup menu, balloon notifications,
// floating drag drop-zone overlay, and customizable keyboard/mouse global hotkey.
type App struct {
	panel progressPanel
	cb    Callbacks

	mu                 sync.Mutex
	hWnd               uintptr
	hInst              uintptr
	iconApp            uintptr
	iconConnected      uintptr
	iconDisconnected   uintptr
	offline            offlineNotice
	currentConnected   bool
	currentTooltip     string
	hotkeyRegistered   bool
	legacyHotkeyActive bool
	mouseHook          mouseHookState
	dropZone           *dropZoneOverlay
	menuGroup          uint64
	menuTargets        []TargetOption
	taskbarCreatedMsg  uint32
	pendingActions     []func()
	ready              chan struct{}
	readyOnce          sync.Once
	shortcutMu         sync.Mutex
	shortcuts          shortcutState
	stopped            chan struct{}
}

var (
	activeAppMu sync.RWMutex
	activeApp   *App
)

func (a *App) Ready() <-chan struct{} { return a.ready }

// NewApp creates a pure-Go Win32 system tray controller.
func NewApp(cb Callbacks) *App {
	return &App{
		cb:             cb,
		currentTooltip: "AirClip · 启动中",
		ready:          make(chan struct{}),
		stopped:        make(chan struct{}),
	}
}

// AcquireSingleInstance creates a named Windows mutex so only one AirClip tray instance runs per user session.
func AcquireSingleInstance(name string) (windows.Handle, bool, error) {
	pName, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, false, err
	}
	h, _, callErr := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(pName)))
	if h == 0 {
		return 0, false, callErr
	}
	if callErr == windows.ERROR_ALREADY_EXISTS {
		_ = windows.CloseHandle(windows.Handle(h))
		return 0, false, nil
	}
	return windows.Handle(h), true, nil
}

// OpenShell opens a URL or local folder path via Windows ShellExecuteW without flashing a console window.
func OpenShell(target string) error {
	verb, err := windows.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	file, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return err
	}
	r, _, callErr := procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(file)),
		0,
		0,
		swShowNormal,
	)
	if r <= 32 {
		return fmt.Errorf("ShellExecuteW(%q) failed (code=%d): %w", target, r, callErr)
	}
	return nil
}

// Run starts the Win32 message loop on the calling goroutine (locked to an OS thread) and blocks until Quit.
func (a *App) Run() error {
	defer close(a.stopped)
	enableMonitorDPI()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	activeAppMu.Lock()
	activeApp = a
	activeAppMu.Unlock()
	defer func() {
		activeAppMu.Lock()
		if activeApp == a {
			activeApp = nil
		}
		activeAppMu.Unlock()
	}()

	hInst, _, _ := procGetModuleHandleW.Call(0)
	className, _ := windows.UTF16PtrFromString("AirClipTrayWindowClass")
	winTitle, _ := windows.UTF16PtrFromString("AirClip")

	tbMsgName, _ := windows.UTF16PtrFromString("TaskbarCreated")
	tbMsg, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(tbMsgName)))
	a.taskbarCreatedMsg = uint32(tbMsg)

	a.iconApp = createIconFromDIB(BuildAppIconDIBResource())
	a.iconConnected = createIconFromDIB(BuildIconDIBResource(true))
	a.iconDisconnected = createIconFromDIB(BuildIconDIBResource(false))
	defer func() {
		if a.iconApp != 0 {
			procDestroyIcon.Call(a.iconApp)
		}
		if a.iconConnected != 0 {
			procDestroyIcon.Call(a.iconConnected)
		}
		if a.iconDisconnected != 0 {
			procDestroyIcon.Call(a.iconDisconnected)
		}
	}()

	wc := wndClassExW{
		cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		lpfnWndProc:   syscall.NewCallback(wndProc),
		hInstance:     hInst,
		hIcon:         a.iconApp,
		hIconSm:       a.iconApp,
		lpszClassName: className,
	}
	if atom, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); atom == 0 {
		return fmt.Errorf("RegisterClassExW: %w", err)
	}

	hWnd, _, err := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(className)),
		uintptr(unsafe.Pointer(winTitle)),
		0, 0, 0, 0, 0,
		0, 0, hInst, 0,
	)
	if hWnd == 0 {
		return fmt.Errorf("CreateWindowExW: %w", err)
	}

	a.mu.Lock()
	a.hWnd = hWnd
	a.hInst = hInst
	a.mu.Unlock()

	if dz, dzErr := newDropZoneOverlay(a, hInst); dzErr == nil {
		a.dropZone = dz
	}

	cleanupProbe := initDragProbe(a)
	defer cleanupProbe()
	hotkeyEnabled := false
	hotkeySpec := config.DefaultQuickSendHotkey
	if a.cb.GetMenuState != nil {
		st := a.cb.GetMenuState()
		a.currentConnected = st.Connected
		if st.Tooltip != "" {
			a.currentTooltip = st.Tooltip
		}
		hotkeyEnabled = st.HotkeyEnabled
		if st.QuickSendHotkey != "" {
			hotkeySpec = st.QuickSendHotkey
		}
	}

	if err := a.applyHotkeyOnUIThread(hotkeyEnabled, hotkeySpec); err != nil {
		a.ShowNotification("拖拽快捷键未生效", err.Error())
	}
	if a.cb.GetKeys != nil {
		if err := a.initializeShortcutsOnUIThread(a.cb.GetKeys()); err != nil {
			a.ShowNotification("快捷键未生效", err.Error())
		}
	}

	a.panel.init(a)
	defer a.panel.destroy()
	a.addNotifyIcon()
	a.readyOnce.Do(func() { close(a.ready) })

	var msg winMsg
	for {
		ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(ret) <= 0 {
			break
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}

	a.cleanupWindowHooksOnUIThread()
	a.deleteNotifyIcon()
	return nil
}

// SetHotkeyConfig dynamically updates the global keyboard/mouse quick-send hotkey from any goroutine.
func (a *App) SetHotkeyConfig(enabled bool, specStr string) {
	a.postUI(func() {
		if err := a.applyHotkeyOnUIThread(enabled, specStr); err != nil {
			a.ShowNotification("拖拽快捷键未生效", err.Error())
		}
	})
}

// ShowDropZone opens the floating "发送至 AirClip" drop-zone window safely from any goroutine.
func (a *App) ShowDropZone() {
	a.postUI(func() {
		if a.dropZone != nil {
			a.dropZone.show(false)
		}
	})
}

// ApplyDragHotkey reports registration failures synchronously; call off the UI thread.
func (a *App) ApplyDragHotkey(enabled bool, spec string) error {
	return a.shortcutOnUI(func() error {
		if a.shortcuts.capture {
			return fmt.Errorf("录制期间拖拽快捷键已暂停，结束录制后重试")
		}
		return a.applyHotkeyOnUIThread(enabled, spec)
	})
}

var installLegacyMouseHook = func(instance uintptr) (uintptr, error) {
	h, _, err := procSetWindowsHookExW.Call(whMouseLL, lowLevelMouseProcCallback, instance, 0)
	if h == 0 {
		return 0, err
	}
	return h, nil
}

func (a *App) applyHotkeyOnUIThread(enabled bool, specStr string) error {
	if a.hWnd == 0 {
		return fmt.Errorf("托盘尚未就绪")
	}
	if a.shortcuts.capture {
		return nil
	}
	// Appearance/position saves also notify SetHotkeyConfig. Do not close a
	// live drag or uninstall its working hook for an unrelated preference.
	if enabled && a.legacyHotkeyActive && a.mouseHook.hookHandle != 0 && a.mouseHook.spec.IsDragTrigger() && a.mouseHook.spec.Canonical() == specStr {
		return nil
	}
	// Disable delivery before attempting removal, retaining handles for retry.
	a.legacyHotkeyActive = false
	if a.mouseHook.hookHandle != 0 {
		a.mouseHook.spec = config.HotkeySpec{}
		a.mouseHook.btnDown = false
	}
	if a.hotkeyRegistered {
		if err := shortcutUnregister(a.hWnd, hotkeyIDPushClipboard); err != nil {
			return fmt.Errorf("注销旧拖拽快捷键失败: %w", err)
		}
		a.hotkeyRegistered = false
	}
	if a.mouseHook.hookHandle != 0 {
		if err := shortcutRemoveHook(a.mouseHook.hookHandle); err != nil {
			return fmt.Errorf("卸载旧拖拽监听失败: %w", err)
		}
		a.mouseHook = mouseHookState{}
	}
	if a.dropZone != nil && a.dropZone.visible && a.dropZone.dragDriven {
		a.dropZone.hide()
	}
	if !enabled {
		return nil
	}
	spec, err := config.ParseHotkey(specStr)
	if err != nil {
		spec, _ = config.ParseHotkey(config.DefaultQuickSendHotkey)
	}
	if spec.IsMouse() {
		h, err := installLegacyMouseHook(a.hInst)
		if err != nil {
			return fmt.Errorf("安装拖拽监听失败: %w", err)
		}
		a.mouseHook = mouseHookState{spec: spec, hookHandle: h}
		a.legacyHotkeyActive = true
		return nil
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
	if err := shortcutRegister(a.hWnd, hotkeyIDPushClipboard, mods, uintptr(spec.VKCode)); err != nil {
		return fmt.Errorf("注册拖拽快捷键失败: %w", err)
	}
	a.hotkeyRegistered = true
	a.legacyHotkeyActive = true
	return nil
}

func (a *App) cleanupWindowHooksOnUIThread() {
	if a.hWnd == 0 {
		return
	}
	if a.mouseHook.hookHandle != 0 {
		procUnhookWindowsHookEx.Call(a.mouseHook.hookHandle)
		a.mouseHook = mouseHookState{}
	}
	a.cleanupShortcutsOnUIThread()
	if a.offline.hwnd != 0 {
		procDestroyWindow.Call(a.offline.hwnd)
	}
	if a.dropZone != nil {
		a.dropZone.destroy()
		a.dropZone = nil
	}
	if a.hotkeyRegistered {
		procUnregisterHotKey.Call(a.hWnd, hotkeyIDPushClipboard)
		a.hotkeyRegistered = false
	}
}

// UpdateStatus refreshes the tray icon color and hover tooltip safely from any goroutine.
func (a *App) UpdateStatus(connected bool, tooltip string) {
	a.postUI(func() {
		a.currentConnected = connected
		a.currentTooltip = tooltip
		a.modifyNotifyIcon()
	})
}

// ShowNotification displays a Windows tray balloon notification (NIF_INFO) safely from any goroutine.
func (a *App) ShowNotification(title, body string) {
	a.postUI(func() {
		nid := a.baseNID()
		nid.uFlags = nifInfo | nifIcon | nifTip
		copyUTF16(nid.szTip[:], a.currentTooltip)
		copyUTF16(nid.szInfoTitle[:], title)
		copyUTF16(nid.szInfo[:], body)
		nid.dwInfoFlags = niifInfo
		procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
	})
}

// Quit stops the tray message loop safely from any goroutine.
func (a *App) Quit() {
	a.postUI(func() {
		a.deleteNotifyIcon()
		if a.hWnd != 0 {
			procDestroyWindow.Call(a.hWnd)
		}
	})
}

func (a *App) postUI(fn func()) {
	a.mu.Lock()
	hWnd := a.hWnd
	if hWnd == 0 {
		a.mu.Unlock()
		return
	}
	a.pendingActions = append(a.pendingActions, fn)
	a.mu.Unlock()
	procPostMessageW.Call(hWnd, wmInvokeUI, 0, 0)
}

func (a *App) drainUIActions() {
	for {
		a.mu.Lock()
		if len(a.pendingActions) == 0 {
			a.mu.Unlock()
			return
		}
		actions := a.pendingActions
		a.pendingActions = nil
		a.mu.Unlock()

		for _, fn := range actions {
			fn()
		}
	}
}

func (a *App) currentIcon() uintptr {
	if a.currentConnected && a.iconConnected != 0 {
		return a.iconConnected
	}
	if a.iconDisconnected != 0 {
		return a.iconDisconnected
	}
	return a.iconConnected
}

func (a *App) baseNID() notifyIconDataW {
	return notifyIconDataW{
		cbSize:           uint32(unsafe.Sizeof(notifyIconDataW{})),
		hWnd:             a.hWnd,
		uID:              1,
		uCallbackMessage: wmTrayEvent,
		hIcon:            a.currentIcon(),
	}
}

func (a *App) addNotifyIcon() {
	nid := a.baseNID()
	nid.uFlags = nifMessage | nifIcon | nifTip
	copyUTF16(nid.szTip[:], a.currentTooltip)
	procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
}

func (a *App) modifyNotifyIcon() {
	nid := a.baseNID()
	nid.uFlags = nifIcon | nifTip
	copyUTF16(nid.szTip[:], a.currentTooltip)
	procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
}

func (a *App) deleteNotifyIcon() {
	if a.hWnd == 0 {
		return
	}
	nid := a.baseNID()
	procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
}

func (a *App) showContextMenu() {
	hMenu, _, _ := procCreatePopupMenu.Call()
	if hMenu == 0 {
		return
	}
	defer procDestroyMenu.Call(hMenu)

	var st MenuState
	if a.cb.GetMenuState != nil {
		st = a.cb.GetMenuState()
	}
	appendMenuItem(hMenu, mfString, cmdProgress, "正在传输…")
	appendMenuItem(hMenu, mfString, cmdPickFiles, "选择文件发送…")

	// Submenu: 默认发送目标
	a.menuGroup, a.menuTargets = st.GroupGeneration, nil
	hSubMenu, _, _ := procCreatePopupMenu.Call()
	if hSubMenu != 0 {
		flags := uintptr(mfString)
		if st.DefaultID == "" {
			flags |= mfChecked
		}
		if len(st.Targets) > 1 {
			appendMenuItem(hSubMenu, flags, cmdAutomatic, "多台设备时询问")
			appendMenuSeparator(hSubMenu)
		}
		if len(st.Targets) == 0 {
			appendMenuItem(hSubMenu, mfString|mfGrayed, 0, "（暂无其他设备）")
		} else {
			for i, t := range st.Targets {
				if cmdTargetBase+i > cmdTargetMax {
					break
				}
				a.menuTargets = append(a.menuTargets, t)
				flags := uintptr(mfString)
				if t.Active {
					flags |= mfChecked
				}
				label := strings.ReplaceAll(fmt.Sprintf("%d · %s · %s · %s", t.Number, t.Name, t.Platform, t.Presence), "&", "&&")
				appendMenuItem(hSubMenu, flags, uintptr(cmdTargetBase+i), label)
			}
		}
		appendSubMenu(hMenu, hSubMenu, "默认发送目标")
	}

	appendMenuSeparator(hMenu)

	autoFlags := uintptr(mfString)
	if st.AutoStart {
		autoFlags |= mfChecked
	}
	appendMenuItem(hMenu, autoFlags, cmdToggleAuto, "开机自动启动")

	appendMenuItem(hMenu, mfString, cmdShowQR, "显示配对二维码")
	appendMenuItem(hMenu, mfString, cmdOpenConfig, "配置服务器与密钥…")
	appendMenuItem(hMenu, mfString, cmdOpenCache, "打开接收文件夹")
	appendMenuItem(hMenu, mfString, cmdClearCache, "清理缓存")
	appendMenuSeparator(hMenu)
	appendMenuItem(hMenu, mfString, cmdQuit, "退出 AirClip")

	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWindow.Call(a.hWnd)
	procTrackPopupMenu.Call(
		hMenu,
		tpmRightButton|tpmLeftAlign|tpmBottomAlign,
		uintptr(pt.x),
		uintptr(pt.y),
		0,
		a.hWnd,
		0,
	)
	procPostMessageW.Call(a.hWnd, wmNull, 0, 0)
}

func (a *App) handleCommand(id uint16) {
	runAsync := func(fn func()) {
		if fn != nil {
			go fn()
		}
	}
	if int(id) >= cmdTargetBase && int(id) <= cmdTargetMax {
		idx := int(id) - cmdTargetBase
		if idx >= 0 && idx < len(a.menuTargets) && a.cb.OnSelectTarget != nil {
			t := a.menuTargets[idx]
			go a.cb.OnSelectTarget(a.menuGroup, t.PeerVersion, t.DeviceID)
		}
		return
	}
	switch id {
	case cmdAutomatic:
		if a.cb.OnSelectTarget != nil {
			go a.cb.OnSelectTarget(a.menuGroup, 0, "")
		}
	case cmdPickFiles:
		runAsync(a.cb.OnPickFiles)
	case cmdShowQR:
		runAsync(a.cb.OnShowQR)
	case cmdProgress:
		if a.cb.OnTransfers != nil {
			runAsync(a.cb.OnTransfers)
		} else {
			a.panel.open(false)
		}
	case cmdPending:
		a.panel.open(true)
	case cmdOpenConfig:
		runAsync(a.cb.OnOpenConfig)
	case cmdToggleAuto:
		runAsync(a.cb.OnToggleAuto)
	case cmdOpenCache:
		runAsync(a.cb.OnOpenCacheDir)
	case cmdClearCache:
		runAsync(a.cb.OnClearCache)
	case cmdQuit:
		if a.cb.OnQuit != nil {
			go a.cb.OnQuit()
		} else {
			a.Quit()
		}
	}
}

func wndProc(hWnd uintptr, msg uint32, wParam, lParam uintptr) uintptr {
	activeAppMu.RLock()
	app := activeApp
	activeAppMu.RUnlock()

	if app != nil {
		if app.taskbarCreatedMsg != 0 && msg == app.taskbarCreatedMsg {
			app.addNotifyIcon()
			app.panel.shellRestart()
			return 0
		}

		switch msg {
		case wmInvokeUI:
			app.drainUIActions()
			return 0
		case wmTrayEvent:
			event := uint32(lParam & 0xFFFF)
			switch event {
			case wmRButtonUp, wmContextM:
				app.showContextMenu()
			case wmLButtonUp:
				if app.cb.OnHome != nil {
					go app.cb.OnHome()
				} else {
					app.showContextMenu()
				}
			}
			return 0
		case wmCommand:
			cmdID := uint16(wParam & 0xFFFF)
			app.handleCommand(cmdID)
			return 0
		case wmTimer:
			if wParam == progressTimer {
				app.panel.tick()
				return 0
			}
			if wParam == probeTimer {
				moveDragProbe(app)
				return 0
			}
		case wmFileDrag:
			valid := app.legacyHotkeyActive && dragProbe.left > 0 && app.mouseHook.btnDown && wParam == 0
			stopDragProbe()
			if valid && app.dropZone != nil {
				app.dropZone.show(true)
			}
			return 0
		case wmShowDropZone:
			if app.dropZone != nil && app.dropZone.preview {
				return 0
			}
			if wParam != 0 && (!app.legacyHotkeyActive || !app.mouseHook.btnDown) {
				return 0
			}
			if wParam != 0 && dragProbe.hwnd != 0 {
				dragProbe.left = 12
				moveDragProbe(app)
				procSetTimer.Call(app.hWnd, probeTimer, 30, 0)
				return 0
			}
			if app.dropZone != nil {
				app.dropZone.show(wParam != 0)
			}
			return 0
		case wmHideDropZoneDelayed:
			stopDragProbe()
			if app.dropZone != nil && app.dropZone.visible && app.dropZone.dragDriven {
				app.dropZone.scheduleAutoHide(220)
			}
			return 0
		case wmQuickSendHotkey:
			if !app.shortcuts.capture && app.legacyHotkeyActive && app.cb.OnPushClipboard != nil {
				go app.cb.OnPushClipboard()
			}
			return 0
		case wmHotKey:
			if wParam == hotkeyIDPushClipboard {
				if !app.shortcuts.capture && app.legacyHotkeyActive && app.cb.OnPushClipboard != nil {
					go app.cb.OnPushClipboard()
				}
			} else {
				app.handleRegisteredShortcut(wParam)
			}
			return 0
		case wmDestroy:
			app.cleanupWindowHooksOnUIThread()
			procPostQuitMessage.Call(0)
			return 0
		}
	}

	ret, _, _ := procDefWindowProcW.Call(hWnd, uintptr(msg), wParam, lParam)
	return ret
}

func appendMenuItem(hMenu, flags, id uintptr, label string) {
	p, err := windows.UTF16PtrFromString(label)
	if err != nil {
		return
	}
	procAppendMenuW.Call(hMenu, flags, id, uintptr(unsafe.Pointer(p)))
}

func appendMenuSeparator(hMenu uintptr) {
	procAppendMenuW.Call(hMenu, mfSeparator, 0, 0)
}

func appendSubMenu(hMenu, hSubMenu uintptr, label string) {
	p, err := windows.UTF16PtrFromString(label)
	if err != nil {
		return
	}
	procAppendMenuW.Call(hMenu, mfString|mfPopup, hSubMenu, uintptr(unsafe.Pointer(p)))
}

func createIconFromDIB(dib []byte) uintptr {
	if len(dib) == 0 {
		return 0
	}
	hIcon, _, _ := procCreateIconFromResourceEx.Call(
		uintptr(unsafe.Pointer(&dib[0])),
		uintptr(len(dib)),
		1,          // fIcon = TRUE
		0x00030000, // dwVer
		32,         // cxDesired
		32,         // cyDesired
		0,          // Flags
	)
	return hIcon
}

func copyUTF16(dst []uint16, s string) {
	if len(dst) == 0 {
		return
	}
	u16, err := windows.UTF16FromString(s)
	if err != nil {
		dst[0] = 0
		return
	}
	if len(u16) > len(dst) {
		u16 = u16[:len(dst)]
		u16[len(u16)-1] = 0
	}
	copy(dst, u16)
}
