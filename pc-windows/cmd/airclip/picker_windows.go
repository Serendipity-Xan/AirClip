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
	name, hint          string
	reason, pin         string
	source, checking    bool
	isDefault           bool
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
	pickerCloseID     = 2      // IDCANCEL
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
	p.prepareNames()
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
		if p.view != nil {
			pickerUser.NewProc("RedrawWindow").Call(p.view.hwnd, 0, 0, 0x81)
		}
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
	label := r.name
	if r.hint != "" {
		label += " · " + r.hint
	}
	return fmt.Sprintf("  %s     %s     %s", p.keyLabel(i, "+"), r.status(), label)
}

// Standard DLGTEMPLATE followed by DWORD-aligned DLGITEMTEMPLATEs. Dialog
// units let Windows scale all controls together with the dialog font.
func pickerTemplate(title string, count int, allowDefault bool) []uint16 {
	const width = 248
	listHeight := 24 * min(count, 9)
	height, controls := listHeight+68, 2
	if allowDefault {
		controls++
	}
	// WS_POPUP | WS_CLIPCHILDREN | DS_CENTER | DS_SETFONT. The custom
	// heading replaces the system caption. Never give this panel TOPMOST.
	data := []uint16{0x0840, 0x8200, 0, 0, uint16(controls), 0, 0, width, uint16(height), 0, 0}
	text := func(s string) {
		data = append(data, utf16.Encode([]rune(strings.ReplaceAll(s, "\x00", " ")))...)
		data = append(data, 0)
	}
	text(title)
	data = append(data, 10)
	text("Microsoft YaHei UI")
	item := func(class, id uint16, style uint32, x, top, w, h int, caption string) {
		if len(data)%2 != 0 {
			data = append(data, 0)
		}
		style |= 0x50000000 // WS_CHILD | WS_VISIBLE
		data = append(data, uint16(style), uint16(style>>16), 0, 0, uint16(x), uint16(top), uint16(w), uint16(h), id, 0xffff, class)
		text(caption)
		data = append(data, 0)
	}
	// LBS_OWNERDRAWFIXED | LBS_HASSTRINGS | LBS_NOINTEGRALHEIGHT,
	// vertical scroll only. The list is the first keyboard tab stop.
	item(0x83, pickerListID, 0x00210150, 7, 31, width-14, listHeight, "")
	if allowDefault {
		label := pickerDefaultText
		if title == "选择拉取来源" {
			label = pickerSourceText
		}
		item(0x80, pickerRadioID, 0x00010003, 13, listHeight+45, 167, 14, label) // BS_AUTOCHECKBOX
	}
	item(0x80, pickerCloseID, 0x0001000b, width-30, 7, 22, 16, "关闭") // BS_OWNERDRAW
	return data
}

func pickerDialogProc(hwnd, msg, w, l uintptr) uintptr {
	switch msg {
	case 0x136, 0x138, 0x135, 0x134: // WM_CTLCOLORDLG / STATIC / BTN / LISTBOX
		if v, ok := pickerViews.Load(hwnd); ok {
			return v.(*pickerView).control(w, l)
		}
	case 0xf: // WM_PAINT
		if v, ok := pickerViews.Load(hwnd); ok {
			v.(*pickerView).paint()
			return 1
		}
	case 0x2b: // WM_DRAWITEM
		if (w == pickerListID || w == pickerCloseID) && l != 0 {
			if v, ok := pickerViews.Load(hwnd); ok {
				v.(*pickerView).draw((*pickerDrawItem)(*(*unsafe.Pointer)(unsafe.Pointer(&l))))
			}
			return 1
		}
	case 0x110: // WM_INITDIALOG
		return 1
	case 0x111: // WM_COMMAND
		if w != pickerCloseID {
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
	// Only names may ellipsize. ID hints and presence stay in the viewport.
	for i := range p.rows {
		s, err := windows.UTF16FromString(p.line(i))
		if err != nil {
			return false
		}
		index, _, _ := pickerSend.Call(list, 0x180, 0, uintptr(unsafe.Pointer(&s[0]))) // LB_ADDSTRING
		if int32(index) != int32(i) {
			return false
		}
	}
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
				if !p.refresh(list) {
					return -1
				}
				if !p.enabled(i) {
					continue
				}
				return i
			}
		case 0x200: // WM_MOUSEMOVE
			if msg.window == list {
				p.view.hoverRow(list, pickerHit(list, msg.l))
			}
		case 0x2a3: // WM_MOUSELEAVE
			if msg.window == list {
				p.view.hoverRow(list, -1)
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
				if !p.refresh(list) {
					return -1
				}
				if p.enabled(pressed) {
					return pressed
				}
				pressed = -1
				continue
			}
			pressed = -1
		case 0x20a: // WM_MOUSEWHEEL, including when the switch has focus
			pressed = -1
			p.view.hoverRow(list, -1)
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
