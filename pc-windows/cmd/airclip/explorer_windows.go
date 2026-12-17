package main

import (
	"airclip/pc-windows/internal/tray"
	"encoding/json"
	"fmt"
	"golang.org/x/sys/windows"
	"io"
	"os"
	"strings"
	"time"
	"unsafe"
)

// Explorer invokes --send in a separate process. Only accept local, same-user
// peers running this executable. Never put file paths on a network socket.
func pipeEndpoint() *uint16 {
	var session uint32
	if windows.ProcessIdToSessionId(uint32(os.Getpid()), &session) != nil {
		return nil
	}
	name, _ := windows.UTF16PtrFromString(`\\.\pipe\AirClip.SendTo.` + fmt.Sprint(session))
	return name
}
func sameApplication(h windows.Handle, query func(windows.Handle, *uint32) error) bool {
	var pid uint32
	if query(h, &pid) != nil {
		return false
	}
	proc, e := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if e != nil {
		return false
	}
	defer windows.CloseHandle(proc)
	buf := make([]uint16, 32768)
	n := uint32(len(buf))
	if windows.QueryFullProcessImageName(proc, 0, &buf[0], &n) != nil {
		return false
	}
	self, e := os.Executable()
	return e == nil && strings.EqualFold(self, windows.UTF16ToString(buf[:n]))
}
func serveExplorer(name *uint16, ready chan struct{}, send func(string, []string)) {
	if name == nil {
		return
	}
	user, e := windows.GetCurrentProcessToken().GetTokenUser()
	if e != nil {
		return
	}
	sd, e := windows.SecurityDescriptorFromString("D:P(A;;GA;;;" + user.User.Sid.String() + ")")
	if e != nil {
		return
	}
	sa := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}
	for {
		h, e := windows.CreateNamedPipe(name, windows.PIPE_ACCESS_DUPLEX, windows.PIPE_REJECT_REMOTE_CLIENTS, 16, 4096, 131072, 1000, &sa)
		if e != nil {
			return
		}
		if ready != nil {
			close(ready)
			ready = nil
		}
		if e = windows.ConnectNamedPipe(h, nil); e != nil && e != windows.ERROR_PIPE_CONNECTED {
			windows.CloseHandle(h)
			return
		}
		go func() {
			file := os.NewFile(uintptr(h), "AirClip.SendTo")
			defer file.Close()
			if !sameApplication(h, windows.GetNamedPipeClientProcessId) {
				return
			}
			var paths []string
			if json.NewDecoder(io.LimitReader(file, 1<<20)).Decode(&paths) != nil || len(paths) == 0 {
				return
			}
			if _, e := file.Write([]byte{1}); e != nil {
				return
			}
			send("", paths)
		}()
	}
}

func forwardLaunch(launch string, forward func([]string) bool, notify func(string, string, bool)) {
	// The tray takes the mutex before it starts listening. Only retry page
	// requests, never file batches or an already submitted request.
	paths := []string{launch}
	deadline := time.Now().Add(1500 * time.Millisecond)
	for !forward(paths) {
		if launch == "::airclip-home::" {
			return
		}
		if !time.Now().Before(deadline) {
			notify("AirClip 未能打开页面", "无法连接托盘，请稍后重试或重新启动 AirClip。", true)
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func forwardExplorer(paths []string) bool { return forwardToPipe(pipeEndpoint(), paths) }
func forwardToPipe(name *uint16, paths []string) bool {
	if name == nil || len(paths) == 0 {
		return false
	}
	open := func() (windows.Handle, error) {
		return windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
	}
	h, e := open()
	if e == windows.ERROR_PIPE_BUSY {
		windows.NewLazySystemDLL("kernel32.dll").NewProc("WaitNamedPipeW").Call(uintptr(unsafe.Pointer(name)), 1500)
		h, e = open()
	}
	if e != nil {
		return false
	}
	f := os.NewFile(uintptr(h), "AirClip.SendTo")
	defer f.Close()
	if !sameApplication(h, windows.GetNamedPipeServerProcessId) {
		return false
	}
	if json.NewEncoder(f).Encode(paths) != nil {
		return false
	}
	var ack [1]byte
	// If the acknowledgement is lost, never automatically resubmit the batch.
	if _, e = io.ReadFull(f, ack[:]); e != nil || ack[0] != 1 {
		tray.ShowMessageBox("AirClip", "未收到托盘确认，请检查正在传输列表。", true)
	}
	return true
}
