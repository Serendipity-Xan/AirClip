package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/receiver"
)

// Bind a single publication to its local transfer IDs. Concurrent deliveries
// must not share a mutable current batch or a global pasteboard failure flag.
type deliveryWriter struct {
	*engine
	delivery receiver.DeliveryEvent
}

func (a *engine) clipboardForDelivery(ev receiver.DeliveryEvent) clipboard.Writer {
	return deliveryWriter{a, ev}
}

func receivedMessage(ev receiver.DeliveryEvent) string {
	return fmt.Sprintf("已收到 %d 项 · 来自 %s", ev.Count, ev.FromDeviceName)
}

func (a *engine) WriteText(text string) error     { return deliveryWriter{engine: a}.WriteText(text) }
func (a *engine) WriteFiles(paths []string) error { return deliveryWriter{engine: a}.WriteFiles(paths) }

func (a deliveryWriter) WriteText(text string) error {
	c := a.store.Get()
	if !c.DisableClipboardWrite {
		return a.publish("text", nil, text)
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
func (a deliveryWriter) WriteImageFile(path string) error {
	return a.publish("image", []string{path}, "")
}
func (a deliveryWriter) WriteFiles(paths []string) error { return a.publish("files", paths, "") }
func (a deliveryWriter) publish(kind string, paths []string, text string) error {
	if a.store.Get().DisableClipboardWrite {
		return nil
	}
	msg := event{"event": "publish", "kind": kind, "ids": a.delivery.TransferIDs, "message": receivedMessage(a.delivery)}
	if a.delivery.Partial {
		msg["partial"] = true
	}
	if kind == "text" {
		msg["text"] = text
	} else {
		msg["paths"] = paths
	}
	return a.emit(msg)
}
func (a *engine) delivered(ev receiver.DeliveryEvent) {
	// The user may toggle automatic copying between two arrivals. Resolve
	// every item using the actual batch decision, even when no write occurs.
	auto := !a.store.Get().DisableClipboardWrite
	status := event{"event": "status", "message": receivedMessage(ev), "ids": ev.TransferIDs, "auto": auto}
	switch {
	case ev.Err != nil:
		status["event"], status["message"] = "error", "接收处理失败，请检查接收文件夹和剪贴板权限"
	case ev.Partial:
		status["partial"] = true
		status["event"], status["message"] = "error", fmt.Sprintf("仅收到 %d 项，批次不完整", ev.Count)
	case ev.Kind == protocol.KindText && !auto:
		status["message"] = "文本已保存到接收文件夹"
	}
	_ = a.emit(status)
}

func containsPairLink(text string) bool {
	return strings.Contains(strings.ToLower(text), "airclip://pair")
}

func canReadClipboard(c config.Config, peer string) bool {
	return otherDevice(&c, peer) && !c.Hidden(peer) && !c.MacRemovedDeviceIDs[peer] && c.Routes[peer].Conflict == 0 && c.Allowed(peer)&config.Local != 0
}

// Unlike an explicit Finder send, a remote pull never expands a directory or
// follows a link. Preflight the whole selection before starting any transfer.
func readableSelection(paths []string) bool {
	_, err := clipboard.ApproveFiles(paths)
	return err == nil
}

// The HTTPS handler authenticates the group before asking for a snapshot.
// Each request gets its own short-lived reply channel. Never cache clipboard data.
func (a *engine) snapshot(peer string, local bool) protocol.ClipboardSnapshot {
	return a.authenticatedSnapshot(peer, local, a.store.Get())
}

func (a *engine) authenticatedSnapshot(peer string, local bool, auth config.Config) protocol.ClipboardSnapshot {
	if !local {
		return protocol.ClipboardSnapshot{Kind: "error", Message: "无法确认请求来源"}
	}
	return a.readSnapshot(a.ctx, nil, peer, auth, nil)
}

// A LAN request is authenticated by its handler. Internet requests must also
// originate from an active, registered phone on the exact socket session.
func (a *engine) readSnapshot(ctx, session context.Context, peer string, auth config.Config, pending func() bool) protocol.ClipboardSnapshot {
	return a.readSnapshotFor(ctx, session, peer, auth, pending, nil)
}

func (a *engine) readSnapshotFor(ctx, session context.Context, peer string, auth config.Config, pending func() bool, verified *verifiedPull) protocol.ClipboardSnapshot {
	local := session == nil
	fail := func(msg string) protocol.ClipboardSnapshot {
		return protocol.ClipboardSnapshot{Kind: "error", Message: msg}
	}
	if auth.Token == "" || local && !canReadClipboard(auth, peer) {
		return fail("设备不可用或未启用局域网通道，无法拉取剪贴板")
	}
	var routes int
	valid := func() bool {
		c := a.store.Network()
		if ctx.Err() != nil || a.ctx.Err() != nil || auth.Token != c.Token || auth.GroupGeneration != c.GroupGeneration || auth.DeviceID != c.DeviceID {
			return false
		}
		if local {
			return canReadClipboard(c, peer) && (verified == nil || lan.LivePullAllowed(c, auth, peer) && a.requesterValidLocked(peer, auth, verified))
		}
		n := &a.netState
		p := n.devices[peer]
		mask := c.Allowed(peer) & (config.Direct | config.Relay)
		if routes == 0 {
			routes = mask
		}
		return n.ctx == session && session.Err() == nil && n.connected && c.ServerURL != "" && auth.ServerURL == c.ServerURL && otherDevice(&c, peer) && !c.Hidden(peer) && p.DeviceID == peer && p.Platform == "android" && c.Routes[peer].Conflict == 0 && mask != 0 && mask == routes && (mask&config.Relay != 0 || p.Online)
	}
	// Discovery supplies a pinned response destination. A request header alone
	// is insufficient to enable reading Finder selections.
	a.peerMu.Lock()
	if !valid() {
		a.peerMu.Unlock()
		return fail("设备或共享设置已更改，请重新请求")
	}
	epoch := a.discoveryEpoch
	requester, live := a.livePeerLocked(peer)
	allowFiles := live && requester.DeviceID == peer && requester.LANCertFP != "" && len(requester.LANAddrs) != 0
	if !local {
		allowFiles = a.netState.devices[peer].Online
	}
	a.readMu.Lock()
	if len(a.pending) >= 4 {
		a.readMu.Unlock()
		a.peerMu.Unlock()
		return fail("剪贴板繁忙，请稍后再试")
	}
	a.seq++
	id := strconv.FormatUint(a.seq, 10)
	reply := make(chan command, 1)
	a.pending[id] = reply
	a.readMu.Unlock()
	defer func() { a.readMu.Lock(); delete(a.pending, id); a.readMu.Unlock() }()
	err := a.emit(event{"event": "read", "id": id, "allowFiles": allowFiles})
	a.peerMu.Unlock()
	if err != nil {
		return fail("无法读取剪贴板")
	}
	select {
	case <-a.ctx.Done():
		return fail("应用已退出")
	case <-ctx.Done():
		return fail("应用已退出")
	case <-time.After(5 * time.Second):
		return fail("读取剪贴板超时")
	case r := <-reply:
		// A stale native reply must not trigger even a filesystem probe. File
		// checks may block, so recheck under peerMu again before queuing.
		a.peerMu.Lock()
		current := (!local || epoch == a.discoveryEpoch) && valid()
		a.peerMu.Unlock()
		if !current {
			return fail("设备或共享设置已更改，请重新请求")
		}
		if r.Kind == "files" {
			if !allowFiles {
				if !local {
					return fail("请求设备未连接，请打开手机端后再试")
				}
				return fail("无法确认请求设备的局域网地址或证书")
			}
			if verified != nil && len(r.Paths) != 1 {
				return fail(pullSendInstead)
			}
			if !publicSelection(a.stage, r.Paths) {
				return fail("无法共享 AirClip 私有文件，整批未发送")
			}
			approved, err := clipboard.ApproveFiles(r.Paths)
			if err != nil {
				return fail(err.Error())
			}
			if !local && !pending() {
				return fail("手机请求已失效")
			}
			// Reserve the sender under the same lock used by manual sends and
			// re-pairing. Never wait for, substitute, or fall back to another peer.
			a.peerMu.Lock()
			defer a.peerMu.Unlock()
			if !local {
				if !valid() {
					return fail("设备或共享设置已更改，请重新请求")
				}
				return a.queueRemoteLocked(command{Op: "pull", Kind: "files", Target: peer, Paths: r.Paths, approved: approved})
			}
			p, online := a.livePeerLocked(peer)
			if !online || epoch != a.discoveryEpoch || !valid() ||
				p.DeviceID != peer || p.LANCertFP != requester.LANCertFP || len(p.LANAddrs) == 0 {
				return fail("设备或共享设置已更改，请重新请求")
			}
			// A negotiated read must never start an independent send: it
			// could outlive the request or bypass the phone's size limit.
			if verified != nil {
				if approved[0].Size() > maxPullFile {
					return fail(pullSendInstead)
				}
				verified.file = a.liveFile(ctx, peer, auth, verified, r.Paths[0], approved[0])
				return protocol.ClipboardSnapshot{Kind: protocol.KindFile}
			}
			if a.sending || a.waiting != nil {
				return fail("正在发送其他内容，请稍后再试")
			}
			p.LANOnly = true
			a.startSendLocked(command{Op: "pull", Kind: "files", Target: peer, Paths: r.Paths, approved: approved}, p)
			return protocol.ClipboardSnapshot{Kind: "queued", Message: fmt.Sprintf("已请求传输 %d 个文件", len(r.Paths))}
		}
		if r.Kind == "error" {
			// Never echo arbitrary strings, native errors or paths to the peer.
			switch r.Reason {
			case "permission":
				return fail("macOS 拒绝读取，请检查剪贴板或文件访问权限")
			case "unsupported":
				return fail("剪贴板含受保护或不支持的内容，未发送")
			case "requester":
				if !local {
					return fail("请求设备未连接，请打开手机端后再试")
				}
				return fail("无法确认请求设备的局域网地址或证书")
			default:
				return fail("无法读取 Mac 剪贴板内容，请重新复制后再试")
			}
		}
		text := r.Kind == protocol.KindText && r.Text != "" && !containsPairLink(r.Text) && !strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Text)), "file://")
		if !local && routes&config.Relay == 0 && (text || r.Kind == protocol.KindImage && len(r.PNG) > 0) {
			if !pending() {
				return fail("手机请求已失效")
			}
			a.peerMu.Lock()
			defer a.peerMu.Unlock()
			if !valid() {
				return fail("设备或共享设置已更改，请重新请求")
			}
			return a.queueRemoteLocked(command{Op: "pull", Kind: r.Kind, Target: peer, Text: r.Text, PNG: r.PNG})
		}
		if text {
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
