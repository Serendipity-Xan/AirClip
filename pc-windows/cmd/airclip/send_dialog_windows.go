package main

import (
	"runtime"
	"strings"
	"sync"
	"unicode"
	"unicode/utf16"
	"unsafe"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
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
	platform, hint                                      string
	choice                                              int
	dark                                                bool
	accent                                              string
}

func channelName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, name)
	if name = strings.Join(strings.Fields(name), " "); name == "" {
		return "设备"
	}
	return name
}

func pullChannelModel(peer protocol.DeviceInfo) channelView {
	return pullChannelModelWithHint(peer, peer.Hint())
}

func pullChannelModelWithHint(peer protocol.DeviceInfo, hint string) channelView {
	return channelView{id: peer.DeviceID, peer: channelName(peer.DisplayName()), platform: peer.Platform,
		detail: tray.DevicePlatform(peer.Platform) + "  ·  " + hint, title: "通过公网拉取剪贴板？",
		route: "仅本次在线中转，不会暂存。", explanation: "收到后将替换电脑剪贴板。", action: "使用公网拉取"}
}

func channelModel(o sendOffer) channelView {
	v := channelView{id: o.ID, peer: o.Target, detail: o.Detail, platform: o.platform}
	if idx := strings.LastIndex(o.Target, " · …"); idx >= 0 {
		v.peer, v.hint = o.Target[:idx], o.Target[idx+len(" · "):]
	}
	v.peer = channelName(v.peer)
	switch {
	case o.CanStore && !o.Online:
		v.title = "设备离线"
		v.route, v.explanation = "本批将暂存到服务器，等待设备领取。", "上传前设备上线则直接送达。"
		if o.Unknown {
			v.title = "暂时查不到对方状态"
			v.route = "确认离线后才会暂存，核验失败不会上传。"
		}
		if o.WANMask&config.Direct != 0 {
			v.explanation = "上线则直接送达（公网优先 P2P，可中转）。"
		}
		v.action, v.choice = "公网暂存", explicitStorage
	case o.CanWAN && o.Online:
		v.title, v.explanation = "通过公网发送？", "只发送本批，设备离线时不会暂存。"
		v.route = map[int]string{config.Direct: "仅 P2P 直连", config.Relay: "仅在线中转", config.Direct | config.Relay: "优先 P2P 直连，可在线中转"}[o.WANMask]
		if v.route != "" {
			v.action, v.choice = "使用公网", explicitWAN
		}
	default:
		v.title = "通道暂不可用"
	}
	return v
}

func channelTemplate() []uint16 {
	// WS_POPUP | DS_SETFONT, WS_EX_APPWINDOW. No system frame. The device
	// header is inside the card. No caption, default action or topmost flag.
	data := []uint16{0x0040, 0x8000, 0, 4, 9, 0, 0, 210, 139, 0, 0}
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
	item(0x82, 115, 12, 10, 29, 26, 0xd, "") // SS_OWNERDRAW
	item(0x82, 116, 12, 43, 186, 1, 0xd, "")
	for i, top := range []uint16{9, 25, 52, 70, 85} {
		x := uint16(12)
		if i < 2 {
			x = 49
		}
		item(0x82, uint16(110+i), x, top, 198-x, 15, 0x4000|0x80, "") // SS_ENDELLIPSIS | SS_NOPREFIX
	}
	item(0x80, channelCancel, 12, 104, 78, 25, 0x1000b, "取消")
	item(0x80, channelConfirm, 96, 104, 102, 25, 0x1000b, "")
	return data
}

type channelDialog struct {
	q                                                     *windowsSends
	w                                                     *sendSelection
	hwnd, cancel, confirm                                 uintptr
	view                                                  channelView
	pressedID                                             string
	pressedButton, dpi, stroke                            uintptr
	fonts                                                 [5]uintptr
	pull                                                  channelView
	approved, keyboardFocus                               bool
	pressedKey                                            uintptr
	done                                                  <-chan struct{}
	settings                                              func() config.Config
	background, ink, sub, accent, onAccent, button, brush uintptr
}

func (d *channelDialog) control(id uintptr) uintptr {
	h, _, _ := channelUser.NewProc("GetDlgItem").Call(d.hwnd, id)
	return h
}

func (d *channelDialog) refresh() bool {
	select {
	case <-d.done:
		return false
	default:
	}
	v := d.pull
	if d.q != nil {
		d.q.mu.Lock()
		o, pending := d.w.offer, d.q.pending == d.w
		d.q.mu.Unlock()
		if o.ID == "" || !pending {
			return false
		}
		v = channelModel(o)
		if v.choice == 0 {
			return false
		}
	}
	c := d.settings()
	v.dark, v.accent = tray.DarkTheme(c.Theme), c.Accent
	dpi, _, _ := channelUser.NewProc("GetDpiForWindow").Call(d.hwnd)
	return d.render(v, dpi)
}

func (d *channelDialog) render(v channelView, dpi uintptr) bool {
	if v == d.view && dpi == d.dpi {
		return true
	}
	d.view = v
	d.pressedID = ""
	d.colors()
	if d.brush == 0 || dpi == 0 || (dpi != d.dpi && !d.layout(dpi)) {
		return false
	}
	set := func(h uintptr, text string) {
		p, _ := windows.UTF16PtrFromString(text)
		channelUser.NewProc("SetWindowTextW").Call(h, uintptr(unsafe.Pointer(p)))
	}
	set(d.hwnd, "AirClip · "+v.title)
	detail, route := v.detail, v.route
	if v.hint != "" {
		detail = v.hint + "  ·  " + detail
	}
	if route == "仅在线中转" {
		route = "仅通过公网在线中转。"
	}
	for i, text := range []string{v.peer, detail, v.title, route, v.explanation} {
		set(d.control(uintptr(110+i)), text)
	}
	set(d.confirm, v.action)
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
	d.stroke = 0xeee3da
	if d.view.dark {
		d.stroke = 0x4b3b38
		d.background, d.ink, d.sub, d.accent, d.onAccent, d.button = 0x241c1b, 0xfdf4f3, 0xcdb7b0, pair[1], 0x43211c, 0x3c2e2b
	}
	if d.brush != 0 {
		channelGDI.NewProc("DeleteObject").Call(d.brush)
	}
	d.brush, _, _ = channelGDI.NewProc("CreateSolidBrush").Call(d.background)
}

type channelRect struct{ left, top, right, bottom int32 }

// Set client and window bounds explicitly. The dialog manager's font-based
// units vary with the installed font and must not determine the outside edge.
func (d *channelDialog) layout(dpi uintptr) bool {
	px := func(v int32) uintptr { return uintptr((int32(dpi)*v + 48) / 96) }
	w, h, diameter := px(372), px(260), px(40)
	if ok, _, _ := channelUser.NewProc("SetWindowPos").Call(d.hwnd, 0, 0, 0, w, h, 0x16); ok == 0 {
		return false
	} // no move, reorder or activation
	rgn, _, _ := channelGDI.NewProc("CreateRoundRectRgn").Call(0, 0, w+1, h+1, diameter, diameter)
	if rgn == 0 {
		return false
	}
	if ok, _, _ := channelUser.NewProc("SetWindowRgn").Call(d.hwnd, rgn, 0); ok == 0 {
		channelGDI.NewProc("DeleteObject").Call(rgn)
		return false
	}
	face, _ := windows.UTF16PtrFromString("Microsoft YaHei UI")
	var fonts [5]uintptr
	defer func() {
		for _, f := range fonts {
			if f != 0 {
				channelGDI.NewProc("DeleteObject").Call(f)
			}
		}
	}()
	for i, size := range []int32{16, 12, 18, 14, 15} {
		weight := []uintptr{700, 400, 700, 400, 700}[i]
		fonts[i], _, _ = channelGDI.NewProc("CreateFontW").Call(-px(size), 0, 0, 0, weight, 0, 0, 0, 1, 0, 0, 5, 0, uintptr(unsafe.Pointer(face)))
		if fonts[i] == 0 {
			return false
		}
	}
	for _, item := range []struct {
		id                  uintptr
		x, y, width, height int32
		font                int
	}{
		{115, 21, 20, 44, 44, 0}, {116, 21, 81, 330, 1, 0},
		{110, 79, 19, 272, 25, 0}, {111, 79, 45, 272, 20, 1},
		{112, 21, 95, 330, 27, 2}, {113, 21, 126, 330, 22, 3}, {114, 21, 149, 330, 22, 3},
		{channelCancel, 21, 196, 132, 43, 4}, {channelConfirm, 165, 196, 186, 43, 4},
	} {
		ctrl := d.control(item.id)
		if ctrl == 0 {
			return false
		}
		channelUser.NewProc("SendMessageW").Call(ctrl, 0x30, fonts[item.font], 0)
		if ok, _, _ := channelUser.NewProc("MoveWindow").Call(ctrl, px(item.x), px(item.y), px(item.width), px(item.height), 0); ok == 0 {
			return false
		}
	}
	fonts, d.fonts = d.fonts, fonts
	d.dpi = dpi
	return true
}

func channelRound(dc uintptr, r channelRect, color uintptr, diameter int32) {
	brush, _, _ := channelGDI.NewProc("CreateSolidBrush").Call(color)
	defer channelGDI.NewProc("DeleteObject").Call(brush)
	pen, _, _ := channelGDI.NewProc("GetStockObject").Call(8) // NULL_PEN
	selectObject := channelGDI.NewProc("SelectObject")
	oldPen, _, _ := selectObject.Call(dc, pen)
	oldBrush, _, _ := selectObject.Call(dc, brush)
	channelGDI.NewProc("RoundRect").Call(dc, uintptr(r.left), uintptr(r.top), uintptr(r.right), uintptr(r.bottom), uintptr(diameter), uintptr(diameter))
	selectObject.Call(dc, oldBrush)
	selectObject.Call(dc, oldPen)
}

func (d *channelDialog) drawControl(l uintptr) {
	item := (*struct {
		kind, id, index, action, state uint32
		hwnd, dc                       uintptr
		rect                           channelRect
	})(*(*unsafe.Pointer)(unsafe.Pointer(&l)))
	r := item.rect
	channelUser.NewProc("FillRect").Call(item.dc, uintptr(unsafe.Pointer(&r)), d.brush)
	height := r.bottom - r.top
	switch item.id {
	case 115:
		channelRound(item.dc, r, d.button, height*26/44)
		tray.DrawDeviceIcon(item.dc, int32(d.dpi), d.view.platform, d.view.peer, (r.left+r.right)/2, (r.top+r.bottom)/2, d.accent, d.button)
		return
	case 116:
		brush, _, _ := channelGDI.NewProc("CreateSolidBrush").Call(d.stroke)
		channelUser.NewProc("FillRect").Call(item.dc, uintptr(unsafe.Pointer(&r)), brush)
		channelGDI.NewProc("DeleteObject").Call(brush)
		return
	}
	bg, fg, text := d.button, d.accent, "取消"
	if item.hwnd == d.confirm {
		bg, fg, text = d.accent, d.onAccent, d.view.action
	}
	if item.state&4 != 0 {
		bg, fg = d.button, d.sub
	}
	// ODS_FOCUS also applies on first show and mouse clicks. Only expose
	// the ring during keyboard use, on the focused, enabled button.
	d.drawButton(item.dc, r, bg, d.keyboardFocus && item.state&0x14 == 0x10)
	if d.fonts[4] != 0 {
		oldFont, _, _ := channelGDI.NewProc("SelectObject").Call(item.dc, d.fonts[4])
		defer channelGDI.NewProc("SelectObject").Call(item.dc, oldFont)
	}
	channelGDI.NewProc("SetBkMode").Call(item.dc, 1)
	channelGDI.NewProc("SetTextColor").Call(item.dc, fg)
	if item.state&1 != 0 {
		r.top += 2
	}
	s, _ := windows.UTF16FromString(text)
	channelUser.NewProc("DrawTextW").Call(item.dc, uintptr(unsafe.Pointer(&s[0])), uintptr(len(s)-1), uintptr(unsafe.Pointer(&r)), 0x25)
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
	case 0x14: // WM_ERASEBKGND, the entire non-rectangular window is client area.
		var r channelRect
		channelUser.NewProc("GetClientRect").Call(h, uintptr(unsafe.Pointer(&r)))
		stroke, _, _ := channelGDI.NewProc("CreateSolidBrush").Call(d.stroke)
		channelUser.NewProc("FillRect").Call(w, uintptr(unsafe.Pointer(&r)), stroke)
		channelGDI.NewProc("DeleteObject").Call(stroke)
		channelRound(w, channelRect{1, 1, r.right - 1, r.bottom - 1}, d.background, int32(d.dpi)*40/96-2)
		channelUser.NewProc("SetWindowLongPtrW").Call(h, 0, 1) // DWLP_MSGRESULT
		return 1
	case 0x136, 0x138: // WM_CTLCOLORDLG, WM_CTLCOLORSTATIC
		ink := d.ink
		if l != d.control(110) && l != d.control(112) {
			ink = d.sub
		}
		channelGDI.NewProc("SetTextColor").Call(w, ink)
		channelGDI.NewProc("SetBkColor").Call(w, d.background)
		return d.brush
	case 0x2b:
		if l != 0 {
			d.drawControl(l)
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

func (d *channelDialog) release(button uintptr) bool {
	id := d.pressedID
	d.pressedID = ""
	if id == "" || id != d.view.id || button != d.pressedButton {
		return false
	}
	if d.pull.id != "" {
		if button != d.confirm && button != d.cancel {
			return false
		}
		d.approved = button == d.confirm && id == d.pull.id
		return true
	}
	switch button {
	case d.cancel:
		return d.q.chooseRoute(id, 0) == nil
	case d.confirm:
		return d.view.choice != 0 && d.q.chooseRoute(id, d.view.choice) == nil
	}
	return false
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
			d.abortSend()
			return
		}
		if msg.message == 0x113 {
			if !d.refresh() {
				d.abortSend()
				return
			}
			continue
		}
		d.inputMode(msg.message, msg.w)
		if msg.message == 0x100 && msg.w == 27 {
			d.pressedID = ""
			if d.pull.id != "" || d.q.chooseRoute(d.view.id, 0) == nil {
				return
			}
			continue
		}
		button := msg.window == d.cancel || msg.window == d.confirm
		if button {
			switch msg.message {
			case 0x201: // WM_LBUTTONDOWN: bind press to the actually displayed action
				d.pressedID, d.pressedButton, d.pressedKey = d.view.id, msg.window, 0
			case 0x202:
				var r channelRect
				channelUser.NewProc("GetClientRect").Call(msg.window, uintptr(unsafe.Pointer(&r)))
				x, y := int32(int16(msg.l)), int32(int16(msg.l>>16))
				if d.pressedKey == 0 && x >= 0 && x < r.right && y >= 0 && y < r.bottom {
					if d.release(msg.window) {
						return
					}
				} else {
					d.pressedID = ""
				}
			case 0x100, 0x101:
				if msg.w == 32 || msg.w == 13 {
					focus, _, _ := channelUser.NewProc("GetFocus").Call()
					if focus != msg.window {
						d.pressedID = ""
						continue
					}
					if msg.message == 0x100 && msg.l&(1<<30) == 0 {
						d.pressedID, d.pressedButton, d.pressedKey = d.view.id, msg.window, msg.w
					}
					if msg.message == 0x101 {
						if d.pressedKey == msg.w && d.release(msg.window) {
							return
						}
						d.pressedID = ""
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

func (d *channelDialog) abortSend() {
	if d.q == nil {
		return
	}
	select {
	case <-d.done: // The sender already finished or handed off this batch.
		return
	default:
	}
	d.q.mu.Lock()
	defer d.q.mu.Unlock()
	if d.q.pending == d.w && d.w.offer.ID != "" {
		if stop := d.q.active[d.w]; stop != nil {
			stop(errSendDialog)
		}
	}
}

// Creation is intentionally separate from display and foreground activation.
func (d *channelDialog) createHidden() bool {
	data := channelTemplate()
	instance, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetModuleHandleW").Call(0)
	d.hwnd, _, _ = channelUser.NewProc("CreateDialogIndirectParamW").Call(instance, uintptr(unsafe.Pointer(&data[0])), 0, channelCallback, 0)
	if d.hwnd == 0 {
		return false
	}
	channelWindows.Store(d.hwnd, d)
	d.cancel, d.confirm = d.control(channelCancel), d.control(channelConfirm)
	return d.cancel != 0 && d.confirm != 0
}

func (d *channelDialog) destroy() {
	if d.hwnd == 0 {
		return
	}
	channelUser.NewProc("DestroyWindow").Call(d.hwnd)
	channelWindows.Delete(d.hwnd)
	for _, f := range d.fonts {
		if f != 0 {
			channelGDI.NewProc("DeleteObject").Call(f)
		}
	}
	if d.brush != 0 {
		channelGDI.NewProc("DeleteObject").Call(d.brush)
	}
	d.hwnd = 0
}

func (d *channelDialog) run(ready chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer d.destroy()
	if !d.createHidden() {
		if ready != nil {
			ready <- errSendDialog
		}
		return
	}
	timer, _, _ := channelUser.NewProc("SetTimer").Call(d.hwnd, 1, 100, 0)
	if timer == 0 || !d.refresh() {
		if ready != nil {
			ready <- errSendDialog
		}
		return
	}
	centerChannel(d.hwnd)
	if !d.refresh() { // Moving to another monitor may have changed the DPI.
		if ready != nil {
			ready <- errSendDialog
		}
		return
	}
	channelUser.NewProc("ShowWindow").Call(d.hwnd, 4) // SW_SHOWNOACTIVATE
	channelUser.NewProc("SetForegroundWindow").Call(d.hwnd)
	if ready != nil {
		ready <- nil
	}
	d.loop()
}

func showSendChannel(q *windowsSends, w *sendSelection) error {
	ready := make(chan error, 1)
	d := &channelDialog{q: q, w: w, done: w.promptDone, settings: q.store.Get}
	go d.run(ready)
	return <-ready
}
