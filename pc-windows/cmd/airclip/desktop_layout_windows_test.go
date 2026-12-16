package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"image/png"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/jchv/go-webview2/pkg/edge"
	"golang.org/x/sys/windows"
)

//go:embed testdata/desktop_layout.js
var desktopLayoutScript string

//go:embed testdata/mac_layout.js
var macLayoutScript string

// From pc-windows, set AIRCLIP_LAYOUT_DIR to an absolute directory under
// ../dist, then run go test -count=1 -v -run '^TestDesktopLayout$' ./cmd/airclip.
// A separate process owns the STA, message loop and disposable WebView profile.
func TestDesktopLayout(t *testing.T) {
	testLayout(t, "AIRCLIP_LAYOUT_DIR", false)
}

// Exercise the Mac web resources offline with a synthetic Swift bridge. The
// native WKWebView and its command handler are covered separately on macOS.
func TestMacLayout(t *testing.T) {
	testLayout(t, "AIRCLIP_MAC_LAYOUT_DIR", true)
}

func testLayout(t *testing.T, env string, mac bool) {
	out := os.Getenv(env)
	if out == "" {
		t.Skipf("set %s to enable WebView2 layout checks", env)
	}
	if runtime.GOARCH != "amd64" {
		t.Skip("the native zoom call uses the Windows x64 floating point ABI")
	}
	dist, err := filepath.Abs("../../../dist")
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(dist, out)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		t.Fatalf("%s must be an absolute subdirectory of %s", env, dist)
	}
	if err := os.MkdirAll(out, 0700); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("AIRCLIP_LAYOUT_HOST") == "1" {
		runLayoutHost(t, out, mac)
		return
	}
	tmp, err := os.MkdirTemp(dist, "layout-host-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		// WebView2 helpers can briefly keep the profile's metrics file open.
		deadline := time.Now().Add(5 * time.Second)
		for {
			if err := os.RemoveAll(tmp); err == nil {
				return
			} else if time.Now().After(deadline) {
				t.Error(err)
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	}()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^"+t.Name()+"$", "-test.v")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), "AIRCLIP_LAYOUT_HOST=1", "TEMP="+tmp, "TMP="+tmp,
		"APPDATA="+tmp, "LOCALAPPDATA="+tmp, "WEBVIEW2_USER_DATA_FOLDER="+filepath.Join(tmp, "profile"),
		"WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS=--disable-background-networking --disable-background-timer-throttling --disable-backgrounding-occluded-windows --disable-renderer-backgrounding")
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		t.Fatal(err)
	}
}

// The dependency exposes the COM objects but lacks Go wrappers for
// ICoreWebView2.CapturePreview and ICoreWebView2Controller.put_ZoomFactor.
// Slots below include IUnknown's three entries, as in WebView2.h.
func layoutMethod(p unsafe.Pointer, slot int) uintptr {
	return *(*uintptr)(unsafe.Add(*(*unsafe.Pointer)(p), uintptr(slot)*unsafe.Sizeof(uintptr(0))))
}

func runLayoutHost(t *testing.T, out string, mac bool) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := windows.CoInitializeEx(0, windows.COINIT_APARTMENTTHREADED); err != nil && err != syscall.Errno(1) {
		t.Fatal(err)
	}
	defer windows.CoUninitialize()
	// WS_EX_NOACTIVATE | WS_EX_TOOLWINDOW, WS_DISABLED | WS_POPUP. Never
	// activate, capture the screen, or send input to another window.
	class := windows.StringToUTF16Ptr("STATIC")
	offscreen := int32(-24000)
	hwnd, _, err := uiUser.NewProc("CreateWindowExW").Call(0x08000080, uintptr(unsafe.Pointer(class)), 0, 0x88000000,
		uintptr(offscreen), uintptr(offscreen), 1040, 740, 0, 0, 0, 0)
	if hwnd == 0 {
		t.Fatal(err)
	}
	defer uiUser.NewProc("DestroyWindow").Call(hwnd)
	uiUser.NewProc("ShowWindow").Call(hwnd, 4)
	view := edge.NewChromium()
	view.DataPath = os.Getenv("WEBVIEW2_USER_DATA_FOLDER")
	view.SetGlobalPermission(edge.CoreWebView2PermissionStateDeny)
	if !view.Embed(hwnd) {
		t.Fatal("WebView2 initialization failed")
	}
	controller := unsafe.Pointer(view.GetController())
	defer syscall.SyscallN(layoutMethod(controller, 24), uintptr(controller)) // Close
	view.Resize()
	var core unsafe.Pointer
	view.NavigationCompletedCallback = func(sender *edge.ICoreWebView2, _ *edge.ICoreWebView2NavigationCompletedEventArgs) {
		core = unsafe.Pointer(sender)
	}
	var done bool
	finish := func(err error) {
		if err != nil {
			t.Error(err)
		}
		done = true
	}
	checkHR := func(action string, hr uintptr) bool {
		if int32(hr) >= 0 {
			return true
		}
		finish(fmt.Errorf("%s failed: HRESULT %#x", action, uint32(hr)))
		return false
	}
	resume := func() { view.Eval("window.layoutResume()") }
	var stream unsafe.Pointer
	var path string
	// One outstanding preview at a time. The pinned completion handler and
	// vtable live until the message loop exits. WebView2 owns its own reference.
	var pin runtime.Pinner
	defer pin.Unpin()
	unknown, _ := windows.GUIDFromString("{00000000-0000-0000-C000-000000000046}")
	completed, _ := windows.GUIDFromString("{697E05E9-3D8F-45FA-96F4-8FFE1EEDE1D5}")
	vt := [4]uintptr{
		windows.NewCallback(func(self unsafe.Pointer, iid *windows.GUID, out *unsafe.Pointer) uintptr {
			if *iid != unknown && *iid != completed {
				*out = nil
				return 0x80004002
			}
			*out = self
			return 0
		}),
		windows.NewCallback(func(uintptr) uintptr { return 2 }),
		windows.NewCallback(func(uintptr) uintptr { return 1 }),
		windows.NewCallback(func(_ uintptr, hr uintptr) uintptr {
			// Release the host reference before inspecting the saved preview.
			syscall.SyscallN(layoutMethod(stream, 2), uintptr(stream))
			stream = nil
			if checkHR("CapturePreview "+path, hr) {
				resume()
			}
			return 0
		}),
	}
	handler := &vt
	pin.Pin(&vt)
	pin.Pin(&handler)
	create := windows.NewLazySystemDLL("shlwapi.dll").NewProc("SHCreateStreamOnFileEx")
	valid := regexp.MustCompile(`^[a-z0-9-]{1,60}$`)
	var images []string
	view.MessageCallback = func(msg string) {
		var q struct {
			Op, Name, Info string
			Width, Height  int
			Zoom           float64
		}
		if err := json.Unmarshal([]byte(msg), &q); err != nil {
			finish(err)
			return
		}
		switch q.Op {
		case "resize":
			if q.Width < 1 || q.Height < 1 || q.Zoom <= 0 {
				finish(fmt.Errorf("bad size: %s", msg))
				return
			}
			if ok, _, err := uiUser.NewProc("SetWindowPos").Call(hwnd, 0, 0, 0, uintptr(q.Width), uintptr(q.Height), 0x16); ok == 0 {
				finish(err)
				return
			}
			view.Resize()
			hr, _, _ := syscall.SyscallN(layoutMethod(controller, 8), uintptr(controller), uintptr(math.Float64bits(q.Zoom)))
			if checkHR("put_ZoomFactor", hr) {
				resume()
			}
		case "capture":
			if !valid.MatchString(q.Name) || stream != nil || core == nil {
				finish(fmt.Errorf("unexpected preview: %s", msg))
				return
			}
			t.Log(q.Name, q.Info)
			path = filepath.Join(out, q.Name+".png")
			images = append(images, path)
			hr, _, _ := create.Call(uintptr(unsafe.Pointer(windows.StringToUTF16Ptr(path))), 0x1011, 0, 1, 0, uintptr(unsafe.Pointer(&stream)))
			if !checkHR("open "+path, hr) {
				return
			}
			hr, _, _ = syscall.SyscallN(layoutMethod(core, 30), uintptr(core), 0, uintptr(stream), uintptr(unsafe.Pointer(&handler)))
			if !checkHR("CapturePreview", hr) {
				syscall.SyscallN(layoutMethod(stream, 2), uintptr(stream))
			}
		case "issue":
			t.Error(q.Info)
		case "done":
			finish(nil)
		default:
			finish(fmt.Errorf("host received %s", msg))
		}
	}
	if mac {
		web := t.TempDir()
		for _, name := range []string{"mac.html", "mac.js", "mac.css", "desktop_shared.js", "desktop_shared.css", "../../assets/airclip-256.png"} {
			data, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(filepath.Join(web, filepath.Base(name)), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		entry := url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(filepath.Join(web, "mac.html"))}
		view.Init(macLayoutScript)
		view.Navigate(entry.String())
	} else {
		view.Init(desktopLayoutScript)
		view.NavigateToString(desktopDocument("test"))
	}
	var msg struct {
		Window         uintptr
		Message        uint32
		WParam, LParam uintptr
		Time           uint32
		X, Y           int32
		Private        uint32
	}
	get, translate, dispatch := uiUser.NewProc("GetMessageW"), uiUser.NewProc("TranslateMessage"), uiUser.NewProc("DispatchMessageW")
	for !done {
		if r, _, err := get.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0); int32(r) <= 0 {
			t.Fatalf("unexpected end of message loop: %v", err)
		}
		translate.Call(uintptr(unsafe.Pointer(&msg)))
		dispatch.Call(uintptr(unsafe.Pointer(&msg)))
	}
	if len(images) == 0 {
		t.Error("no previews captured")
	}
	for _, p := range images {
		f, err := os.Open(p)
		if err != nil {
			t.Error(err)
			continue
		}
		im, err := png.Decode(f)
		f.Close()
		if err != nil {
			t.Errorf("%s: %v", p, err)
			continue
		}
		if im.Bounds().Dx() < 600 || im.Bounds().Dy() < 400 {
			t.Errorf("unexpected preview size: %s %v", p, im.Bounds())
		}
		// A suspended or hidden WebView can yield a valid but blank PNG.
		blank := true
		for y := 0; blank && y < im.Bounds().Dy(); y += 16 {
			for x := 0; x < im.Bounds().Dx(); x += 16 {
				if im.At(x, y) != im.At(0, 0) {
					blank = false
					break
				}
			}
		}
		if blank {
			t.Errorf("blank preview: %s", p)
		}
	}
}
