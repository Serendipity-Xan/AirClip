package main

import (
	"airclip/pc-windows/assets"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/receiver"
	"airclip/pc-windows/internal/tray"
	"airclip/pc-windows/internal/version"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	webview "github.com/jchv/go-webview2"
	"golang.org/x/sys/windows"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"
)

//go:embed desktop.html
var desktopHTML string

//go:embed desktop.js
var desktopJS string

//go:embed desktop_shared.css
var desktopSharedCSS string

//go:embed desktop_shared.js
var desktopSharedJS string

//go:embed desktop_settings.js
var desktopSettings string

type command struct {
	Seq                                             int64
	Action, ID, Address, State, Value, Alias, Token string
	Mask                                            int
	Version                                         int64
	PeerVersion, ListVersion                        uint64
	Flag, Whole                                     bool
	IDs, Files                                      []string
	Rect                                            [4]int
}

// Sequence zero is reserved for a wake-up on the private child pipe.
const liveWake = "refreshTransfers"

type response struct {
	Seq   int64
	Data  any
	Error string
}
type receiveInbox interface {
	ReceiveCards() []lan.ReceiveCard
	DismissReceiveCards([]lan.ReceiveCard, bool) error
}

type desktop struct {
	sync.Mutex
	probe           homeProbe
	cache           *receiver.Staging
	active          bool
	wakeLive        chan struct{}
	page            string
	sendNotice      *sendNoticeTarget
	handle          func(command) (any, error)
	sends           *windowsSends
	phone           desktopPhonePull
	received        receiveInbox
	taskbarWindow   func(uintptr, uint32)
	dropPreview     desktopDropPreview
	startDark       func() bool
	shortcutApply   func(config.Config, func() error) error
	shortcutCapture func(bool) error
	shortcutMu      sync.Mutex
}

func (d *desktop) open(ctx context.Context, page string) {
	d.navigate(ctx, page, nil)
}

func (d *desktop) navigate(ctx context.Context, page string, notice *sendNoticeTarget) {
	d.Lock()
	d.page, d.sendNotice = page, notice
	if d.active {
		// Wake the existing child without waiting on its pipe. The snapshot
		// still owns navigation, so a newer click can replace this one.
		if page == "live" {
			select {
			case d.wakeLive <- struct{}{}:
			default:
			}
		}
		d.Unlock()
		return
	}
	d.active = true
	d.Unlock()
	go func() {
		defer func() { d.Lock(); d.active = false; d.Unlock() }()
		exe, err := os.Executable()
		if err != nil {
			return
		}
		child := exec.CommandContext(ctx, exe, "--desktop-ui")
		dark := d.startDark == nil || d.startDark()
		child.Env = append(os.Environ(), startupBackground+"="+startupARGB(dark))
		in, err := child.StdinPipe()
		if err != nil {
			return
		}
		defer in.Close()
		out, err := child.StdoutPipe()
		if err != nil {
			return
		}
		defer out.Close()
		if err = child.Start(); err != nil {
			tray.ShowMessageBox("AirClip", err.Error(), true)
			return
		}
		if d.taskbarWindow != nil {
			defer d.taskbarWindow(0, 0)
		}
		dec, enc := json.NewDecoder(out), json.NewEncoder(in)
		var writeMu sync.Mutex
		write := func(res response) {
			writeMu.Lock()
			defer writeMu.Unlock()
			_ = enc.Encode(res)
		}
		var wg sync.WaitGroup
		wake := make(chan struct{}, 1)
		d.Lock()
		d.wakeLive = wake
		d.Unlock()
		wg.Go(func() {
			for range wake {
				d.Lock()
				pending := d.page == "live" && d.wakeLive == wake
				d.Unlock()
				if pending {
					write(response{Data: liveWake})
				}
			}
		})
		for {
			var req command
			if dec.Decode(&req) != nil {
				break
			}
			if req.Action == "nativeWindow" {
				if d.taskbarWindow != nil && req.Version > 0 {
					d.taskbarWindow(uintptr(req.Version), uint32(child.Process.Pid))
				}
				continue
			}
			wg.Add(1)
			reply := func(req command) {
				defer wg.Done()
				v, e := d.handle(req)
				res := response{Seq: req.Seq, Data: v}
				if e != nil {
					res.Error = e.Error()
				}
				write(res)
			}
			// Register pulls in pipe order before EOF can close the session.
			// Network work runs asynchronously in desktopPhonePull.start.
			if req.Action == "pullPhone" || req.Action == "cancelPhone" || req.Action == "dropPreview" {
				reply(req)
			} else {
				go reply(req)
			}
		}
		d.Lock()
		d.wakeLive = nil
		close(wake)
		d.Unlock()
		if d.dropPreview.active {
			_, _ = d.handle(command{Action: "dropPreview", State: "end"})
		}
		d.phone.closeWindow()
		wg.Wait()
		if d.shortcutCapture != nil {
			_ = d.shortcutCapture(false)
		}
		if child.Wait() != nil && ctx.Err() == nil {
			tray.ShowMessageBox("AirClip", "无法启动桌面窗口，请检查 Microsoft Edge WebView2 运行时。托盘仍可使用。", true)
		}
	}()
}

var uiUser = windows.NewLazySystemDLL("user32.dll")
var uiShell = windows.NewLazySystemDLL("shell32.dll")
var setDWMAttribute = windows.NewLazySystemDLL("dwmapi.dll").NewProc("DwmSetWindowAttribute")

// Leave the standard frame and caption buttons intact for native drag, snap
// layouts and accessibility. Windows 10 supports dark mode but not custom colors.
func themeCaption(hwnd uintptr, dark bool) {
	if setDWMAttribute.Find() != nil {
		return
	}
	set := func(attr uintptr, value uint32) bool {
		hr, _, _ := setDWMAttribute.Call(hwnd, attr, uintptr(unsafe.Pointer(&value)), unsafe.Sizeof(value))
		return hr == 0
	}
	// DWM expects COLORREF (0x00BBGGRR).
	mode, text := uint32(0), uint32(0x211b1c)
	if dark {
		mode, text = 1, 0xebe2e3
	}
	if !set(20, mode) { // DWMWA_USE_IMMERSIVE_DARK_MODE
		set(19, mode) // Windows 10 before 20H1
	}
	set(35, uint32(startupColor(dark))) // DWMWA_CAPTION_COLOR
	set(36, text)                       // DWMWA_TEXT_COLOR
}

func focusDesktop(hwnd uintptr) {
	// SW_RESTORE on a maximized window would also undo the user's layout.
	if minimized, _, _ := uiUser.NewProc("IsIconic").Call(hwnd); minimized != 0 {
		uiUser.NewProc("ShowWindow").Call(hwnd, 9)
	}
	uiUser.NewProc("SetForegroundWindow").Call(hwnd)
}

func desktopDocument(key string) string {
	page := strings.Replace(desktopHTML, "__ICON__", base64.StdEncoding.EncodeToString(assets.IconPNG256), 1)
	page = strings.Replace(page, "/*SHARED*/", desktopSharedCSS, 1)
	script := desktopSharedJS + "\n" + desktopSettings + "\n" + strings.Replace(desktopJS, "__KEY__", key, 1)
	script = strings.Replace(script, "__VERSION__", version.String(), 1)
	return strings.Replace(page, "/*APP*/", script, 1)
}

func runDesktop() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	startup := beginDesktopStartup()
	defer startup.finish()
	dir, _ := config.AppDataDir()
	w := webview.NewWithOptions(webview.WebViewOptions{DataPath: filepath.Join(dir, "WebView"), AutoFocus: true, WindowOptions: webview.WindowOptions{Title: "AirClip", Width: 1040, Height: 740, Center: true, IconId: 1}})
	if w == nil {
		os.Exit(2)
	}
	defer w.Destroy()
	w.SetSize(680, 510, webview.HintMin)
	hwnd := uintptr(w.Window())
	if startup.host == 0 {
		startup.attach(hwnd)
	}
	startup.resize() // Bring the cover above the newly embedded WebView.
	themeCaption(hwnd, startup.dark)
	dec, enc := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	if enc.Encode(command{Action: "nativeWindow", Version: int64(hwnd)}) != nil {
		return
	}
	var writeMu, pendingMu sync.Mutex
	var nextSeq atomic.Int64
	pending := map[int64]chan response{}
	closed := false
	go func() {
		for {
			var res response
			if dec.Decode(&res) != nil {
				break
			}
			if res.Seq == 0 && res.Data == liveWake {
				// Fixed code only. An early wake before script load is harmless:
				// first paint and the periodic fallback both read the same slot.
				w.Dispatch(func() {
					focusDesktop(hwnd)
					w.Eval(`if (typeof poll === 'function') poll()`)
				})
				continue
			}
			pendingMu.Lock()
			ch := pending[res.Seq]
			delete(pending, res.Seq)
			pendingMu.Unlock()
			if ch != nil {
				ch <- res
			}
		}
		pendingMu.Lock()
		closed = true
		for id, ch := range pending {
			delete(pending, id)
			close(ch)
		}
		pendingMu.Unlock()
		w.Dispatch(func() { w.Terminate() })
	}()
	request := func(q command) (any, error) {
		q.Seq = nextSeq.Add(1)
		ch := make(chan response, 1)
		pendingMu.Lock()
		if closed {
			pendingMu.Unlock()
			return nil, errors.New("后台已退出")
		}
		pending[q.Seq] = ch
		pendingMu.Unlock()
		writeMu.Lock()
		err := enc.Encode(q)
		writeMu.Unlock()
		if err != nil {
			pendingMu.Lock()
			delete(pending, q.Seq)
			pendingMu.Unlock()
			w.Dispatch(func() { w.Terminate() })
			return nil, errors.New("后台已退出")
		}
		res, ok := <-ch
		if !ok {
			return nil, errors.New("后台已退出")
		}
		if res.Error != "" {
			return nil, errors.New(res.Error)
		}
		return res.Data, nil
	}
	var selected command
	var picking bool
	submit := func(selection command, paths []string) {
		if len(paths) == 0 {
			return
		}
		_, err := request(command{Action: "drop", ID: selection.ID, Version: selection.Version, PeerVersion: selection.PeerVersion, ListVersion: selection.ListVersion, Value: selection.Value, Files: paths})
		if err != nil {
			tray.ShowMessageBox("AirClip", err.Error(), true)
		} else {
			w.Dispatch(func() { w.Eval(`toast('已提交发送')`) })
		}
	}
	drop := newDropWindow(hwnd, func(paths []string) { submit(selected, paths) })
	var b [24]byte
	_, _ = rand.Read(b[:])
	key := hex.EncodeToString(b[:])
	err := w.Bind("airclip", func(token string, q command) (any, error) {
		if token != key || q.Action == "drop" || q.Action == "nativeWindow" {
			return nil, errors.New("无效的窗口请求")
		}
		switch q.Action {
		case "firstFrame":
			startup.reveal()
			return nil, nil
		case "theme":
			if startup.dark != q.Flag {
				startup.dark = q.Flag
				if startup.cover != 0 {
					uiUser.NewProc("InvalidateRect").Call(startup.cover, 0, 0)
					uiUser.NewProc("UpdateWindow").Call(startup.cover)
				}
			}
			themeCaption(hwnd, q.Flag)
			return nil, nil
		case "picker":
			// A WebView2 callback must return before a modal message loop starts.
			// Keep both the HWND and the selected file paths in native code.
			if !picking {
				picking = true
				w.Dispatch(func() {
					defer func() { picking = false }()
					focusDesktop(hwnd)
					paths, err := tray.PickFiles(hwnd, "选择发送文件")
					if err != nil {
						tray.ShowMessageBox("AirClip", err.Error(), true)
						return
					}
					submit(q, paths)
				})
			}
			return nil, nil
		case "rect":
			selected = q
			r := q.Rect
			if r[2] <= 0 || r[3] <= 0 {
				uiUser.NewProc("ShowWindow").Call(drop, 0)
			} else {
				uiUser.NewProc("SetWindowPos").Call(drop, 0, uintptr(r[0]), uintptr(r[1]), uintptr(r[2]), uintptr(r[3]), 0x50)
			}
			return nil, nil
		case "focus":
			visible, _, _ := uiUser.NewProc("IsWindowVisible").Call(drop)
			_, _ = request(command{Action: "visible", Flag: visible != 0})
			focusDesktop(hwnd)
			return nil, nil
		case "folder":
			return chooseFolder(hwnd), nil
		}
		return request(q)
	})
	if err != nil {
		os.Exit(2)
	}
	w.SetHtml(startupDocument(key, startup.dark))
	w.Run()
}

// Keep Explorer paths native: an almost transparent child over the drop target
// handles HDROP so even a multi-GB file never crosses the JavaScript bridge.
func newDropWindow(parent uintptr, onDrop func([]string)) uintptr {
	name, _ := windows.UTF16PtrFromString("STATIC")
	h, _, _ := uiUser.NewProc("CreateWindowExW").Call(0x80000, uintptr(unsafe.Pointer(name)), 0, 0x40000100, 0, 0, 0, 0, parent, 0, 0, 0)
	uiUser.NewProc("SetLayeredWindowAttributes").Call(h, 0, 1, 2)
	var prev uintptr
	callback := syscall.NewCallback(func(h, m, w, l uintptr) uintptr {
		if m == 0x233 {
			defer uiShell.NewProc("DragFinish").Call(w)
			query := uiShell.NewProc("DragQueryFileW")
			n, _, _ := query.Call(w, 0xffffffff, 0, 0)
			var paths []string
			for i := uintptr(0); i < n; i++ {
				size, _, _ := query.Call(w, i, 0, 0)
				buf := make([]uint16, size+1)
				query.Call(w, i, uintptr(unsafe.Pointer(&buf[0])), size+1)
				paths = append(paths, windows.UTF16ToString(buf))
			}
			onDrop(paths)
			return 0
		}
		v, _, _ := uiUser.NewProc("CallWindowProcW").Call(prev, h, m, w, l)
		return v
	})
	prev, _, _ = uiUser.NewProc("SetWindowLongPtrW").Call(h, ^uintptr(3), callback)
	uiShell.NewProc("DragAcceptFiles").Call(h, 1)
	return h
}
func chooseFolder(owner uintptr) string {
	var path [windows.MAX_PATH]uint16
	title, _ := windows.UTF16PtrFromString("选择接收文件保存位置")
	info := struct {
		owner, root     uintptr
		display, title  *uint16
		flags           uint32
		callback, param uintptr
		image           int32
	}{owner: owner, display: &path[0], title: title, flags: 0x51}
	pidl, _, _ := uiShell.NewProc("SHBrowseForFolderW").Call(uintptr(unsafe.Pointer(&info)))
	if pidl == 0 {
		return ""
	}
	defer windows.NewLazySystemDLL("ole32.dll").NewProc("CoTaskMemFree").Call(pidl)
	ok, _, _ := uiShell.NewProc("SHGetPathFromIDListW").Call(pidl, uintptr(unsafe.Pointer(&path[0])))
	if ok == 0 {
		return ""
	}
	return windows.UTF16ToString(path[:])
}
