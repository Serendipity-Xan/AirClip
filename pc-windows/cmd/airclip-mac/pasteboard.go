package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/receiver"
)

func (a *engine) WriteText(text string) error {
	c := a.store.Get()
	if !c.DisableClipboardWrite {
		return a.emit(event{"event": "publish", "kind": "text", "text": text})
	}
	// Never silently discard a received message when auto-copy is off.
	if err := os.MkdirAll(c.ReceiveDir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(c.ReceiveDir, "AirClip-*.txt")
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		_ = os.Remove(f.Name())
		return errors.Join(err, closeErr)
	}
	return nil
}
func (a *engine) WriteImageDIB([]byte) error {
	return errors.New("macOS 使用原图文件写入剪贴板")
}
func (a *engine) WriteImageFile(path string) error { return a.publish("image", []string{path}) }
func (a *engine) WriteFiles(paths []string) error  { return a.publish("files", paths) }
func (a *engine) publish(kind string, paths []string) error {
	if a.store.Get().DisableClipboardWrite {
		return nil
	}
	return a.emit(event{"event": "publish", "kind": kind, "paths": paths})
}
func (a *engine) delivered(ev receiver.DeliveryEvent) {
	if ev.Err != nil {
		a.notice("error", "接收处理失败，请检查接收文件夹和剪贴板权限")
		return
	}
	if ev.Partial {
		a.notice("error", fmt.Sprintf("仅收到 %d 项，批次不完整", ev.Count))
		return
	}
	if ev.Kind == protocol.KindText && a.store.Get().DisableClipboardWrite {
		a.notice("status", "文本已保存到接收文件夹")
		return
	}
	a.notice("status", fmt.Sprintf("已收到 %d 项 · 来自 %s", ev.Count, ev.FromDeviceName))
}

func containsPairLink(text string) bool {
	return strings.Contains(strings.ToLower(text), "airclip://pair")
}

func canReadClipboard(c config.Config, peer string) bool {
	return otherDevice(&c, peer) && !c.Hidden(peer) && c.Allowed(peer)&config.Local != 0
}

// Unlike an explicit Finder send, a remote pull never expands a directory or
// follows a link. Preflight the whole selection before starting any transfer.
func readableSelection(paths []string) bool { return len(selectionInfo(paths)) != 0 }

func selectionInfo(paths []string) []os.FileInfo {
	infos := make([]os.FileInfo, 0, len(paths))
	for _, path := range paths {
		if !filepath.IsAbs(path) {
			return nil
		}
		entry, err := os.Lstat(path)
		if err != nil || !entry.Mode().IsRegular() {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return nil
		}
		info, err := f.Stat()
		f.Close()
		if err != nil || !os.SameFile(entry, info) {
			return nil
		}
		infos = append(infos, info)
	}
	return infos
}

// The HTTPS handler authenticates the group before asking for a snapshot.
// Each request gets its own short-lived reply channel. Never cache clipboard data.
func (a *engine) snapshot(peer string, local bool) protocol.ClipboardSnapshot {
	c := a.store.Get()
	fail := func(msg string) protocol.ClipboardSnapshot {
		return protocol.ClipboardSnapshot{Kind: "error", Message: msg}
	}
	if !local || !canReadClipboard(c, peer) {
		return fail("此设备不可拉取剪贴板")
	}
	// Discovery supplies a pinned response destination. A request header alone
	// is insufficient to enable reading Finder selections.
	a.peerMu.Lock()
	requester, live := a.livePeerLocked(peer)
	a.peerMu.Unlock()
	allowFiles := c.AllowFilePull && live && requester.DeviceID == peer && requester.LANCertFP != "" && len(requester.LANAddrs) != 0
	a.readMu.Lock()
	if len(a.pending) >= 4 {
		a.readMu.Unlock()
		return fail("剪贴板繁忙，请稍后再试")
	}
	a.seq++
	id := strconv.FormatUint(a.seq, 10)
	reply := make(chan command, 1)
	a.pending[id] = reply
	a.readMu.Unlock()
	defer func() { a.readMu.Lock(); delete(a.pending, id); a.readMu.Unlock() }()
	if err := a.emit(event{"event": "read", "id": id, "allowFiles": allowFiles}); err != nil {
		return fail("无法读取剪贴板")
	}
	select {
	case <-a.ctx.Done():
		return fail("应用已退出")
	case <-time.After(5 * time.Second):
		return fail("读取剪贴板超时")
	case r := <-reply:
		if r.Kind == "files" {
			if !allowFiles || !publicSelection(a.stage, r.Paths) {
				return fail("不允许拉取这些文件")
			}
			approved := selectionInfo(r.Paths)
			if len(approved) == 0 {
				return fail("无法拉取文件，请检查文件共享设置及所选文件")
			}
			// Reserve the sender under the same lock used by manual sends and
			// re-pairing. Never wait for, substitute, or fall back to another peer.
			a.peerMu.Lock()
			defer a.peerMu.Unlock()
			now := a.store.Get()
			p, online := a.livePeerLocked(peer)
			if !online || a.ctx.Err() != nil || now.Token != c.Token || !now.AllowFilePull || !canReadClipboard(now, peer) ||
				p.DeviceID != peer || p.LANCertFP != requester.LANCertFP || len(p.LANAddrs) == 0 {
				return fail("设备或共享设置已更改，请重新请求")
			}
			if a.sending || a.waiting != nil {
				return fail("正在发送其他内容，请稍后再试")
			}
			p.LANOnly = true
			a.startSendLocked(command{Op: "pull", Kind: "files", Target: peer, Paths: r.Paths, approved: approved}, p)
			return protocol.ClipboardSnapshot{Kind: "queued", Message: fmt.Sprintf("已请求传输 %d 个文件", len(r.Paths))}
		}
		if now := a.store.Get(); a.ctx.Err() != nil || now.Token != c.Token || !canReadClipboard(now, peer) {
			return fail("设备或共享设置已更改")
		}
		if r.Kind == protocol.KindText && r.Text != "" && !containsPairLink(r.Text) && !strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Text)), "file://") {
			return protocol.ClipboardSnapshot{Kind: protocol.KindText, MimeType: "text/plain; charset=utf-8", Filename: "clipboard.txt", Body: []byte(r.Text)}
		}
		if r.Kind == protocol.KindImage && len(r.PNG) > 0 {
			return protocol.ClipboardSnapshot{Kind: protocol.KindImage, MimeType: "image/png", Filename: time.Now().Format("screenshot_20060102_150405.png"), Body: r.PNG}
		}
		return protocol.ClipboardSnapshot{Kind: "empty", Message: "Mac 剪贴板没有可共享的内容"}
	}
}
func (a *engine) reply(req command) {
	a.readMu.Lock()
	defer a.readMu.Unlock()
	if ch := a.pending[req.ID]; ch != nil {
		select {
		case ch <- req:
		default:
		}
	}
}
