package main

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

type pickerRow struct {
	ID, Label, Platform string
	reason, pin         string
	source, checking    bool
	ctx                 context.Context
	presence            func() map[string]pickerPresence
	Number              int
	Online              bool
	guard               *pickerGuard
	disabled            bool
}

const (
	pickerListID      = 101
	pickerRadioID     = 102
	pickerCancel      = 0x8001 // WM_APP + 1, confined to this dialog
	pickerHeaderID    = 103
	pickerDefaultText = "本次选择设置为默认设备"
	pickerSourceText  = "本次选择设置为默认拉取来源"
)

var (
	pickerGate     sync.Mutex
	pickerUser     = windows.NewLazySystemDLL("user32.dll")
	pickerSend     = pickerUser.NewProc("SendMessageW")
	pickerKeyState = pickerUser.NewProc("GetKeyState")
	// One callback per process, never a closure over a particular send operation.
	pickerCallback = windows.NewCallback(pickerDialogProc)
)

type pickerSnapshot struct {
	rows         []pickerRow
	shortcuts    [10]int // index + 1; zero is absent, -1 is ambiguous
	allowDefault bool
	view         *pickerView
}

func newPickerSnapshot(rows []pickerRow, allowDefault bool) pickerSnapshot {
	p := pickerSnapshot{rows: slices.Clone(rows), allowDefault: allowDefault}
	for i, row := range p.rows {
		if n := row.Number; n >= 1 && n <= 9 {
			if p.shortcuts[n] == 0 {
				p.shortcuts[n] = i + 1
			} else {
				p.shortcuts[n] = -1
			}
		}
	}
	return p
}

// Once invalid, a frozen row stays invalid even if a device reappears.
func (p *pickerSnapshot) enabled(i int) bool {
	if i < 0 || i >= len(p.rows) {
		return false
	}
	r := &p.rows[i]
	if r.ctx != nil && r.ctx.Err() != nil {
		return false
	}
	if !r.disabled && r.guard != nil && !r.guard.valid(r.guard.store.Network(), r.ID) {
		r.disabled = true
	}
	return !r.disabled && r.ID != ""
}

func (p *pickerSnapshot) shortcut(key, flags uintptr, ctrl, other bool) int {
	if !ctrl || other || flags&(1<<30) != 0 { // previous key state: ignore auto-repeat
		return -1
	}
	if key >= 0x61 && key <= 0x69 { // VK_NUMPAD1..9
		key = key - 0x60 + '0'
	}
	if key >= '1' && key <= '9' && p.shortcuts[key-'0'] > 0 {
		if i := p.shortcuts[key-'0'] - 1; p.enabled(i) {
			return i
		}
	}
	return -1
}

func (p *pickerSnapshot) result(index int, checked bool) (string, bool) {
	if !p.enabled(index) {
		return "", false
	}
	return p.rows[index].ID, p.allowDefault && checked
}

func (p *pickerSnapshot) line(i int) string {
	r := p.rows[i]
	status := "离线"
	if r.disabled {
		status = "已失效"
		if r.reason != "" {
			status = r.reason
		}
	} else if r.checking {
		status = "确认中"
	} else if r.Online {
		status = "在线"
	}
	key := fmt.Sprintf("%d", r.Number)
	if n := r.Number; !r.disabled && n >= 1 && n <= 9 && p.shortcuts[n] == i+1 {
		key = "Ctrl+" + key
	}
	label := strings.Join(strings.Fields(strings.ReplaceAll(r.Label, "\x00", " ")), " ")
	if label == "" {
		label = r.ID
	}
	return fmt.Sprintf("  %s     %s     %s", key, status, label)
}

// Standard DLGTEMPLATE followed by DWORD-aligned DLGITEMTEMPLATEs. Dialog
// units let Windows scale all controls together with the dialog font.
func pickerTemplate(title string, count int, allowDefault bool) []uint16 {
	const width = 296
	listHeight := 26 * min(count, 9)
	height, controls := listHeight+32, 2
	if allowDefault {
		height += 20
		controls++
	}
	// WS_POPUP | WS_CAPTION | WS_SYSMENU | DS_CENTER | DS_SETFONT | DS_MODALFRAME
	data := []uint16{0x08c0, 0x80c8, 0, 0, uint16(controls), 0, 0, width, uint16(height), 0, 0}
	text := func(s string) {
		data = append(data, utf16.Encode([]rune(strings.ReplaceAll(s, "\x00", " ")))...)
		data = append(data, 0)
	}
	text(title)
	data = append(data, 10)
	text("Microsoft YaHei UI")
	item := func(class, id uint16, style uint32, top, h int, caption string) {
		if len(data)%2 != 0 {
			data = append(data, 0)
		}
		style |= 0x50000000 // WS_CHILD | WS_VISIBLE
		data = append(data, uint16(style), uint16(style>>16), 0, 0, 9, uint16(top), width-18, uint16(h), id, 0xffff, class)
		text(caption)
		data = append(data, 0)
	}
	item(0x82, pickerHeaderID, 0, 6, 14, pickerHint(false, title == "选择拉取来源"))
	// LISTBOX: vertical/horizontal scrolling, no sort or implicit row reordering.
	item(0x83, pickerListID, 0x00310150, 22, listHeight, "")
	if allowDefault {
		label := pickerDefaultText
		if title == "选择拉取来源" {
			label = pickerSourceText
		}
		item(0x80, pickerRadioID, 0x00010002, listHeight+27, 18, label)
	}
	return data
}

func pickerDialogProc(hwnd, msg, w, l uintptr) uintptr {
	switch msg {
	case 0x136, 0x138, 0x135, 0x134: // WM_CTLCOLORDLG / STATIC / BTN / LISTBOX
		if v, ok := pickerViews.Load(hwnd); ok {
			return v.(*pickerView).control(w, l)
		}
	case 0x2b: // WM_DRAWITEM (LBS_OWNERDRAWFIXED | LBS_HASSTRINGS)
		if w == pickerListID && l != 0 {
			if v, ok := pickerViews.Load(hwnd); ok {
				v.(*pickerView).draw((*pickerDrawItem)(*(*unsafe.Pointer)(unsafe.Pointer(&l))))
			}
			return 1
		}
	case 0x110: // WM_INITDIALOG
		return 1
	case 0x111: // WM_COMMAND
		switch w {
		case pickerRadioID: // BN_CLICKED
			if l != 0 {
				checked, _, _ := pickerSend.Call(l, 0xf0, 0, 0) // BM_GETCHECK
				pickerSend.Call(l, 0xf1, checked^1, 0)          // BM_SETCHECK
			}
			return 1
		case 2: // IDCANCEL
		default:
			return 0
		}
		fallthrough
	case 0x10: // WM_CLOSE: wake the private loop, never post WM_QUIT.
		pickerUser.NewProc("PostMessageW").Call(hwnd, pickerCancel, 0, 0)
		return 1
	}
	return 0
}

type pickerRect struct{ left, top, right, bottom int32 }

type pickerDrawItem struct {
	control, id, index, action, state uint32
	window, dc                        uintptr
	rect                              pickerRect
	data                              uintptr
}

func (v *pickerView) draw(d *pickerDrawItem) {
	c := v.colors
	box := d.rect
	g := pickerGDI.NewProc
	saved, _, _ := g("SaveDC").Call(d.dc)
	defer g("RestoreDC").Call(d.dc, saved)
	g("SetBkMode").Call(d.dc, 1)
	brush, _, _ := g("GetStockObject").Call(18) // DC_BRUSH
	fill := func(rect pickerRect, color uintptr) {
		g("SetDCBrushColor").Call(d.dc, color)
		pickerUser.NewProc("FillRect").Call(d.dc, uintptr(unsafe.Pointer(&rect)), brush)
	}
	fill(box, c.bg)
	if d.index >= uint32(len(v.panel.rows)) {
		return
	}
	i := int(d.index)
	r := v.panel.rows[i]
	ink, icon, status, tone := c.ink, c.accent, "离线", c.muted
	if r.checking {
		status = "确认中"
	} else if r.Online {
		status, tone = "在线", c.online
	}
	if r.disabled {
		ink, icon, status, tone = c.muted, c.muted, "已失效", c.muted
		if r.reason != "" {
			status = r.reason
		}
	} else if d.state&1 != 0 {
		fill(box, c.selected)
	}
	unit := max(int32(1), (box.bottom-box.top)/10)
	x, y := box.left+unit, (box.bottom+box.top)/2
	text := func(s string, left, right int32, align, color uintptr) {
		if left >= right {
			return
		}
		buf, err := windows.UTF16FromString(s)
		if err != nil {
			return
		}
		area := pickerRect{left, box.top, right, box.bottom}
		g("SetTextColor").Call(d.dc, color)
		pickerUser.NewProc("DrawTextW").Call(d.dc, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)-1), uintptr(unsafe.Pointer(&area)), 0x8824|align)
	}
	key := fmt.Sprint(r.Number)
	if n := r.Number; !r.disabled && n >= 1 && n <= 9 && v.panel.shortcuts[n] == i+1 {
		key = "Ctrl + " + key
	}
	fill(pickerRect{x, y - 3*unit, x + 16*unit, y + 3*unit}, c.key)
	text(key, x, x+16*unit, 1, ink)
	x += 19 * unit
	// Outline phone / desktop at the same scale as the dialog font.
	w, h := 5*unit, 3*unit
	if strings.EqualFold(r.Platform, "android") {
		w, h = 3*unit, 5*unit
	}
	frame := pickerRect{x, y - h/2, x + w, y + h/2}
	g("SetDCBrushColor").Call(d.dc, icon)
	pickerUser.NewProc("FrameRect").Call(d.dc, uintptr(unsafe.Pointer(&frame)), brush)
	if w > h {
		fill(pickerRect{x + unit, frame.bottom + unit/2, x + w - unit, frame.bottom + unit/2 + 1}, icon)
	}
	x += 7 * unit
	// Keep status in the viewport even while scrolling a long alias.
	var client pickerRect
	pickerUser.NewProc("GetClientRect").Call(d.window, uintptr(unsafe.Pointer(&client)))
	box.right = client.right
	width := 13 * unit
	if r.reason != "" {
		width = client.right / 2
	}
	label := strings.Join(strings.Fields(strings.ReplaceAll(r.Label, "\x00", " ")), " ")
	if label == "" {
		label = r.ID
	}
	text(label, x, box.right-width-unit, 0, ink)
	if !r.disabled && !r.Online && r.guard != nil && (r.source && r.ID == r.guard.auth.DefaultPullID || !r.source && r.ID == r.guard.auth.DefaultTargetID) {
		tone = c.warn
	}
	text(status, box.right-width, box.right-unit, 2, tone)
}

// Replace the string in place, retaining scroll position and original indices.
func (p *pickerSnapshot) refresh(list uintptr) bool {
	changed, valid := p.syncRows()
	if !valid {
		return false
	}
	for _, i := range changed {
		s, err := windows.UTF16FromString(p.line(i))
		if err != nil {
			return false
		}
		top, _, _ := pickerSend.Call(list, 0x18e, 0, 0)
		pickerSend.Call(list, 0x182, uintptr(i), 0)                                           // LB_DELETESTRING
		idx, _, _ := pickerSend.Call(list, 0x181, uintptr(i), uintptr(unsafe.Pointer(&s[0]))) // LB_INSERTSTRING
		if idx != uintptr(i) {
			return false
		}
		// The owner-drawn view and accessible list share the same snapshot.
		pickerSend.Call(list, 0x197, top, 0)
		pickerUser.NewProc("InvalidateRect").Call(list, 0, 0)
	}
	return true
}

func (p *pickerSnapshot) fill(list uintptr) bool {
	// Keep long aliases and their distinguishing suffixes reachable by scrolling.
	gdi := windows.NewLazySystemDLL("gdi32.dll")
	dc, _, _ := pickerUser.NewProc("GetDC").Call(list)
	if dc == 0 {
		return false
	}
	defer pickerUser.NewProc("ReleaseDC").Call(list, dc)
	font, _, _ := pickerSend.Call(list, 0x31, 0, 0) // WM_GETFONT
	selectObject := gdi.NewProc("SelectObject")
	old, _, _ := selectObject.Call(dc, font)
	defer selectObject.Call(dc, old)
	measure := gdi.NewProc("GetTextExtentPoint32W")
	var extent, fontHeight int32
	for i := range p.rows {
		s, err := windows.UTF16FromString(p.line(i))
		if err != nil {
			return false
		}
		index, _, _ := pickerSend.Call(list, 0x180, 0, uintptr(unsafe.Pointer(&s[0]))) // LB_ADDSTRING
		if int32(index) != int32(i) {
			return false
		}
		var size [2]int32
		measure.Call(dc, uintptr(unsafe.Pointer(&s[0])), uintptr(len(s)-1), uintptr(unsafe.Pointer(&size)))
		fontHeight = max(fontHeight, size[1])
		extent = max(extent, size[0])
	}
	pickerSend.Call(list, 0x194, uintptr(extent+fontHeight*5), 0) // LB_SETHORIZONTALEXTENT
	var rect pickerRect
	pickerUser.NewProc("GetClientRect").Call(list, uintptr(unsafe.Pointer(&rect)))
	if h := rect.bottom / int32(min(len(p.rows), 9)); h > 0 {
		pickerSend.Call(list, 0x1a0, 0, uintptr(h)) // LB_SETITEMHEIGHT
	}
	return true
}

// LB_ITEMFROMPOINT alone also returns the nearest item in empty space.
func pickerHit(list, point uintptr) int {
	hit, _, _ := pickerSend.Call(list, 0x1a9, 0, point)
	var rect pickerRect
	ok, _, _ := pickerSend.Call(list, 0x198, hit&0xffff, uintptr(unsafe.Pointer(&rect))) // LB_GETITEMRECT
	x, y := int32(int16(point)), int32(int16(point>>16))
	if hit>>16 != 0 || int32(ok) < 0 || x < rect.left || x >= rect.right || y < rect.top || y >= rect.bottom {
		return -1
	}
	return int(hit)
}

func pickerDown(vk uintptr) bool {
	state, _, _ := pickerKeyState.Call(vk)
	return state&0x8000 != 0
}

func (p *pickerSnapshot) choose(hwnd, list uintptr) int {
	var msg struct {
		window  uintptr
		message uint32
		w, l    uintptr
		time    uint32
		x, y    int32
		private uint32
	}
	get := pickerUser.NewProc("GetMessageW")
	dialog := pickerUser.NewProc("IsDialogMessageW")
	translate := pickerUser.NewProc("TranslateMessage")
	dispatch := pickerUser.NewProc("DispatchMessageW")
	pressed := -1
	for {
		if r, _, _ := get.Call(uintptr(unsafe.Pointer(&msg)), hwnd, 0, 0); int32(r) <= 0 {
			return -1
		}
		switch msg.message {
		case 0x113: // WM_TIMER
			if msg.window == hwnd {
				if !p.refresh(list) {
					return -1
				}
				continue
			}
		case pickerCancel:
			return -1
		case 0x100: // WM_KEYDOWN
			if msg.w == 0x1b {
				return -1
			}
			other := pickerDown(0x10) || pickerDown(0x12) || pickerDown(0x5b) || pickerDown(0x5c)
			if i := p.shortcut(msg.w, msg.l, pickerDown(0x11), other); i >= 0 && !pickerDown(1) {
				if !p.refresh(list) || !p.enabled(i) {
					continue
				}
				return i
			}
		case 0x201: // WM_LBUTTONDOWN
			pressed = -1
			if msg.window == list {
				pressed = pickerHit(list, msg.l)
			}
		case 0x202: // WM_LBUTTONUP: never commit on a drag to another row.
			if msg.window == list && pressed >= 0 && pressed == pickerHit(list, msg.l) {
				// Let the native list finish the click and release mouse capture.
				dispatch.Call(uintptr(unsafe.Pointer(&msg)))
				if p.refresh(list) && p.enabled(pressed) {
					return pressed
				}
				pressed = -1
				continue
			}
			pressed = -1
		case 0x20a: // WM_MOUSEWHEEL, including when the switch has focus
			pressed = -1
			pickerSend.Call(list, 0x20a, msg.w, msg.l)
			continue
		}
		if handled, _, _ := dialog.Call(hwnd, uintptr(unsafe.Pointer(&msg))); handled == 0 {
			translate.Call(uintptr(unsafe.Pointer(&msg)))
			dispatch.Call(uintptr(unsafe.Pointer(&msg)))
		}
	}
}

func showPeerPicker(title string, rows []pickerRow, allowDefault bool) (id string, remember bool) {
	if len(rows) == 0 || !pickerGate.TryLock() {
		return "", false // Do not queue a second send behind a live picker.
	}
	defer pickerGate.Unlock()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	p := newPickerSnapshot(rows, allowDefault)
	template := pickerTemplate(title, len(rows), allowDefault)
	instance, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetModuleHandleW").Call(0)
	hwnd, _, _ := pickerUser.NewProc("CreateDialogIndirectParamW").Call(instance, uintptr(unsafe.Pointer(&template[0])), 0, pickerCallback, 0)
	if hwnd == 0 {
		return "", false
	}
	p.view = newPickerView(hwnd, &p)
	defer p.view.close()
	defer pickerUser.NewProc("DestroyWindow").Call(hwnd)
	list, _, _ := pickerUser.NewProc("GetDlgItem").Call(hwnd, pickerListID)
	if list == 0 || !p.fill(list) {
		return "", false
	}
	if !p.refresh(list) {
		return "", false
	}
	if timer, _, _ := pickerUser.NewProc("SetTimer").Call(hwnd, 1, 350, 0); timer == 0 {
		return "", false
	}
	defer pickerUser.NewProc("KillTimer").Call(hwnd, 1)
	pickerUser.NewProc("ShowWindow").Call(hwnd, 5)
	pickerUser.NewProc("SetForegroundWindow").Call(hwnd)
	pickerUser.NewProc("SetFocus").Call(list)
	index := p.choose(hwnd, list)
	if index >= 0 && allowDefault {
		checked, _, _ := pickerUser.NewProc("IsDlgButtonChecked").Call(hwnd, pickerRadioID)
		remember = checked == 1
	}
	return p.result(index, remember)
}
