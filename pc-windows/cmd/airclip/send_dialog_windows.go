package main

import (
	"runtime"
	"strings"
	"sync"
	"unicode/utf16"
	"unsafe"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/tray"
	"golang.org/x/sys/windows"
)

// A private, unowned modeless dialog. Only its thread touches the Win32
// controls. Network state belongs to the sender, even while the UI is covered.
var (
	channelUser     = windows.NewLazySystemDLL("user32.dll")
	channelGDI      = windows.NewLazySystemDLL("gdi32.dll")
	channelCallback = windows.NewCallback(channelProc)
	channelWindows  sync.Map // HWND -> *channelDialog
)

const (
	channelCancel  = 101
	channelConfirm = 102
)

type channelView struct {
	id, title, peer, detail, route, explanation, action string
	choice                                              int
	busy, dark                                          bool
	accent                                              string
}

func channelModel(o sendOffer, busy bool) channelView {
	v := channelView{id: o.ID, peer: strings.Join(strings.Fields(strings.ReplaceAll(o.Target, "\x00", " ")), " "), detail: o.Detail, busy: busy}
	switch {
	case o.CanStore && !o.Online:
		v.title, v.route = "本批离线暂存", "服务器暂存 · 仅本批"
		v.explanation = "内容将存到服务器，对方上线后自动下载。"
		v.action, v.choice = "本批离线暂存", explicitStorage
	case o.CanWAN && o.Online:
		v.title, v.explanation = "本批改用公网", "仅允许本批通过公网发送，不会离线暂存。"
		v.route = map[int]string{config.Direct: "仅 P2P 直连", config.Relay: "仅在线中转", config.Direct | config.Relay: "优先 P2P 直连，可在线中转"}[o.WANMask]
		if v.route != "" {
			v.action, v.choice = "本批改用公网", explicitWAN
		}
	default:
		v.title, v.route, v.action = "等待确认通道", "正在重新核验连接…", "暂不可用"
		v.explanation = strings.TrimSuffix(o.Reason, "，本次未发送")
	}
	if busy {
		v.action, v.explanation = "正在连接…", "正在核对本批内容和传输通道…"
	}
	return v
}

func channelTemplate() []uint16 {
	// WS_POPUP | WS_CAPTION | DS_SETFONT | DS_MODALFRAME, WS_EX_APPWINDOW.
	// No system menu, close button, default action, owner or topmost flag.
	data := []uint16{0x00c0, 0x80c0, 0, 4, 6, 0, 0, 246, 150, 0, 0}
	text := func(s string) { data = append(data, utf16.Encode([]rune(s))...); data = append(data, 0) }
	text("AirClip")
	data = append(data, 10)
	text("Microsoft YaHei UI")
	item := func(class, id, x, y, width, height uint16, style uint32, name string) {
		if len(data)%2 != 0 {
			data = append(data, 0)
		}
		style |= 0x50000000
		data = append(data, uint16(style), uint16(style>>16), 0, 0, x, y, width, height, id, 0xffff, class)
		text(name)
		data = append(data, 0)
	}
	for i, top := range []uint16{10, 32, 53, 73} {
		height := uint16(18)
		if i == 3 {
			height = 33
		}
		item(0x82, uint16(110+i), 12, top, 222, height, 0x4000|0x80, "") // SS_ENDELLIPSIS | SS_NOPREFIX
	}
	item(0x80, channelCancel, 12, 112, 102, 26, 0x1000b, "取消发送")
	item(0x80, channelConfirm, 120, 112, 114, 26, 0x1000b, "")
	return data
}

type channelDialog struct {
	q                                                     *windowsSends
	w                                                     *sendSelection
	hwnd, cancel, confirm                                 uintptr
	view                                                  channelView
	pressedID                                             string
	pressedButton                                         uintptr
	background, ink, sub, accent, onAccent, button, brush uintptr
}

func (d *channelDialog) control(id uintptr) uintptr {
	h, _, _ := channelUser.NewProc("GetDlgItem").Call(d.hwnd, id)
	return h
}

func (d *channelDialog) refresh() bool {
	select {
	case <-d.w.promptDone:
		return false
	default:
	}
	d.q.mu.Lock()
	o, busy := d.w.offer, d.q.pending != d.w
	d.q.mu.Unlock()
	if o.ID == "" {
		return false
	}
	v := channelModel(o, busy)
	c := d.q.store.Get()
	v.dark, v.accent = tray.DarkTheme(c.Theme), c.Accent
	if v == d.view {
		return true
	}
	d.view = v
	d.pressedID = ""
	d.colors()
	themeCaption(d.hwnd, v.dark)
	set := func(h uintptr, text string) {
		p, _ := windows.UTF16PtrFromString(text)
		channelUser.NewProc("SetWindowTextW").Call(h, uintptr(unsafe.Pointer(p)))
	}
	set(d.hwnd, "AirClip · "+v.title)
	for i, text := range []string{v.peer, v.detail, v.route, v.explanation} {
		set(d.control(uintptr(110+i)), text)
	}
	set(d.confirm, v.action)
	enable := func(h uintptr, on bool) {
		var flag uintptr
		if on {
			flag = 1
		}
		channelUser.NewProc("EnableWindow").Call(h, flag)
	}
	enable(d.cancel, !busy)
	enable(d.confirm, !busy && v.choice != 0)
	channelUser.NewProc("RedrawWindow").Call(d.hwnd, 0, 0, 0x185) // invalidate, erase, all children, update now
	return true
}

func (d *channelDialog) colors() {
	// COLORREF is BGR.
	pair, ok := map[string][2]uintptr{
		"violet": {0xb94866, 0xffbdce}, "teal": {0x616b00, 0xc9d580}, "green": {0x486d11, 0xaad983},
		"rose": {0x472aa9, 0xbeb2ff}, "amber": {0x00508c, 0x6bb8ff},
	}[d.view.accent]
	if !ok {
		pair = [2]uintptr{0xa95a46, 0xffc3b9}
	}
	d.background, d.ink, d.sub, d.accent, d.onAccent, d.button = 0xfffdfb, 0x321a0c, 0x7a6459, pair[0], 0xffffff, 0xf8f2ed
	if d.view.dark {
		d.background, d.ink, d.sub, d.accent, d.onAccent, d.button = 0x251f20, 0xebe2e4, 0xb4a5a3, pair[1], 0x311612, 0x463330
	}
	if d.brush != 0 {
		channelGDI.NewProc("DeleteObject").Call(d.brush)
	}
	d.brush, _, _ = channelGDI.NewProc("CreateSolidBrush").Call(d.background)
}

type channelRect struct{ left, top, right, bottom int32 }

func (d *channelDialog) drawButton(l uintptr) {
	item := (*struct {
		kind, id, index, action, state uint32
		hwnd, dc                       uintptr
		rect                           channelRect
	})(*(*unsafe.Pointer)(unsafe.Pointer(&l)))
	bg, fg, text := d.button, d.ink, "取消发送"
	if item.hwnd == d.confirm {
		bg, fg, text = d.accent, d.onAccent, d.view.action
	}
	if item.state&4 != 0 {
		bg, fg = d.button, d.sub
	}
	brush, _, _ := channelGDI.NewProc("CreateSolidBrush").Call(bg)
	defer channelGDI.NewProc("DeleteObject").Call(brush)
	r := item.rect
	channelUser.NewProc("FillRect").Call(item.dc, uintptr(unsafe.Pointer(&r)), brush)
	channelGDI.NewProc("SetBkMode").Call(item.dc, 1)
	channelGDI.NewProc("SetTextColor").Call(item.dc, fg)
	if item.state&1 != 0 {
		r.top += 2
	}
	s, _ := windows.UTF16FromString(text)
	channelUser.NewProc("DrawTextW").Call(item.dc, uintptr(unsafe.Pointer(&s[0])), uintptr(len(s)-1), uintptr(unsafe.Pointer(&r)), 0x25)
	if item.state&16 != 0 {
		channelUser.NewProc("DrawFocusRect").Call(item.dc, uintptr(unsafe.Pointer(&r)))
	}
}

func channelProc(h, msg, w, l uintptr) uintptr {
	if msg == 0x10 || msg == 0x111 {
		return 1
	} // WM_CLOSE, WM_COMMAND (incl. IDCANCEL / default button)
	value, ok := channelWindows.Load(h)
	if !ok {
		return 0
	}
	d := value.(*channelDialog)
	switch msg {
	case 0x136, 0x138: // WM_CTLCOLORDLG, WM_CTLCOLORSTATIC
		ink := d.ink
		if l == d.control(112) {
			ink = d.accent
		} else if l != d.control(110) {
			ink = d.sub
		}
		channelGDI.NewProc("SetTextColor").Call(w, ink)
		channelGDI.NewProc("SetBkColor").Call(w, d.background)
		return d.brush
	case 0x2b:
		if l != 0 {
			d.drawButton(l)
			return 1
		}
	case 0x1c, 0x06, 0x1f: // activation change / cancel mode drops a partly completed gesture only
		d.pressedID = ""
	}
	return 0
}

func centerChannel(h uintptr) {
	var cursor [2]int32
	var rect channelRect
	var info struct {
		size         uint32
		screen, work channelRect
		flags        uint32
	}
	info.size = uint32(unsafe.Sizeof(info))
	channelUser.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&cursor)))
	point := channelRect{cursor[0], cursor[1], cursor[0] + 1, cursor[1] + 1}
	monitor, _, _ := channelUser.NewProc("MonitorFromRect").Call(uintptr(unsafe.Pointer(&point)), 2)
	if ok, _, _ := channelUser.NewProc("GetMonitorInfoW").Call(monitor, uintptr(unsafe.Pointer(&info))); ok == 0 {
		return
	}
	for range 2 { // re-center after a per-monitor DPI transition
		channelUser.NewProc("GetWindowRect").Call(h, uintptr(unsafe.Pointer(&rect)))
		x := (info.work.left + info.work.right - rect.right + rect.left) / 2
		y := (info.work.top + info.work.bottom - rect.bottom + rect.top) / 2
		channelUser.NewProc("SetWindowPos").Call(h, 0, uintptr(x), uintptr(y), 0, 0, 0x15)
	}
}

func (d *channelDialog) release(button uintptr) {
	id := d.pressedID
	d.pressedID = ""
	if id == "" || id != d.view.id || button != d.pressedButton || d.view.busy {
		return
	}
	switch button {
	case d.cancel:
		_ = d.q.chooseRoute(id, 0)
	case d.confirm:
		if d.view.choice != 0 {
			_ = d.q.chooseRoute(id, d.view.choice)
		}
	}
}

func (d *channelDialog) loop() {
	var msg struct {
		window  uintptr
		message uint32
		w, l    uintptr
		time    uint32
		x, y    int32
		private uint32
	}
	for {
		if r, _, _ := channelUser.NewProc("GetMessageW").Call(uintptr(unsafe.Pointer(&msg)), d.hwnd, 0, 0); int32(r) <= 0 {
			d.q.mu.Lock()
			if d.q.pending == d.w {
				if stop := d.q.active[d.w]; stop != nil {
					stop(errSendDialog)
				}
			}
			d.q.mu.Unlock()
			return
		}
		if msg.message == 0x113 {
			if !d.refresh() {
				return
			}
			continue
		}
		if msg.message == 0x100 && msg.w == 27 {
			continue
		}
		button := msg.window == d.cancel || msg.window == d.confirm
		if button {
			switch msg.message {
			case 0x201: // WM_LBUTTONDOWN: bind press to the actually displayed action
				d.pressedID, d.pressedButton = d.view.id, msg.window
			case 0x202:
				var r channelRect
				channelUser.NewProc("GetClientRect").Call(msg.window, uintptr(unsafe.Pointer(&r)))
				x, y := int32(int16(msg.l)), int32(int16(msg.l>>16))
				if x >= 0 && x < r.right && y >= 0 && y < r.bottom {
					d.release(msg.window)
				} else {
					d.pressedID = ""
				}
			case 0x100, 0x101:
				if msg.w == 32 || msg.w == 13 {
					if msg.message == 0x100 && msg.l&(1<<30) == 0 {
						d.pressedID, d.pressedButton = d.view.id, msg.window
					}
					if msg.message == 0x101 {
						d.release(msg.window)
					}
					continue
				}
			}
		}
		if used, _, _ := channelUser.NewProc("IsDialogMessageW").Call(d.hwnd, uintptr(unsafe.Pointer(&msg))); used == 0 {
			channelUser.NewProc("TranslateMessage").Call(uintptr(unsafe.Pointer(&msg)))
			channelUser.NewProc("DispatchMessageW").Call(uintptr(unsafe.Pointer(&msg)))
		}
	}
}

func showSendChannel(q *windowsSends, w *sendSelection) error {
	ready := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		data := channelTemplate()
		instance, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetModuleHandleW").Call(0)
		h, _, _ := channelUser.NewProc("CreateDialogIndirectParamW").Call(instance, uintptr(unsafe.Pointer(&data[0])), 0, channelCallback, 0)
		if h == 0 {
			ready <- errSendDialog
			return
		}
		d := &channelDialog{q: q, w: w, hwnd: h}
		channelWindows.Store(h, d)
		defer func() {
			channelUser.NewProc("DestroyWindow").Call(h)
			channelWindows.Delete(h)
			if d.brush != 0 {
				channelGDI.NewProc("DeleteObject").Call(d.brush)
			}
		}()
		d.cancel, d.confirm = d.control(channelCancel), d.control(channelConfirm)
		timer, _, _ := channelUser.NewProc("SetTimer").Call(h, 1, 100, 0)
		if d.cancel == 0 || d.confirm == 0 || timer == 0 || !d.refresh() {
			ready <- errSendDialog
			return
		}
		centerChannel(h)
		channelUser.NewProc("ShowWindow").Call(h, 5)
		ready <- nil
		d.loop()
	}()
	return <-ready
}
