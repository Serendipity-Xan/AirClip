package tray

import (
	"fmt"

	"syscall"
	"time"
	"unsafe"

	"airclip/pc-windows/internal/transfer"
	"golang.org/x/sys/windows"
)

const (
	progressTimer = 46
	cmdProgress   = 1017
	cmdPending    = 1018
)

var sendWindowMessage = modUser32.NewProc("SendMessageW")
var progressCallback = syscall.NewCallback(progressProc)

type PendingFile struct {
	ID       string `json:"transfer_id"`
	Name     string `json:"filename"`
	Expires  int64  `json:"expires_at"`
	InFlight bool   `json:"in_flight"`
}
type progressRow struct {
	key, label, subtitle  string
	ids                   []string
	percent               int
	paused, remote, group bool
}
type progressPanel struct {
	app                                 *App
	handle, icon                        uintptr
	percent, scroll, capacity           int
	fonts                               dropZoneOverlay
	selected                            map[string]bool
	rows                                []progressRow
	active, opened, pending, confirming bool
	detail, message                     string
	revision                            int
	button                              taskbarButton
}

func progressIcon(percent int) []byte {
	return TaskbarIconDIB(percent, "running", "")
}
func percentOf(done, total int64) int {
	if total <= 0 {
		return 0
	}
	return min(100, int(float64(done)*100/float64(total)))
}
func progressRows(vs []transfer.View, detail string) ([]progressRow, int) {
	type aggregate struct {
		row                progressRow
		done, total, speed int64
		count, complete    int
		peer               string
	}
	groups := map[string]*aggregate{}
	var order []string
	var done, total int64
	for _, v := range vs {
		done += v.Bytes
		total += max(v.Size, int64(0))
		if detail != "" && v.Batch != detail {
			continue
		}
		key := v.Batch
		if detail != "" {
			key = v.ID
		}
		g := groups[key]
		if g == nil {
			dir := "来自 "
			if v.Sending {
				dir = "发往 "
			}
			g = &aggregate{row: progressRow{key: key, label: v.Name, paused: true, remote: true, group: detail == "" && v.Total > 1}, peer: dir + v.Peer, count: v.Total}
			groups[key] = g
			order = append(order, key)
		}
		g.total += max(v.Size, int64(0))
		g.done += v.Bytes
		g.speed += v.Speed
		if v.State == transfer.Done {
			g.complete++
			continue
		}
		g.row.ids = append(g.row.ids, v.ID)
		g.row.paused = g.row.paused && v.State == transfer.Paused
		g.row.remote = g.row.remote && v.RemotePaused
	}
	var out []progressRow
	for _, key := range order {
		g := groups[key]
		r := g.row
		if len(r.ids) == 0 {
			continue
		}
		if r.group {
			r.label = fmt.Sprintf("%d 个文件 · 已完成 %d 项  ›", g.count, g.complete)
		}
		r.percent = percentOf(g.done, g.total)
		state := fmt.Sprintf("%.1f MB/s", float64(g.speed)/(1<<20))
		if r.paused {
			state = "已暂停"
		}
		if r.remote {
			state = "对方已暂停"
		}
		r.subtitle = fmt.Sprintf("%s · %d%% · %s", g.peer, r.percent, state)
		out = append(out, r)
	}
	return out, percentOf(done, total)
}
func (p *progressPanel) init(a *App) {
	p.app = a
	p.selected = make(map[string]bool)
	p.percent = -1
	name, _ := windows.UTF16PtrFromString("AirClipProgressPanel")
	title, _ := windows.UTF16PtrFromString("AirClip · 正在传输")
	wc := wndClassExW{cbSize: uint32(unsafe.Sizeof(wndClassExW{})), lpfnWndProc: progressCallback, hInstance: a.hInst, lpszClassName: name}
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	// The transfer button needs a HWND, not a full-sized restore rectangle
	// on the user's monitor. Only the legacy panel needs position().
	p.handle, _, _ = procCreateWindowExW.Call(0x40000, uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(title)), wsPopup|0xa0000, 0, 0, 1, 1, 0, 0, a.hInst, 0)
	if p.handle != 0 {
		if p.isProxy() {
			p.configurePreview()
		} else {
			p.position()
		}
		procSetTimer.Call(a.hWnd, progressTimer, 250, 0)
	}
}
func (p *progressPanel) destroy() {
	procKillTimer.Call(p.app.hWnd, progressTimer)
	p.button.close()
	if p.handle != 0 {
		procDestroyWindow.Call(p.handle)
		p.handle = 0
	}
	if p.icon != 0 {
		procDestroyIcon.Call(p.icon)
	}
	p.fonts.releaseFonts()
}
func (p *progressPanel) ring(percent int) {
	p.setFrame(TaskbarFrame{State: "running", Percent: percent})
}
func (p *progressPanel) setFrame(frame TaskbarFrame) {
	if p.icon != 0 && p.button.frame == frame {
		return
	}
	icon := createIconFromDIB(TaskbarIconDIB(frame.Percent, frame.State, frame.Color))
	if icon == 0 {
		return
	}
	for _, which := range []uintptr{0, 1} {
		sendWindowMessage.Call(p.handle, 0x80, which, icon)
	}
	if p.icon != 0 {
		procDestroyIcon.Call(p.icon)
	}
	p.icon = icon
	p.button.frame = frame
	p.percent = frame.Percent
	p.invalidatePreview()
}
func (p *progressPanel) tick() {
	if p.handle == 0 {
		return
	}
	if read := p.app.cb.TaskbarFrame; read != nil {
		if frame, ok := read(); ok {
			p.present(frame)
		}
	}
	if p.opened && !p.pending {
		p.rows, p.percent = progressRows(transfer.Snapshot(), p.detail)
	}
	if p.opened {
		p.scroll = min(p.scroll, max(0, len(p.rows)-p.capacity))
		procInvalidateRect.Call(p.handle, 0, 0)
	}
}
func (p *progressPanel) reset(detail string) { p.detail = detail; p.scroll = 0; clear(p.selected) }
func (p *progressPanel) collapse() {
	wasOpen := p.opened
	p.opened = false
	p.pending = false
	p.reset("")
	if wasOpen && p.isProxy() {
		procShowWindow.Call(p.handle, swHide)
		p.positionProxy()
		p.configurePreview()
	}
	if p.active {
		procShowWindow.Call(p.handle, 7)
	} else {
		procShowWindow.Call(p.handle, swHide)
	}
}
func (p *progressPanel) open(pending bool) {
	if p.handle == 0 {
		return
	}
	p.pending = pending
	p.reset("")
	p.opened = true
	p.configurePreview()
	p.message = "暂无传输任务"
	if pending {
		p.loadPending("")
	}
	p.position()
	p.tick()
	procShowWindow.Call(p.handle, 9)
	procSetForegroundWindow.Call(p.handle)
}
func (p *progressPanel) position() {
	var cur point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&cur)))
	mon := cursorMonitor(cur)
	var dpi, y int32
	if monitorDPI.Find() == nil {
		monitorDPI.Call(mon, 0, uintptr(unsafe.Pointer(&dpi)), uintptr(unsafe.Pointer(&y)))
	}
	if dpi == 0 {
		dpi = 96
	}
	if p.fonts.dpi != dpi {
		p.fonts.setFonts(dpi)
	}
	mi := monitorInfo{cbSize: uint32(unsafe.Sizeof(monitorInfo{}))}
	procGetMonitorInfoW.Call(mon, uintptr(unsafe.Pointer(&mi)))
	work := mi.rcWork
	px := p.fonts.px
	p.capacity = max(1, min(6, int((work.Bottom-work.Top-px(132))/px(86))))
	w, h := px(464), px(int32(102+86*p.capacity))
	x := work.Left + (work.Right-work.Left-w)/2
	procSetWindowPos.Call(p.handle, 0, uintptr(x), uintptr(work.Bottom-h-px(10)), uintptr(w), uintptr(h), swpNoActivate)
}
func (p *progressPanel) loadPending(id string) {
	if p.app.cb.Outgoing == nil {
		return
	}
	p.message = "正在同步…"
	p.rows = nil
	p.revision++
	rev := p.revision
	go func() {
		items, err := p.app.cb.Outgoing(id)
		p.app.postUI(func() {
			if !p.pending || p.revision != rev {
				return
			}
			p.message = "没有等待接收的文件"
			if err != nil {
				p.message = "暂存列表不可用，请检查服务器和版本"
				return
			}
			for _, item := range items {
				p.rows = append(p.rows, progressRow{key: item.ID, label: item.Name, remote: item.InFlight, subtitle: time.Unix(item.Expires, 0).Format("01-02 15:04 到期")})
			}
		})
	}()
}
func progressProc(h uintptr, msg uint32, w, l uintptr) uintptr {
	activeAppMu.RLock()
	a := activeApp
	activeAppMu.RUnlock()
	if a != nil && a.panel.handle == h {
		p := &a.panel
		switch msg {
		case wmDwmSendIconicThumbnail:
			if p.sendThumbnail(l) {
				return 0
			}
		case wmPaint:
			if p.opened {
				p.paint()
				return 0
			}
		case wmEraseBkgnd:
			return 1
		case 0x112: // WM_SYSCOMMAND: intercept SC_RESTORE and SC_MAXIMIZE
			if command := w & 0xfff0; (command == 0xf120 || command == 0xf030) && p.activateTransfer() {
				return 0
			}
		case 16:
			p.collapse()
			return 0
		case 6:
			if w&0xffff != 0 {
				if p.activateTransfer() {
					return 0
				}
				if !p.opened {
					p.opened = true
					p.pending = false
					p.position()
					p.tick()
				}
			} else if p.opened && !p.confirming {
				p.collapse()
			}
		case wmKeyDown:
			if w == vkEscape {
				p.collapse()
				return 0
			}
		case 0x20a:
			if int16(w>>16) > 0 {
				p.scroll = max(0, p.scroll-1)
			} else {
				p.scroll = min(max(0, len(p.rows)-p.capacity), p.scroll+1)
			}
			procInvalidateRect.Call(h, 0, 0)
			return 0
		case wmLButtonUp:
			if dpi := int(p.fonts.dpi); dpi > 0 {
				p.click(int(int16(l))*96/dpi, int(int16(l>>16))*96/dpi)
			}
			return 0
		}
	}
	r, _, _ := procDefWindowProcW.Call(h, uintptr(msg), w, l)
	return r
}

func (p *progressPanel) paint() {
	var ps paintStruct
	dc, _, _ := procBeginPaint.Call(p.handle, uintptr(unsafe.Pointer(&ps)))
	if dc == 0 {
		return
	}
	defer procEndPaint.Call(p.handle, uintptr(unsafe.Pointer(&ps)))
	procSetBkMode.Call(dc, transparentBk)
	px := func(v int) int32 { return p.fonts.px(int32(v)) }
	area := func(x, y, w, h int) rect { return rect{px(x), px(y), px(x + w), px(y + h)} }
	fill := func(x, y, w, h int, c uintptr) {
		b, _, _ := procCreateSolidBrush.Call(c)
		r := area(x, y, w, h)
		procFillRect.Call(dc, uintptr(unsafe.Pointer(&r)), b)
		procDeleteObject.Call(b)
	}
	text := func(s string, x, y, width int, c uintptr, title bool) {
		r := area(x, y, width, 30)
		f := p.fonts.fontSub
		if title {
			f = p.fonts.fontTitle
		}
		old, _, _ := procSelectObject.Call(dc, f)
		procSetTextColor.Call(dc, c)
		drawWinText(dc, s, &r, dtSingleLine|dtVCenter|dtEndEllipsis)
		procSelectObject.Call(dc, old)
	}
	bg, card, white, muted := rgbColor(15, 23, 42), rgbColor(30, 41, 59), rgbColor(244, 247, 255), rgbColor(180, 196, 216)
	blue, orange, red := rgbColor(90, 169, 255), rgbColor(255, 180, 81), rgbColor(255, 116, 127)
	fill(0, 0, 465, 103+p.capacity*86, bg)
	title := "正在传输"
	if p.detail != "" {
		title = "‹  传输详情"
	}
	if p.pending {
		title = "待对方接收"
	}
	text(title, 17, 10, 186, white, true)
	text("×", 426, 10, 28, white, true)
	if p.pending {
		text("刷新", 18, 50, 80, blue, false)
	} else {
		text(fmt.Sprintf("总进度 %d%%", max(0, p.percent)), 262, 10, 145, blue, false)
		text("全选", 18, 50, 52, blue, false)
		text(fmt.Sprintf("已选 %d", len(p.selected)), 76, 50, 110, muted, false)
		text("暂停", 242, 50, 56, orange, false)
		text("继续", 310, 50, 56, blue, false)
		text("删除", 384, 50, 56, red, false)
	}
	if len(p.rows) == 0 {
		text(p.message, 26, 112, 408, muted, false)
		return
	}
	for i := p.scroll; i < len(p.rows) && i < p.scroll+p.capacity; i++ {
		y := 88 + 86*(i-p.scroll)
		r := p.rows[i]
		fill(12, y, 440, 78, card)
		x := 28
		if !p.pending {
			check := "□"
			if p.selected[r.key] {
				check = "☑"
			}
			text(check, 24, y+19, 32, blue, true)
			x = 58
		}
		text(r.label, x, y+4, 260, white, false)
		text(r.subtitle, x, y+32, 267, muted, false)
		if p.pending {
			if r.remote {
				text("领取中", 370, y+20, 72, muted, false)
			} else {
				text("撤回", 386, y+20, 55, red, false)
			}
			continue
		}
		fill(x, y+64, 255, 4, rgbColor(72, 86, 107))
		fill(x, y+64, 255*r.percent/100, 4, blue)
		if r.paused {
			text("继续", 327, y+19, 56, blue, false)
		} else if !r.remote {
			text("暂停", 327, y+19, 56, orange, false)
		}
		text("删除", 392, y+19, 52, red, false)
	}
	if len(p.rows) > p.capacity {
		fill(456, 88+p.scroll*86*p.capacity/len(p.rows), 4, max(8, 86*p.capacity*p.capacity/len(p.rows)), muted)
	}
}
func (p *progressPanel) click(x, y int) {
	defer p.tick()
	if y < 45 {
		if x >= 406 {
			p.collapse()
		} else if p.detail != "" {
			p.reset("")
		}
		return
	}
	if y < 88 {
		if p.pending {
			if x < 100 {
				p.loadPending("")
			}
			return
		}
		if x < 74 {
			if len(p.selected) == len(p.rows) {
				clear(p.selected)
			} else {
				for _, r := range p.rows {
					p.selected[r.key] = true
				}
			}
			return
		}
		if x < 230 {
			return
		}
		var ids []string
		for _, r := range p.rows {
			if p.selected[r.key] {
				ids = append(ids, r.ids...)
			}
		}
		state := transfer.Paused
		if x >= 370 {
			state = transfer.Cancelled
		} else if x >= 300 {
			state = transfer.Running
		}
		p.control(ids, state, true)
		return
	}
	i := p.scroll + (y-88)/86
	if i >= len(p.rows) || i >= p.scroll+p.capacity || (y-88)%86 >= 78 {
		return
	}
	r := p.rows[i]
	if p.pending {
		if x >= 375 && !r.remote && r.key != "" {
			msg, err := windows.UTF16PtrFromString("撤回服务器上的暂存项目「" + r.label + "」？本机原件会保留。")
			if err != nil {
				return
			}
			title, _ := windows.UTF16PtrFromString("AirClip · 撤回暂存")
			p.confirming = true
			answer, _, _ := procMessageBoxW.Call(p.handle, uintptr(unsafe.Pointer(msg)), uintptr(unsafe.Pointer(title)), 0x124)
			p.confirming = false
			if answer == 6 {
				p.loadPending(r.key)
			}
		}
		return
	}
	switch {
	case x < 54:
		if p.selected[r.key] {
			delete(p.selected, r.key)
		} else {
			p.selected[r.key] = true
		}
	case x < 320:
		if r.group {
			p.reset(r.key)
		}
	case x >= 380:
		p.control(r.ids, transfer.Cancelled, r.group)
	case r.paused:
		p.control(r.ids, transfer.Running, false)
	case !r.remote:
		p.control(r.ids, transfer.Paused, false)
	}
}
func (p *progressPanel) control(ids []string, state string, confirm bool) {
	if len(ids) == 0 {
		return
	}
	if confirm && state == transfer.Cancelled {
		msg, _ := windows.UTF16PtrFromString(fmt.Sprintf("停止这 %d 项传输？未完成的临时文件和暂存会被清理，原件和已完成的文件会保留。", len(ids)))
		title, _ := windows.UTF16PtrFromString("AirClip · 删除任务")
		p.confirming = true
		answer, _, _ := procMessageBoxW.Call(p.handle, uintptr(unsafe.Pointer(msg)), uintptr(unsafe.Pointer(title)), 0x124)
		p.confirming = false
		if answer != 6 {
			return
		}
	}
	transfer.Apply(ids, state, p.detail == "")
	clear(p.selected)
}
