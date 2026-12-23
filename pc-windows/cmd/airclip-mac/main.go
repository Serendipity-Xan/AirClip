// Command airclip-mac handles desktop transfers and server control for the AppKit app.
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
	"strings"
	"sync"
	"time"
	"unicode"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/p2p"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/receiver"
	"airclip/pc-windows/internal/sender"
	"airclip/pc-windows/internal/transfer"
)

// Preview builds inject the same revision as the signed app and disk image.
var version = "1.8.0-preview"

type lanAttempt struct {
	key, id string
	legacy  bool
	row     *tracking // only for the single tracked file
}

var (
	errLANPreflight  = errors.New("局域网发送准备失败，未开始上传，请检查源文件和设备连接")
	errLANCheckpoint = errors.New("无法保存续传记录，未开始上传")
	errLegacyLAN     = errors.New("对方不支持局域网续传，请先确认对方未收到，再重新发送")
	errLANIdentity   = errors.New("源文件、设备或配对信息已变更，不能继续原传输")
)

type command struct {
	LANResume                            string
	Saved                                bool
	ExpectedPull, PullKey                string
	UseDefault                           bool
	StorageOffer                         string
	Session                              uint64
	ServerURL, Token                     string
	Address                              *string
	SendLANOnly, Disconnected            *bool
	Mask, RelayMaxThreads                int
	MB, Hours                            int64
	approved                             []os.FileInfo // Local only. Never decoded from a pipe message.
	Op, ID, Kind, Target, Text, Dir, URI string
	Paths, IDs                           []string
	StartedAtMs                          int64 `json:"startedAtMs,omitempty"`
	Whole, RetryFolder                   bool
	GroupEpoch                           uint64
	LegacyTarget                         string
	LegacyDevices                        []legacyDevice
	LANPort, CacheDays, CacheMB          int
	Reason                               string
	SingleImageMode, BatchMode           string
	PNG                                  []byte
	Auto                                 *bool
}

type event map[string]any

type bridge struct {
	transferSequence uint64
	mu               sync.Mutex
	out              *json.Encoder
}

func (b *bridge) emit(e event) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e["event"] == "transfer" {
		b.transferSequence++
		e["transferSequence"] = b.transferSequence
	}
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
		migrateLegacyDevices(c, init)
		initializeNetwork(c)
		validateMacPullSource(c)
	}); err != nil {
		return errors.New("无法保存本机配置")
	}
	cert, err := lan.LoadOrCreateCert(home)
	if err != nil {
		return errors.New("无法初始化本机局域网证书")
	}
	cache, err := newStaging(home, store.Get().ReceiveDir)
	if err != nil {
		return errors.New("无法创建接收临时目录")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app := &engine{bridge: b, store: store, ctx: ctx, refresh: make(chan struct{}, 1), pending: make(map[string]chan command)}
	app.stage = cache.Root()
	app.openObservations(store.Get())
	defer cache.Close()
	agg := app.newReceiver(cache.CacheManager)
	defer agg.Close()
	srv, err := app.startLAN(cert, agg)
	if err != nil {
		return errors.New("局域网接收服务启动失败")
	}
	app.server = srv
	srv.SetLiveClipboardProvider(app.liveSnapshot)
	responder, err := lan.StartDiscoveryResponder(fmt.Sprintf(":%d", lan.DefaultDiscoveryPort), store.Get, srv.Port, cert.Fingerprint)
	app.state()
	app.startNetwork()
	app.startDiscovery(err, app.discover)
	defer func() {
		pauseLAN(srv)
		cancel() // unblock pending clipboard reads before closing HTTP
		app.peerMu.Lock()
		app.cancelWaitLocked("")
		app.observations.flush()
		app.clearInvitesLocked()
		app.peerMu.Unlock()
		if responder != nil {
			_ = responder.Close()
		}
		app.stopTransfers()
		closeCtx, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		_ = srv.Close(closeCtx)
		done := make(chan struct{})
		go func() { app.workers.Wait(); close(done) }()
		select {
		case <-done:
		case <-closeCtx.Done():
		}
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
		case "server", "disconnect", "reconnect", "lanOnly", "threads", "route", "resolve", "address", "vpsGet", "vpsSet", "showToken", "generateToken":
			if err := app.networkCommand(req); err != nil {
				app.networkError(req, err)
			} else if req.Op == "server" || req.Op == "disconnect" || req.Op == "reconnect" {
				app.state()
			}
		case "clipboard", "checkpointLAN":
			app.reply(req)
		case "pullPhone":
			app.pullPhone(req)
		case "cancelPhone":
			app.cancelPhone(req.ID)
		case "send":
			app.send(req)
		case "pause", "resume", "cancel":
			app.control(req)
		case "refreshRelay", "revokeRelay":
			app.relayCommand(req)
		case "receiveRelay", "ignoreRelay":
			app.chooseRelay(req)
		case "storeWait":
			app.storeWait(req)
		case "cancelDropCheck":
			app.cancelDropCheck(req.ID)
		case "cancelWait":
			app.cancelWait(req.ID)
		case "limits", "clean":
			app.storage(req, cache)
			app.state()
		case "rename", "alias", "hide", "restore", "remove", "pin", "unpin", "default", "defaultPull", "pairURI", "pairQR":
			if err := app.deviceCommand(req); err != nil {
				if req.Op == "defaultPull" || req.Op == "pairURI" || req.Op == "pairQR" || req.Session != 0 {
					app.networkError(req, err)
				} else {
					b.notice("error", err.Error())
				}
			} else if req.Op == "rename" {
				app.state()
			}
		case "pair", "settings", "clipboardSettings":
			if req.Op == "pair" && req.GroupEpoch != app.groupEpoch {
				b.notice("error", "设备组已变化，请重新导入")
				continue
			}
			if err := app.configure(req); err != nil {
				b.notice("error", err.Error())
			}
			app.state()
		case "networkChanged":
			app.networkChanged()
			app.state()
		case "refresh":
			app.state()
			app.refreshDiscovery()
			app.report(true)
		default:
			b.notice("error", "未知操作")
		}
	}
}

type engine struct {
	netState networkState // protected by peerMu
	*bridge
	ctx               context.Context
	store             *config.Store
	server            *lan.Server
	receiver          *macReceiver
	stunServers       []string // nil uses production defaults, tests inject an empty list
	includeLoopback   bool
	refresh           chan struct{}
	peerMu            sync.Mutex
	peers, discovered map[string]protocol.DeviceInfo
	recent            map[string]seenPeer
	observations      observationBook
	recovery          map[string]seenPeer // expired LAN hints, never live destinations
	discoveryEpoch    uint64
	refreshHints      []protocol.DeviceInfo
	groupEpoch        uint64 // local pipe session, changes only after successful imports
	stage             string
	workers           sync.WaitGroup
	waiting           *pendingSend
	checking          *dropCheck // protected by peerMu
	pullChoices       map[string]pullChoice // last published choices, protected by peerMu
	phonePull         *phoneRequest         // protected by peerMu
	sending           bool
	taskMu            sync.Mutex
	active            map[string]*tracking
	stored            map[string]storedItem // awaiting a peer receipt; no live task or polling
	monitor           *time.Timer
	readMu            sync.Mutex
	seq               uint64
	pending           map[string]chan command
}

// The same receiver wrapper is used by the app and the loopback integration tests.
type macReceiver struct {
	*receiver.Aggregator
	*engine
}

func (a *engine) newReceiver(cache *receiver.CacheManager) *macReceiver {
	agg := receiver.NewAggregator(receiver.AggregatorOptions{
		LANBatchGap: 2 * time.Minute, GroupLock: a.store.GroupLock.RLocker(), ClipboardForDelivery: a.clipboardForDelivery,
		Cache: cache, Clipboard: a, EchoGuard: clipboard.NewEchoGuard(clipboard.DefaultEchoTTL),
		GetConfig: a.store.Get, OnDelivered: a.delivered, OnPublished: a.published, OnDuplicate: a.duplicate, BatchActive: a.batchActive,
	})
	a.store.OnChange(agg.GroupChanged)
	a.receiver = &macReceiver{agg, a}
	return a.receiver
}

func (a *engine) state() {
	c := a.store.Get()
	ready := len(lan.LocalLANAddrs(a.server.Port())) > 0
	_ = a.emit(event{"event": "state", "name": c.DeviceName, "dir": c.ReceiveDir, "auto": !c.DisableClipboardWrite, "joined": c.JoinedGroup, "version": version, "lanReady": ready,
		"lanPort": c.LANPort, "activePort": a.server.Port(), "cacheDays": c.CacheRetentionDays, "cacheMB": c.CacheMaxMB,
		"batchMode": c.BatchMode, "singleImageMode": c.SingleImageMode})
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
	if req.Op == "clipboardSettings" || req.Op == "settings" {
		// Like device edits, a delayed native preference must stay in its group.
		a.peerMu.Lock()
		defer a.peerMu.Unlock()
		if req.GroupEpoch != a.groupEpoch {
			return errors.New("设备组已重新导入，请重新设置")
		}
	}
	if req.Op == "clipboardSettings" {
		if req.BatchMode == "" && req.SingleImageMode == "" {
			return errors.New("未指定剪贴板写入方式")
		}
		if req.BatchMode != "" && req.BatchMode != config.BatchModeAtomic && req.BatchMode != config.BatchModeImmediate || req.SingleImageMode != "" && req.SingleImageMode != config.SingleImageBitmap && req.SingleImageMode != config.SingleImageFile {
			return errors.New("剪贴板写入方式无效")
		}
		if _, err := a.store.Update(func(c *config.Config) {
			if req.BatchMode != "" {
				c.BatchMode = req.BatchMode
			}
			if req.SingleImageMode != "" {
				c.SingleImageMode = req.SingleImageMode
			}
		}); err != nil {
			return errors.New("无法保存剪贴板设置")
		}
		return nil
	}
	if req.Op == "settings" {
		if req.Dir == "" && req.Auto == nil {
			return errors.New("未指定接收设置")
		}
		if req.Dir != "" {
			if !filepath.IsAbs(req.Dir) || os.MkdirAll(req.Dir, 0700) != nil {
				return errors.New("接收目录不可用，请重新选择")
			}
			if err := checkReceiveDir(a.store.Path(), req.Dir); err != nil {
				return err
			}
		}
		if _, err := a.store.Update(func(c *config.Config) {
			if req.Dir != "" {
				c.ReceiveDir = req.Dir
			}
			if req.Auto != nil {
				c.DisableClipboardWrite = !*req.Auto
			}
		}); err != nil {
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
	if err := a.saveConnectionLocked(req, token); err != nil {
		return err
	}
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
		a.peerMu.Lock()
		c, epoch := a.store.Get(), a.discoveryEpoch
		hints := make([]protocol.DeviceInfo, 0, len(a.peers))
		for id := range a.peers {
			if p, ok := a.livePeerLocked(id); ok {
				hints = append(hints, p)
			}
		}
		hints = append(hints, a.refreshHints...)
		a.refreshHints = nil
		hints = append(hints, a.extraHintsLocked(c)...)
		a.peerMu.Unlock()
		peers := lan.DiscoverPeersWithHints(a.ctx, c.Token, lan.DefaultDiscoveryPort, 650*time.Millisecond, hints)
		a.peerMu.Lock()
		a.acceptDiscoveryLocked(epoch, c.Token, peers)
		// Faster scans are confined to the single, time-limited pending send.
		var retry <-chan time.Time
		if a.waiting != nil {
			retry = time.After(500 * time.Millisecond)
		}
		a.peerMu.Unlock()
		select {
		case <-a.ctx.Done():
			return
		case <-a.refresh:
		case <-retry:
		case <-ticker.C:
		}
	}
}
func retryTypeMatches(req command) bool {
	if len(req.Paths) != 1 {
		return false
	}
	fi, err := os.Lstat(req.Paths[0])
	return err == nil && (fi.Mode().IsRegular() && !req.RetryFolder || fi.IsDir() && req.RetryFolder)
}

func (a *engine) startSendLocked(req command, p protocol.DeviceInfo) {
	a.dispatchSendLocked(a.ctx, req, p, sender.New(a.lanConfig, a.store), protocol.ModeLAN)
}

func (a *engine) dispatchSendLocked(ctx context.Context, req command, p protocol.DeviceInfo, s *sender.Sender, route string) {
	endpoint := a.store.Network().ServerURL
	initiallyBlocked := route == protocol.ModeLAN && a.lanConfig().Allowed(p.DeviceID) == 0
	initial := a.lanConfig()
	a.sending = true
	a.workers.Add(1)
	go func() {
		defer a.workers.Done()
		if offer := s.OnDirectUnavailable; offer != nil {
			s.OnDirectUnavailable = func(prompt context.Context) *sender.Sender {
				next := offer(prompt)
				if next != nil {
					route = protocol.ModeOffline
				}
				return next
			}
		}
		a.notice("status", "正在发送至 "+p.DisplayName()+"…")
		var attempt lanAttempt
		var count int
		original := make(map[string]string)
		s.OnTask = func(t *transfer.Task, kind, path string) {
			count++
			if src, ok := original[path]; ok {
				path = src
			}
			attempt.id = transferID()
			row := &tracking{
				lanResume: attempt.key, legacyLAN: attempt.legacy,
				task: t, target: p.DeviceID, kind: kind, path: path, queued: req.Op == "pull", endpoint: endpoint,
			}
			if attempt.key != "" {
				attempt.row = row
				if req.LANResume == "" {
					row.lanPreflight = errLANPreflight
				}
			}
			registered := a.register(attempt.id, row)
			if count == 1 && req.ID != "" {
				outcome := "retryRejected"
				if registered {
					outcome = "retried"
				}
				_ = a.emit(event{"event": outcome, "id": req.ID})
			}
		}
		var err error
		var res sender.PushResult
		switch req.Kind {
		case "files":
			paths := req.Paths
			if req.ID != "" && !retryTypeMatches(req) {
				err = errors.New("源文件类型已改变")
				break
			}
			var cleanup func() error
			if req.Op == "pull" {
				if !publicSelection(a.stage, paths) || !readableSelection(paths) {
					err = errors.New("无法读取文件")
				}
			} else {
				paths, cleanup, err = prepareSelection(ctx, req.Paths, a.stage, req.approved)
				for i, path := range paths {
					if path != req.Paths[i] {
						original[path] = req.Paths[i]
					}
				}
			}
			if err == nil && ctx.Err() != nil {
				err = ctx.Err()
			}
			if err == nil {
				switch {
				case route == protocol.ModeLAN && req.Op == "send" && len(paths) == 1 && len(original) == 0 && len(req.approved) == 1 && req.approved[0].Size() > sender.LANMultipartThreshold:
					res, err = a.sendLANFile(ctx, s, p, req, initial, &attempt)
				case req.LANResume != "":
					err = errLANIdentity
				default:
					res, err = s.SendSelectedFiles(ctx, p, paths, protocol.SyncSourceShare, req.approved)
				}
			}
			if cleanup != nil && cleanup() != nil {
				defer a.notice("error", "临时 ZIP 未能清除，请稍后在存储设置中清理旧缓存。")
			}
		case "text":
			if req.Op == "pull" {
				ctx = p2p.WithClipboardPull(ctx)
			}
			res, err = s.SendText(ctx, p, req.Text, protocol.SyncSourceClipboard)
		case "image":
			res, err = s.SendImageBytes(ctx, p, "", req.PNG, protocol.SyncSourceClipboard)
		default:
			err = errors.New("没有可发送的内容")
		}
		a.report(false)
		a.peerMu.Lock()
		a.sending = false
		// A send can learn a new policy even if the data route was blocked.
		if errors.Is(err, sender.ErrNoAllowedRoute) || initiallyBlocked {
			a.publishDevices(a.store.Get())
		}
		a.peerMu.Unlock()
		switch {
		case attempt.row != nil && attempt.row.lanPreflight == nil && err != nil:
			a.notice("error", lanResumeNote)
		case errors.Is(err, transfer.ErrCancelled), errors.Is(err, context.Canceled):
			// A session can end during ZIP preparation, before OnTask has
			// settled the history retry. Keep the original row in that case.
			if count == 0 && req.ID != "" {
				_ = a.emit(event{"event": "retryRejected", "id": req.ID})
			}
			a.notice("status", "已取消发送")
		case count == 0:
			msg := "无法读取发送内容，请检查源文件或剪贴板"
			if req.Kind == "files" {
				msg = "文件或文件夹准备失败，请检查读取权限、链接和临时磁盘空间"
			}
			if errors.Is(err, errSelectionChanged) {
				msg = errSelectionChanged.Error()
			}
			if req.LANResume != "" {
				msg = errLANIdentity.Error()
			}
			if errors.Is(err, sender.ErrLANProbe) || errors.Is(err, sender.ErrNoAllowedRoute) || errors.Is(err, errLegacyLAN) {
				msg = err.Error()
			}
			a.rejected(req, p.DisplayName(), msg)
		case attempt.row != nil && err != nil:
			a.notice("error", attempt.row.lanPreflight.Error())
		case errors.Is(err, sender.ErrDeliveryUnconfirmed):
			msg := sender.ErrDeliveryUnconfirmed.Error()
			if route == protocol.ModeLAN && count > 1 {
				msg = fmt.Sprintf("已确认发送 %d/%d 项，%s", res.Count, count, msg)
			}
			a.notice("error", msg)
		case attempt.legacy && err != nil:
			a.notice("error", errLegacyLAN.Error())
		case route == protocol.ModeStream && err != nil:
			a.notice("error", "手机请求的在线传输未完成，未转入离线暂存，请检查手机连接和服务器版本")
		case errors.Is(err, sender.ErrStorageDenied):
			a.notice("error", sender.ErrStorageDenied.Error())
		case errors.Is(err, sender.ErrStorageUnavailable) && count == 1:
			a.notice("error", sender.ErrStorageUnavailable.Error())
		case route == protocol.ModeP2P && err != nil:
			a.notice("error", directFailure)
		case route == protocol.ModeOffline && err != nil:
			a.notice("error", storageFailure)
		case errors.Is(err, sender.ErrNoAllowedRoute):
			a.notice("error", blockedRoute)
		case err != nil:
			a.notice("error", sendFailure)
		case res.Mode == protocol.ModeOffline:
			a.notice("status", "有内容已由服务器暂存，等待对端接收")
		case res.Mode == protocol.ModeStream:
			a.notice("status", "中转传输结束，请查看各项交付结果")
		case res.Count < count:
			a.notice("status", fmt.Sprintf("已发送 %d 项，取消 %d 项", res.Count, count-res.Count))
		default:
			a.notice("status", "已发送至 "+p.DisplayName())
		}
	}()
}
