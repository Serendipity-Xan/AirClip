// Command airclip-mac is the private LAN engine launched by the AppKit app.
// Its only UI transport is a pair of inherited pipes. stdout is JSON lines.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/qr"
	"airclip/pc-windows/internal/receiver"
	"airclip/pc-windows/internal/sender"
	"airclip/pc-windows/internal/transfer"
)

const version = "1.6.0-preview.2"

type command struct {
	Op, ID, Kind, Target, Text, Dir, URI string
	Paths                                []string
	PNG                                  []byte
	Auto                                 bool
}

type event map[string]any

type bridge struct {
	mu  sync.Mutex
	out *json.Encoder
}

func (b *bridge) emit(e event) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.out.Encode(e)
}
func (b *bridge) notice(kind, msg string) { _ = b.emit(event{"event": kind, "message": msg}) }

func main() {
	log.SetOutput(io.Discard)
	b := &bridge{out: json.NewEncoder(os.Stdout)}
	if len(os.Args) != 2 || !filepath.IsAbs(os.Args[1]) {
		b.notice("error", "缺少本机配置目录")
		os.Exit(1)
	}
	if err := run(os.Args[1], os.Stdin, b); err != nil {
		b.notice("error", err.Error())
		os.Exit(1)
	}
}

// Keep the idle pipe buffer small even after a very large screenshot. Scanner
// would retain the largest base64 line and its entire allocation until exit.
func readCommand(r *bufio.Reader, limit int) (command, error) {
	var req command
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		if len(line)+len(part) > limit {
			return command{}, bufio.ErrTooLong
		}
		if err == bufio.ErrBufferFull {
			line = append(line, part...)
			continue
		}
		if err != nil {
			if err == io.EOF && len(line)+len(part) != 0 {
				return command{}, io.ErrUnexpectedEOF
			}
			return command{}, err
		}
		if line == nil {
			line = part
		} else {
			line = append(line, part...)
		}
		if json.Unmarshal(line, &req) != nil {
			return command{}, nil // A malformed line must not execute a partial command.
		}
		return req, nil
	}
}

func run(home string, input io.Reader, b *bridge) error {
	reader := bufio.NewReaderSize(input, 65536)
	init, err := readCommand(reader, 128<<20)
	if err != nil || init.Op != "init" || !filepath.IsAbs(init.Dir) {
		return errors.New("启动参数无效")
	}
	store, err := config.NewStore(filepath.Join(home, "config.json"), "")
	if err != nil {
		return errors.New("无法打开 AirClip 本机配置")
	}
	if _, err = store.Update(func(c *config.Config) {
		if !filepath.IsAbs(c.ReceiveDir) {
			c.ReceiveDir = init.Dir
		}
		c.ServerURL = ""
		c.SendLANOnly = true
		c.BatchMode = config.BatchModeAtomic
		c.SingleImageMode = config.SingleImageBitmap
	}); err != nil {
		return errors.New("无法保存本机配置")
	}
	cert, err := lan.LoadOrCreateCert(home)
	if err != nil {
		return errors.New("无法初始化本机局域网证书")
	}
	cache, err := receiver.NewCacheManager(filepath.Join(home, "staging"))
	if err != nil {
		return errors.New("无法创建接收临时目录")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app := &engine{bridge: b, store: store, ctx: ctx, refresh: make(chan struct{}, 1), pending: make(map[string]chan command)}
	agg := app.newReceiver(cache)
	defer agg.Close()
	srv, err := lan.StartServer(store.Get().LANPort, cert, store.Get, agg, store)
	if err != nil {
		return errors.New("局域网接收服务启动失败")
	}
	defer func() {
		closeCtx, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		_ = srv.Close(closeCtx)
	}()
	app.server = srv
	srv.SetClipboardProvider(app.snapshot)
	responder, err := lan.StartDiscoveryResponder(fmt.Sprintf(":%d", lan.DefaultDiscoveryPort), store.Get, srv.Port, cert.Fingerprint)
	if err == nil {
		defer responder.Close()
	}
	app.state()
	if err != nil {
		b.notice("error", "局域网发现端口被占用，请退出其他 AirClip 实例后重试")
	}
	go app.discover()
	defer func() {
		cancel() // unblock pending clipboard reads before closing HTTP
		app.stopTransfers()
	}()
	for {
		req, err := readCommand(reader, 128<<20)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return errors.New("操作数据过大或连接中断，请重新打开 AirClip")
		}
		switch req.Op {
		case "clipboard":
			app.reply(req)
		case "send":
			app.send(req)
		case "pause", "resume", "cancel":
			app.control(req)
		case "pair", "settings":
			if err := app.configure(req); err != nil {
				b.notice("error", err.Error())
			}
			app.state()
		case "refresh":
			app.state()
			app.report(true)
			app.wake()
		default:
			b.notice("error", "未知操作")
		}
	}
}

type engine struct {
	*bridge
	ctx     context.Context
	store   *config.Store
	server  *lan.Server
	refresh chan struct{}
	peerMu  sync.Mutex
	peers   map[string]protocol.DeviceInfo
	sending bool
	taskMu  sync.Mutex
	active  map[string]*tracking
	monitor *time.Timer
	readMu  sync.Mutex
	seq     uint64
	pending map[string]chan command
}

// The same receiver wrapper is used by the app and the loopback integration tests.
type macReceiver struct {
	*receiver.Aggregator
	*engine
}

func (a *engine) newReceiver(cache *receiver.CacheManager) *macReceiver {
	return &macReceiver{receiver.NewAggregator(receiver.AggregatorOptions{
		Cache: cache, Clipboard: a, EchoGuard: clipboard.NewEchoGuard(clipboard.DefaultEchoTTL),
		GetConfig: a.store.Get, OnDelivered: a.delivered, OnPublished: a.published, BatchActive: a.batchActive,
	}), a}
}

func (a *engine) state() {
	c := a.store.Get()
	addr := ""
	if addrs := lan.LocalLANAddrs(a.server.Port()); len(addrs) > 0 {
		addr = addrs[0]
	}
	png, err := qr.EncodePNG(qr.BuildPairURI(c, addr, a.server.CertFingerprint()), 512)
	if err != nil {
		a.notice("error", "无法生成配对码")
		return
	}
	_ = a.emit(event{"event": "state", "name": c.DeviceName, "dir": c.ReceiveDir, "auto": !c.DisableClipboardWrite, "qr": png, "joined": c.JoinedGroup, "version": version, "lanReady": addr != ""})
}

// Import only the group secret. The Windows identity, relay and default peer
// belong to the other computer and must never replace this Mac's settings.
func pairingToken(raw string) (string, error) {
	invalid := errors.New("请粘贴 Windows 版 AirClip 复制的完整配对链接")
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "airclip" || u.Host != "pair" || u.User != nil || u.Path != "" || u.Fragment != "" {
		return "", invalid
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil || len(q["token"]) != 1 || q.Get("target_id") == "" {
		return "", invalid
	}
	t := q.Get("token")
	if t == "" || len(t) > 1024 || strings.IndexFunc(t, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return "", invalid
	}
	return t, nil
}

func (a *engine) configure(req command) error {
	if req.Op == "settings" {
		if !filepath.IsAbs(req.Dir) || os.MkdirAll(req.Dir, 0700) != nil {
			return errors.New("接收目录不可用，请重新选择")
		}
		if _, err := a.store.Update(func(c *config.Config) { c.ReceiveDir = req.Dir; c.DisableClipboardWrite = !req.Auto }); err != nil {
			return errors.New("无法保存接收设置")
		}
		a.notice("status", "接收设置已保存")
		return nil
	}
	token, err := pairingToken(req.URI)
	if err != nil {
		return err
	}
	a.peerMu.Lock()
	defer a.peerMu.Unlock()
	a.report(false)
	a.taskMu.Lock()
	busy := len(a.active) > 0
	a.taskMu.Unlock()
	if a.sending || busy {
		return errors.New("请先完成或取消当前传输，再更换设备组")
	}
	if _, err = a.store.Update(func(c *config.Config) {
		if c.Token != token {
			c.Routes = nil
		}
		c.Token = token
		c.JoinedGroup = true
	}); err != nil {
		return errors.New("未能保存设备组")
	}
	_ = a.emit(event{"event": "paired"})
	a.updatePeers(nil)
	a.wake()
	a.notice("status", "已导入设备组，请打开手机 AirClip 首页并选择这台 Mac")
	return nil
}
func (a *engine) wake() {
	select {
	case a.refresh <- struct{}{}:
	default:
	}
}
func (a *engine) discover() {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		c := a.store.Get()
		peers := lan.DiscoverPeers(a.ctx, c.Token, lan.DefaultDiscoveryPort, 650*time.Millisecond)
		a.peerMu.Lock()
		if a.ctx.Err() == nil && c.Token == a.store.Get().Token {
			a.updatePeers(peers)
		}
		a.peerMu.Unlock()
		select {
		case <-a.ctx.Done():
			return
		case <-a.refresh:
		case <-ticker.C:
		}
	}
}
func (a *engine) updatePeers(peers []protocol.DeviceInfo) {
	c := a.store.Get()
	a.peers = make(map[string]protocol.DeviceInfo)
	devices := make([]event, 0, len(peers))
	sort.Slice(peers, func(i, j int) bool { return peers[i].DeviceID < peers[j].DeviceID })
	for _, p := range peers {
		if p.DeviceID == "" || p.DeviceID == c.DeviceID || c.Hidden(p.DeviceID) || p.LANCertFP == "" {
			continue
		}
		p.LANOnly = true
		a.peers[p.DeviceID] = p
		devices = append(devices, event{"id": p.DeviceID, "name": p.DisplayName(), "platform": p.Platform})
	}
	_ = a.emit(event{"event": "devices", "devices": devices})
}
func (a *engine) send(req command) {
	a.peerMu.Lock()
	defer a.peerMu.Unlock()
	p, ok := a.peers[req.Target]
	if !ok {
		a.rejected(req, req.Target, "设备未在线，请打开手机 AirClip 首页并刷新")
		return
	}
	if a.sending {
		a.notice("error", "请等待当前发送完成")
		return
	}
	a.sending = true
	go func() {
		a.notice("status", "正在发送至 "+p.DisplayName()+"…")
		s := sender.New(a.store.Network, a.store)
		var count int
		s.OnTask = func(t *transfer.Task, kind, path string) {
			count++
			a.track(transferID(), t, p.DeviceID, kind, path)
		}
		var err error
		var res sender.PushResult
		switch req.Kind {
		case "files":
			if err = validateFiles(req.Paths); err == nil {
				res, err = s.SendRegularFiles(a.ctx, p, req.Paths, protocol.SyncSourceShare)
			}
		case "text":
			res, err = s.SendText(a.ctx, p, req.Text, protocol.SyncSourceClipboard)
		case "image":
			res, err = s.SendImageBytes(a.ctx, p, "", req.PNG, protocol.SyncSourceClipboard)
		default:
			err = errors.New("没有可发送的内容")
		}
		a.report(false)
		a.peerMu.Lock()
		a.sending = false
		a.peerMu.Unlock()
		switch {
		case errors.Is(err, transfer.ErrCancelled):
			a.notice("status", "已取消发送")
		case count == 0:
			a.rejected(req, p.DisplayName(), "无法读取发送内容，请检查源文件或剪贴板")
		case err != nil:
			a.notice("error", sendFailure)
		case res.Count < count:
			a.notice("status", fmt.Sprintf("已发送 %d 项，取消 %d 项", res.Count, count-res.Count))
		default:
			a.notice("status", "已发送至 "+p.DisplayName())
		}
	}()
}
