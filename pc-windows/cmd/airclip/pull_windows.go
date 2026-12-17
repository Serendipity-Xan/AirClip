package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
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
}

func (r pullRequest) allowed(c config.Config) bool {
	return c.Token != "" && c.GroupGeneration == r.generation && c.DeviceID == r.device &&
		r.peer != "" && r.peer != c.DeviceID && !c.Hidden(r.peer) && c.Allowed(r.peer)&r.channel != 0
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
	if target.DeviceID != r.peer || r.network().Token == "" {
		return sender.PushResult{}, errors.New("设备或配对信息已更改，请重新请求")
	}
	return client.SendSelectedFiles(ctx, target, paths, protocol.SyncSourceShare, approved)
}

func (p *windowsPull) snapshot(peer string, local bool) protocol.ClipboardSnapshot {
	return p.authenticatedSnapshot(peer, local, p.store.Network())
}

func (p *windowsPull) authenticatedSnapshot(peer string, local bool, auth config.Config) protocol.ClipboardSnapshot {
	refuse := func(msg string) protocol.ClipboardSnapshot {
		return protocol.ClipboardSnapshot{Kind: "error", Message: msg}
	}
	r := pullRequest{store: p.store, peer: peer, device: auth.DeviceID, generation: auth.GroupGeneration, channel: config.Local}
	if !local {
		r.channel = config.Direct | config.Relay
	}
	if peer == "" || strings.TrimSpace(peer) != peer || !r.allowed(auth) || r.network().Token != auth.Token {
		return refuse("设备不可用或当前通道未启用，无法拉取剪贴板")
	}
	content, err := p.read()
	current := r.network()
	if current.Token == "" {
		return refuse("设备或配对信息已更改，请重新请求")
	}
	if err != nil {
		return refuse("读取电脑剪贴板失败: " + err.Error())
	}
	if !local && current.Allowed(peer)&config.Relay == 0 && (content.Kind == clipboard.ContentText || content.Kind == clipboard.ContentImage) {
		if p.relayPeers == nil {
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
		approved, err := clipboard.ApproveFiles(content.Files)
		if err != nil {
			return refuse(err.Error())
		}
		if r.network().Token == "" {
			return refuse("设备或配对信息已更改，请重新请求")
		}
		go p.dispatch(r, content.Files, approved)
		return protocol.ClipboardSnapshot{Kind: "queued", Message: fmt.Sprintf("已请求传输 %d 个文件", len(content.Files))}
	default:
		return protocol.ClipboardSnapshot{Kind: "empty", Message: "电脑剪贴板为空"}
	}
}

func checkClipboardFiles(files []string) error {
	_, err := clipboard.ApproveFiles(files)
	return err
}

func sendDirectSnapshot(r pullRequest, peers []protocol.DeviceInfo, c clipboard.Content) {
	for _, peer := range peers {
		if peer.DeviceID != r.peer {
			continue
		}
		if r.network().Token == "" {
			return
		}
		out := sender.New(r.network, r.store)
		var err error
		if c.Kind == clipboard.ContentText {
			_, err = out.SendText(context.Background(), peer, c.Text, protocol.SyncSourceClipboard)
		} else {
			_, err = out.SendImageBytes(context.Background(), peer, "", c.PNGBytes, protocol.SyncSourceClipboard)
		}
		if err != nil {
			log.Printf("clipboard direct: %v", err)
		}
		return
	}
}
