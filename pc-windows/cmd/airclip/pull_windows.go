package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/p2p"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
)

type windowsPull struct {
	store      *config.Store
	read       func() (clipboard.Content, error)
	relayPeers func() []protocol.DeviceInfo
	dispatch   func(pullRequest, []string, []os.FileInfo)
}

// Retain only the authenticated identity across asynchronous discovery, not
// the full config or a cached route. A -> B -> A must invalidate the request.
type pullRequest struct {
	store        *config.Store
	peer, device string
	generation   uint64
	channel      int
	server       string
	live         func() bool
}

func (r pullRequest) allowed(c config.Config) bool {
	return c.Token != "" && c.GroupGeneration == r.generation && c.DeviceID == r.device &&
		r.peer != "" && r.peer != c.DeviceID && !c.Hidden(r.peer) && c.Routes[r.peer].Conflict == 0 && c.Allowed(r.peer)&r.channel != 0 &&
		(r.channel == config.Local || r.server != "" && c.ServerURL == r.server && !c.Disconnect && (r.live == nil || r.live()))
}

// The sender rereads configuration during routing and retries. Give stale
// work no credentials, including when retried after a later group change.
func (r pullRequest) network() config.Config {
	c := r.store.Network()
	if !r.allowed(c) {
		return config.Config{}
	}
	return c
}

func (r pullRequest) sendFiles(ctx context.Context, client *sender.Sender, target protocol.DeviceInfo, paths []string, approved []os.FileInfo) (sender.PushResult, error) {
	c := r.network()
	if target.DeviceID != r.peer || c.Token == "" {
		return sender.PushResult{}, errors.New("设备或配对信息已更改，请重新请求")
	}
	switch {
	case r.channel == config.Local:
		// Preserve the task observer but never inherit a general-purpose WAN route.
		lan := lanSendOnly(r.network)
		if client != nil {
			lan.OnTask = client.OnTask
		}
		client = lan
	case !target.Online || target.Platform != "android":
		return sender.PushResult{}, errors.New("请求手机已离线")
	case r.channel&config.Direct != 0 && c.Allowed(r.peer)&config.Direct != 0:
		client = sender.NewDirectSender(r.store, c, r.peer, nil, false)
	case r.channel&config.Relay != 0 && c.Allowed(r.peer)&config.Relay != 0:
		client = sender.NewOnlineSender(r.network, c, r.peer)
	default:
		return sender.PushResult{}, sender.ErrNoAllowedRoute
	}
	return client.SendSelectedFiles(ctx, target, paths, protocol.SyncSourceShare, approved)
}

func (p *windowsPull) snapshot(peer string, local bool) protocol.ClipboardSnapshot {
	return p.authenticatedSnapshot(peer, local, p.store.Network())
}

func (p *windowsPull) authenticatedSnapshot(peer string, local bool, auth config.Config) protocol.ClipboardSnapshot {
	if !local {
		return protocol.ClipboardSnapshot{Kind: "error", Message: "无法确认请求来源"}
	}
	return p.readRequest(context.Background(), peer, auth, nil)
}

func (p *windowsPull) remoteSnapshot(ctx context.Context, peer string, auth config.Config, pending func() bool) protocol.ClipboardSnapshot {
	if pending == nil || ctx.Err() != nil || !pending() {
		return protocol.ClipboardSnapshot{Kind: "error", Message: "手机请求已失效"}
	}
	return p.readRequest(ctx, peer, auth, pending)
}

func (p *windowsPull) readRequest(ctx context.Context, peer string, auth config.Config, pending func() bool) protocol.ClipboardSnapshot {
	local := pending == nil
	refuse := func(msg string) protocol.ClipboardSnapshot {
		return protocol.ClipboardSnapshot{Kind: "error", Message: msg}
	}
	r := pullRequest{store: p.store, peer: peer, device: auth.DeviceID, generation: auth.GroupGeneration, channel: config.Local}
	if !local {
		r.channel = auth.Allowed(peer) & (config.Direct | config.Relay)
		r.server = auth.ServerURL
		if p.relayPeers == nil {
			return refuse("无法确认请求设备")
		}
		r.live = func() bool {
			for _, d := range p.relayPeers() {
				if d.DeviceID == peer {
					return d.Platform == "android" && (d.Online || r.channel&config.Relay != 0)
				}
			}
			return false
		}
	}
	if peer == "" || strings.TrimSpace(peer) != peer || !r.allowed(auth) || r.network().Token != auth.Token {
		return refuse("设备不可用或当前通道未启用，无法拉取剪贴板")
	}
	content, err := p.read()
	current := r.network()
	if current.Token == "" || ctx.Err() != nil || !local && current.Allowed(peer)&(config.Direct|config.Relay) != r.channel {
		return refuse("设备或配对信息已更改，请重新请求")
	}
	if err != nil {
		return refuse("读取电脑剪贴板失败")
	}
	if content.Kind == clipboard.ContentText {
		text := strings.ToLower(content.Text)
		if strings.Contains(text, "airclip://pair") || strings.Contains(content.Text, auth.Token) || strings.HasPrefix(strings.TrimSpace(text), "file://") {
			return refuse("剪贴板含受保护的内容")
		}
	}
	if !local && current.Allowed(peer)&config.Relay == 0 && (content.Kind == clipboard.ContentText || content.Kind == clipboard.ContentImage) {
		if !pending() || ctx.Err() != nil {
			return refuse("无法确认请求设备")
		}
		r.channel = config.Direct
		go sendDirectSnapshot(r, p.relayPeers(), content)
		return protocol.ClipboardSnapshot{Kind: "queued", Message: "正在通过 P2P 发送剪贴板"}
	}
	switch content.Kind {
	case clipboard.ContentText:
		return protocol.ClipboardSnapshot{Kind: protocol.KindText, MimeType: "text/plain; charset=utf-8", Filename: "clipboard.txt", Body: []byte(content.Text)}
	case clipboard.ContentImage:
		return protocol.ClipboardSnapshot{Kind: protocol.KindImage, MimeType: "image/png", Filename: fmt.Sprintf("screenshot_%s.png", time.Now().Format("20060102_150405")), Body: content.PNGBytes}
	case clipboard.ContentFiles:
		if p.dispatch == nil {
			return refuse("无法确认请求设备，请升级手机端")
		}
		if !local {
			r.live = func() bool {
				for _, d := range p.relayPeers() {
					if d.DeviceID == peer {
						return d.Platform == "android" && d.Online
					}
				}
				return false
			}
			if !r.live() {
				return refuse("请求手机已离线")
			}
		}
		for _, path := range content.Files {
			if !shareablePullPath(p.store.Path(), path) {
				return refuse("无法共享私有文件或链接")
			}
		}
		approved, err := clipboard.ApproveFiles(content.Files)
		if err != nil {
			return refuse(err.Error())
		}
		if !local && !pending() || ctx.Err() != nil || r.network().Token == "" {
			return refuse("设备或配对信息已更改，请重新请求")
		}
		go p.dispatch(r, content.Files, approved)
		return protocol.ClipboardSnapshot{Kind: "queued", Message: fmt.Sprintf("已请求传输 %d 个文件", len(content.Files))}
	default:
		return protocol.ClipboardSnapshot{Kind: "empty", Message: "电脑剪贴板为空"}
	}
}

func shareablePullPath(cfg, path string) bool {
	if !filepath.IsAbs(path) || strings.HasPrefix(filepath.Clean(path), `\\`) || strings.EqualFold(filepath.Clean(path), config.PortableConfigPath()) {
		return false
	}
	root := filepath.Dir(cfg)
	private, err := os.Stat(root)
	if err != nil {
		return false
	}
	for parent := filepath.Dir(path); ; parent = filepath.Dir(parent) {
		if strings.EqualFold(root, parent) {
			return false
		}
		if parent == filepath.Dir(parent) {
			return true
		}
		info, err := os.Lstat(parent)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || os.SameFile(private, info) {
			return false
		}
	}
}

func checkClipboardFiles(files []string) error {
	_, err := clipboard.ApproveFiles(files)
	return err
}

func sendDirectSnapshot(r pullRequest, peers []protocol.DeviceInfo, c clipboard.Content) {
	for _, peer := range peers {
		if peer.DeviceID != r.peer || peer.Platform != "android" || !peer.Online {
			continue
		}
		if r.network().Token == "" {
			return
		}
		out := sender.NewDirectSender(r.store, r.network(), r.peer, nil, false)
		var err error
		if c.Kind == clipboard.ContentText {
			_, err = out.SendText(p2p.WithClipboardPull(context.Background()), peer, c.Text, protocol.SyncSourceClipboard)
		} else {
			_, err = out.SendImageBytes(context.Background(), peer, "", c.PNGBytes, protocol.SyncSourceClipboard)
		}
		if err != nil {
			log.Printf("clipboard direct: %v", err)
		}
		return
	}
}
