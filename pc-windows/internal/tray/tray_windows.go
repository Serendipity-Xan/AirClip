//go:build windows

package tray

import (
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	wmApp       = 0x8000
	wmTrayEvent = wmApp + 1
	wmInvokeUI  = wmApp + 2

	wmDestroy         = 0x0002
	wmCommand         = 0x0111
	wmTimer           = 0x0113
	wmHotKey          = 0x0312
	wmClipboardUpdate = 0x031D
	wmNull            = 0x0000
	wmLButtonUp       = 0x0202
	wmRButtonUp       = 0x0205
	wmContextM        = 0x007B

	modAlt      = 0x0001
	modControl  = 0x0002
	modNoRepeat = 0x4000
	vkS         = 0x53

	hotkeyIDPushClipboard    = 1
	timerIDClipboardDebounce = 1
	clipboardDebounceMs      = 250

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

	cmdStatus          = 1001
	cmdPushClipboard   = 1002
	cmdPickFiles       = 1003
	cmdShowQR          = 1004
	cmdOpenConfig      = 1005
	cmdToggleAutoText  = 1006
	cmdToggleAutoImage = 1007
	cmdToggleBatch     = 1008
	cmdToggleImage     = 1009
	cmdToggleAuto      = 1010
	cmdToggleSendTo    = 1011
	cmdOpenCache       = 1012
	cmdClearCache      = 1013
	cmdQuit            = 1014

	cmdTargetBase = 2000
	cmdTargetMax  = 2199
)

var (
	modUser32   = windows.NewLazySystemDLL("user32.dll")
	modShell32  = windows.NewLazySystemDLL("shell32.dll")
	modKernel32 = windows.NewLazySystemDLL("kernel32.dll")

	procRegisterClassExW              = modUser32.NewProc("RegisterClassExW")
	procCreateWindowExW               = modUser32.NewProc("CreateWindowExW")
	procDestroyWindow                 = modUser32.NewProc("DestroyWindow")
	procDefWindowProcW                = modUser32.NewProc("DefWindowProcW")
	procGetMessageW                   = modUser32.NewProc("GetMessageW")
	procTranslateMessage              = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW              = modUser32.NewProc("DispatchMessageW")
	procPostMessageW                  = modUser32.NewProc("PostMessageW")
	procPostQuitMessage               = modUser32.NewProc("PostQuitMessage")
	procCreatePopupMenu               = modUser32.NewProc("CreatePopupMenu")
	procAppendMenuW                   = modUser32.NewProc("AppendMenuW")
	procTrackPopupMenu                = modUser32.NewProc("TrackPopupMenu")
	procDestroyMenu                   = modUser32.NewProc("DestroyMenu")
	procGetCursorPos                  = modUser32.NewProc("GetCursorPos")
	procSetForegroundWindow           = modUser32.NewProc("SetForegroundWindow")
	procCreateIconFromResourceEx      = modUser32.NewProc("CreateIconFromResourceEx")
	procDestroyIcon                   = modUser32.NewProc("DestroyIcon")
	procRegisterWindowMessageW        = modUser32.NewProc("RegisterWindowMessageW")
	procAddClipboardFormatListener    = modUser32.NewProc("AddClipboardFormatListener")
	procRemoveClipboardFormatListener = modUser32.NewProc("RemoveClipboardFormatListener")
	procSetTimer                      = modUser32.NewProc("SetTimer")
	procKillTimer                     = modUser32.NewProc("KillTimer")
	procRegisterHotKey                = modUser32.NewProc("RegisterHotKey")
	procUnregisterHotKey              = modUser32.NewProc("UnregisterHotKey")
	procShellNotifyIconW              = modShell32.NewProc("Shell_NotifyIconW")
	procShellExecuteW                 = modShell32.NewProc("ShellExecuteW")
	procGetModuleHandleW              = modKernel32.NewProc("GetModuleHandleW")
	procCreateMutexW                  = modKernel32.NewProc("CreateMutexW")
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
	DeviceID string
	Name     string
	Platform string
	Online   bool
	Active   bool
}

// MenuState holds the live status & checkmark state shown in the right-click menu.
type MenuState struct {
	Connected       bool
	StatusText      string
	Tooltip         string
	ActiveTarget    string
	Targets         []TargetOption
	AutoSyncText    bool
	AutoSyncImage   bool
	HotkeyEnabled   bool
	BatchAtomic     bool
	SingleImgBitmap bool
	AutoStart       bool
	SendToEnabled   bool
}

// Callbacks connects tray menu actions, clipboard listener, and global hotkey to application handlers.
type Callbacks struct {
	GetMenuState       func() MenuState
	OnPushClipboard    func()
	OnPickFiles        func()
	OnSelectTarget     func(deviceID string)
	OnClipboardChanged func()
	OnToggleAutoText   func()
	OnToggleAutoImage  func()
	OnShowQR           func()
	OnOpenConfig       func()
	OnToggleBatch      func()
	OnToggleImage      func()
	OnToggleAuto       func()
	OnToggleSendTo     func()
	OnOpenCacheDir     func()
	OnClearCache       func()
	OnQuit             func()
}

// App manages the native Windows system tray icon, popup menu, balloon notifications,
// WM_CLIPBOARDUPDATE listener, and global Ctrl+Alt+S hotkey.
type App struct {
	cb Callbacks

	mu                sync.Mutex
	hWnd              uintptr
	iconConnected     uintptr
	iconDisconnected  uintptr
	currentConnected  bool
	currentTooltip    string
	hotkeyRegistered  bool
	clipListenerAdded bool
	menuTargetIDs     []string
	taskbarCreatedMsg uint32
	pendingActions    []func()
	ready             chan struct{}
	readyOnce         sync.Once
}

var (
	activeAppMu sync.RWMutex
	activeApp   *App
)

// NewApp creates a pure-Go Win32 system tray controller.
func NewApp(cb Callbacks) *App {
	return &App{
		cb:             cb,
		currentTooltip: "AirClip · 启动中",
		ready:          make(chan struct{}),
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

	wc := wndClassExW{
		cbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
		lpfnWndProc:   syscall.NewCallback(wndProc),
		hInstance:     hInst,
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

	a.iconConnected = createIconFromDIB(BuildIconDIBResource(true))
	a.iconDisconnected = createIconFromDIB(BuildIconDIBResource(false))
	defer func() {
		if a.iconConnected != 0 {
			procDestroyIcon.Call(a.iconConnected)
		}
		if a.iconDisconnected != 0 {
			procDestroyIcon.Call(a.iconDisconnected)
		}
	}()

	a.mu.Lock()
	a.hWnd = hWnd
	a.mu.Unlock()

	hotkeyEnabled := false
	if a.cb.GetMenuState != nil {
		st := a.cb.GetMenuState()
		a.currentConnected = st.Connected
		if st.Tooltip != "" {
			a.currentTooltip = st.Tooltip
		}
		hotkeyEnabled = st.HotkeyEnabled
	}

	if r, _, _ := procAddClipboardFormatListener.Call(hWnd); r != 0 {
		a.clipListenerAdded = true
	}
	if hotkeyEnabled {
		a.applyHotkeyOnUIThread(true)
	}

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

// SetHotkeyEnabled dynamically registers or unregisters the global Ctrl+Alt+S hotkey from any goroutine.
func (a *App) SetHotkeyEnabled(enabled bool) {
	a.postUI(func() {
		a.applyHotkeyOnUIThread(enabled)
	})
}

func (a *App) applyHotkeyOnUIThread(enabled bool) {
	if a.hWnd == 0 {
		return
	}
	if enabled {
		if a.hotkeyRegistered {
			return
		}
		// Gracefully ignore conflict if another application already owns Ctrl+Alt+S.
		r, _, _ := procRegisterHotKey.Call(
			a.hWnd,
			hotkeyIDPushClipboard,
			uintptr(modControl|modAlt|modNoRepeat),
			uintptr(vkS),
		)
		if r != 0 {
			a.hotkeyRegistered = true
		}
		return
	}
	if a.hotkeyRegistered {
		procUnregisterHotKey.Call(a.hWnd, hotkeyIDPushClipboard)
		a.hotkeyRegistered = false
	}
}

func (a *App) cleanupWindowHooksOnUIThread() {
	if a.hWnd == 0 {
		return
	}
	procKillTimer.Call(a.hWnd, timerIDClipboardDebounce)
	if a.clipListenerAdded {
		procRemoveClipboardFormatListener.Call(a.hWnd)
		a.clipListenerAdded = false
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
	if st.StatusText == "" {
		st.StatusText = "AirClip"
	}

	appendMenuItem(hMenu, mfString|mfGrayed, cmdStatus, st.StatusText)

	targetLabel := st.ActiveTarget
	if targetLabel != "" {
		appendMenuItem(hMenu, mfString, cmdPushClipboard, fmt.Sprintf("发送当前剪贴板到 %s (Ctrl+Alt+S)", targetLabel))
		appendMenuItem(hMenu, mfString, cmdPickFiles, fmt.Sprintf("选择文件发送到 %s...", targetLabel))
	} else {
		appendMenuItem(hMenu, mfString, cmdPushClipboard, "发送当前剪贴板 (Ctrl+Alt+S)")
		appendMenuItem(hMenu, mfString, cmdPickFiles, "选择文件发送...")
	}

	// Submenu: 默认发送目标
	a.menuTargetIDs = nil
	hSubMenu, _, _ := procCreatePopupMenu.Call()
	if hSubMenu != 0 {
		if len(st.Targets) == 0 {
			appendMenuItem(hSubMenu, mfString|mfGrayed, 0, "（暂无其他设备）")
		} else {
			for i, t := range st.Targets {
				if cmdTargetBase+i > cmdTargetMax {
					break
				}
				a.menuTargetIDs = append(a.menuTargetIDs, t.DeviceID)
				flags := uintptr(mfString)
				if t.Active {
					flags |= mfChecked
				}
				dot := "○"
				statusSuffix := " · 离线"
				if t.Online {
					dot = "●"
					statusSuffix = ""
				}
				plat := t.Platform
				if plat == "" {
					plat = "device"
				}
				label := fmt.Sprintf("%s %s (%s%s)", dot, t.Name, plat, statusSuffix)
				appendMenuItem(hSubMenu, flags, uintptr(cmdTargetBase+i), label)
			}
		}
		appendSubMenu(hMenu, hSubMenu, "默认发送目标")
	}

	appendMenuSeparator(hMenu)

	autoTextFlags := uintptr(mfString)
	if st.AutoSyncText {
		autoTextFlags |= mfChecked
	}
	appendMenuItem(hMenu, autoTextFlags, cmdToggleAutoText, "剪贴板自动同步：文本")

	autoImgFlags := uintptr(mfString)
	if st.AutoSyncImage {
		autoImgFlags |= mfChecked
	}
	appendMenuItem(hMenu, autoImgFlags, cmdToggleAutoImage, "剪贴板自动同步：单张截图")

	batchFlags := uintptr(mfString)
	if st.BatchAtomic {
		batchFlags |= mfChecked
	}
	appendMenuItem(hMenu, batchFlags, cmdToggleBatch, "批量模式：收齐后一次性写入")

	imgFlags := uintptr(mfString)
	if st.SingleImgBitmap {
		imgFlags |= mfChecked
	}
	appendMenuItem(hMenu, imgFlags, cmdToggleImage, "单图优先写入位图")

	autoFlags := uintptr(mfString)
	if st.AutoStart {
		autoFlags |= mfChecked
	}
	appendMenuItem(hMenu, autoFlags, cmdToggleAuto, "开机自动启动")

	sendToFlags := uintptr(mfString)
	if st.SendToEnabled {
		sendToFlags |= mfChecked
	}
	appendMenuItem(hMenu, sendToFlags, cmdToggleSendTo, "资源管理器「发送到 → AirClip」")

	appendMenuSeparator(hMenu)
	appendMenuItem(hMenu, mfString, cmdShowQR, "显示配对二维码")
	appendMenuItem(hMenu, mfString, cmdOpenConfig, "配置服务器与密钥...")
	appendMenuItem(hMenu, mfString, cmdOpenCache, "打开接收缓存文件夹")
	appendMenuItem(hMenu, mfString, cmdClearCache, "清理缓存")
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
		if idx >= 0 && idx < len(a.menuTargetIDs) && a.cb.OnSelectTarget != nil {
			targetID := a.menuTargetIDs[idx]
			go a.cb.OnSelectTarget(targetID)
		}
		return
	}
	switch id {
	case cmdPushClipboard:
		runAsync(a.cb.OnPushClipboard)
	case cmdPickFiles:
		runAsync(a.cb.OnPickFiles)
	case cmdShowQR:
		runAsync(a.cb.OnShowQR)
	case cmdOpenConfig:
		runAsync(a.cb.OnOpenConfig)
	case cmdToggleAutoText:
		runAsync(a.cb.OnToggleAutoText)
	case cmdToggleAutoImage:
		runAsync(a.cb.OnToggleAutoImage)
	case cmdToggleBatch:
		runAsync(a.cb.OnToggleBatch)
	case cmdToggleImage:
		runAsync(a.cb.OnToggleImage)
	case cmdToggleAuto:
		runAsync(a.cb.OnToggleAuto)
	case cmdToggleSendTo:
		runAsync(a.cb.OnToggleSendTo)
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
				app.showContextMenu()
			}
			return 0
		case wmCommand:
			cmdID := uint16(wParam & 0xFFFF)
			app.handleCommand(cmdID)
			return 0
		case wmClipboardUpdate:
			// Reset 250ms debounce timer on the UI thread before notifying clipboard listener.
			procSetTimer.Call(hWnd, timerIDClipboardDebounce, clipboardDebounceMs, 0)
			return 0
		case wmTimer:
			if wParam == timerIDClipboardDebounce {
				procKillTimer.Call(hWnd, timerIDClipboardDebounce)
				if app.cb.OnClipboardChanged != nil {
					go app.cb.OnClipboardChanged()
				}
				return 0
			}
		case wmHotKey:
			if wParam == hotkeyIDPushClipboard && app.cb.OnPushClipboard != nil {
				go app.cb.OnPushClipboard()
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
