//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"airclip/pc-windows/internal/autostart"
	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/qr"
	"airclip/pc-windows/internal/receiver"
	"airclip/pc-windows/internal/relay"
	"airclip/pc-windows/internal/sender"
	"airclip/pc-windows/internal/sendto"
	"airclip/pc-windows/internal/transfer"
	"airclip/pc-windows/internal/tray"
)

const singleInstanceMutexName = `Local\AirClip_Windows_SingleInstance`

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--desktop-ui" {
		runDesktop()
		return
	}
	// Forward Explorer requests to the running tray. A cold --send starts the
	// tray so the new transfer is also visible in the taskbar panel.
	fromExplorer := len(os.Args) > 1 && os.Args[1] == "--send"
	if fromExplorer && forwardExplorer(os.Args[2:]) {
		return
	}
	if fromExplorer && len(os.Args) == 2 {
		tray.ShowMessageBox("AirClip", "请先选择文件", true)
		return
	}

	// The browser UI stays available by explicit request for compatibility.
	var launch string
	switch {
	case len(os.Args) == 1:
		launch = "::airclip-home::"
	case len(os.Args) == 2 && os.Args[1] == "--web-config":
		launch = "::airclip-web-config::"
	case len(os.Args) == 2 && os.Args[1] == "--web-pair":
		launch = "::airclip-web-pair::"
	}
	mutexHandle, acquired, err := tray.AcquireSingleInstance(singleInstanceMutexName)
	if err == nil && !acquired {
		if launch != "" {
			forwardExplorer([]string{launch})
		}
		// Compatibility for an older tray without a named pipe.
		if fromExplorer && !forwardExplorer(os.Args[2:]) {
			runSendCLI(os.Args[2:])
		}
		return
	}
	if mutexHandle != 0 {
		defer windows.CloseHandle(mutexHandle)
	}

	appDir, err := config.AppDataDir()
	if err != nil {
		log.Fatalf("resolve app data dir: %v", err)
	}
	_ = os.MkdirAll(appDir, 0o700)

	logFile := initLogger(filepath.Join(appDir, "airclip.log"))
	if logFile != nil {
		defer logFile.Close()
	}

	cfgPath, err := config.DefaultConfigPath()
	if err != nil {
		log.Fatalf("resolve config path: %v", err)
	}
	store, created, err := config.OpenStore(cfgPath, config.PortableConfigPath())
	if err != nil {
		log.Fatalf("load config: %v", err)
	}
	if created {
		// The two switches live in Windows. Never reapply them on subsequent
		// launches, even if a user disables them outside AirClip.
		if err := autostart.SetEnabled(true); err != nil {
			log.Printf("enable autostart: %v", err)
		}
		if err := sendto.SetEnabled(true); err != nil {
			log.Printf("enable Explorer SendTo: %v", err)
		}
	}

	certBundle, err := lan.LoadOrCreateCert(appDir)
	if err != nil {
		log.Fatalf("load/create LAN TLS cert: %v", err)
	}
	log.Printf("AirClip starting: device=%s", protocol.IDHint(store.Get().DeviceID))

	cacheDir := filepath.Join(appDir, "staging", fmt.Sprintf("run-%d", time.Now().UnixNano()))
	cacheMgr, err := receiver.NewCacheManager(cacheDir)
	if err != nil {
		log.Fatalf("init cache manager: %v", err)
	}

	history := openHistory(appDir)
	transfer.OnSent(history.sent)
	var relayPeers func() []protocol.DeviceInfo
	var trayApp *tray.App
	clip := clipboard.NewWinClipboard()
	echoGuard := clipboard.NewEchoGuard(clipboard.DefaultEchoTTL)
	outSender := sender.New(store.Network, store)

	agg := receiver.NewAggregator(receiver.AggregatorOptions{
		Cache:             cacheMgr,
		Clipboard:         clip,
		EchoGuard:         echoGuard,
		GetConfig:         func() config.Config { c := store.Get(); c.ReceiveDir = receiveDir(appDir, c); return c },
		InactivityTimeout: receiver.DefaultInactivityTimeout,
		OnDelivered: func(ev receiver.DeliveryEvent) {
			history.received(ev)
			title, body := receiver.FormatNotification(ev)
			if ev.Err != nil {
				log.Printf("delivery error batch=%s mode=%s: %v", ev.BatchID, ev.Mode, ev.Err)
			} else {
				log.Printf("delivered batch=%s from=%s mode=%s source=%s count=%d written_as=%s",
					ev.BatchID, ev.FromDeviceName, ev.Mode, ev.SyncSource, ev.Count, ev.WrittenAs)
			}
			if trayApp != nil {
				trayApp.ShowNotification(title, body)
			}
		},
	})

	lanServer, err := lan.StartServer(store.Get().LANPort, certBundle, store.Get, agg, store)
	if err != nil {
		agg.Close()
		log.Fatalf("start LAN HTTPS server: %v", err)
	}
	log.Printf("LAN HTTPS receiver listening on port %d", lanServer.Port())

	var dispatchPull func(string, []string)
	readClipboardSnapshot := func(peer string, local bool) protocol.ClipboardSnapshot {
		c := store.Network()
		allowed := c.Allowed(peer)
		refuse := func(msg string) protocol.ClipboardSnapshot {
			return protocol.ClipboardSnapshot{Kind: "error", Message: msg}
		}
		if peer == c.DeviceID || c.Hidden(peer) || (local && allowed&config.Local == 0) || (!local && allowed&(config.Direct|config.Relay) == 0) {
			return refuse("当前通道未启用，无法拉取剪贴板")
		}
		content, err := clip.Read()
		if err != nil {
			return protocol.ClipboardSnapshot{
				Kind:    "error",
				Message: "读取电脑剪贴板失败: " + err.Error(),
			}
		}
		if !local && allowed&config.Relay == 0 && (content.Kind == clipboard.ContentText || content.Kind == clipboard.ContentImage) {
			if peer == "" || dispatchPull == nil {
				return refuse("无法确认请求设备")
			}
			go sendDirectSnapshot(outSender, relayPeers(), peer, content)
			return protocol.ClipboardSnapshot{Kind: "queued", Message: "正在通过 P2P 发送剪贴板"}
		}
		switch content.Kind {
		case clipboard.ContentText:
			return protocol.ClipboardSnapshot{
				Kind:     protocol.KindText,
				MimeType: "text/plain; charset=utf-8",
				Filename: "clipboard.txt",
				Body:     []byte(content.Text),
			}
		case clipboard.ContentImage:
			return protocol.ClipboardSnapshot{
				Kind:     protocol.KindImage,
				MimeType: "image/png",
				Filename: fmt.Sprintf("screenshot_%s.png", time.Now().Format("20060102_150405")),
				Body:     content.PNGBytes,
			}
		case clipboard.ContentFiles:
			if peer == "" || dispatchPull == nil {
				return refuse("无法确认请求设备，请升级手机端")
			}
			if err := checkClipboardFiles(content.Files); err != nil {
				return refuse(err.Error())
			}
			go dispatchPull(peer, content.Files)
			return protocol.ClipboardSnapshot{Kind: "queued", Message: fmt.Sprintf("已请求传输 %d 个文件", len(content.Files))}
		default:
			return protocol.ClipboardSnapshot{
				Kind:    "empty",
				Message: "电脑剪贴板为空",
			}
		}
	}

	discovery, err := lan.StartDiscoveryResponder(
		fmt.Sprintf(":%d", lan.DefaultDiscoveryPort),
		store.Get,
		lanServer.Port,
		certBundle.Fingerprint,
	)
	if err != nil {
		log.Printf("warning: UDP discovery port %d unavailable: %v", lan.DefaultDiscoveryPort, err)
	} else {
		log.Printf("UDP discovery responder listening on %s", discovery.Addr())
	}

	getLANAddrs := func() []string {
		return lan.LocalLANAddrs(lanServer.Port())
	}

	webUI := qr.NewWebUI(store, getLANAddrs, certBundle.Fingerprint)

	var relayClient *relay.Client
	var lanPeersMu sync.Mutex
	lanPeers := make(map[string]protocol.DeviceInfo)
	lanToken := store.Get().Token

	snapshotLANPeers := func() []protocol.DeviceInfo {
		lanPeersMu.Lock()
		defer lanPeersMu.Unlock()
		out := make([]protocol.DeviceInfo, 0, len(lanPeers))
		for id, d := range lanPeers {
			if time.Now().Unix()-d.LastSeen > 15 {
				delete(lanPeers, id)
				continue
			}
			out = append(out, d)
		}
		return out
	}

	discoverAndCacheLANPeers := func(ctx context.Context, cfg config.Config) []protocol.DeviceInfo {
		if strings.TrimSpace(cfg.Token) == "" {
			return nil
		}
		found := lan.DiscoverPeers(ctx, cfg.Token, lan.DefaultDiscoveryPort, 500*time.Millisecond)
		if len(found) == 0 {
			return nil
		}
		lanPeersMu.Lock()
		if lanToken != cfg.Token {
			lanPeersMu.Unlock()
			return nil
		}
		for _, d := range found {
			if d.DeviceID == "" || d.DeviceID == cfg.DeviceID {
				continue
			}
			lanPeers[d.DeviceID] = d
		}
		lanPeersMu.Unlock()
		return found
	}

	refreshStatus := func(st relay.Status) {
		cfg := store.Network()
		conn, tip := trayStatus(cfg, st, peerList(cfg, st.Devices, snapshotLANPeers(), false))
		trayApp.UpdateStatus(conn, tip)
	}

	relayClient = relay.NewClient(relay.Options{
		Store:          store,
		GetConfig:      store.Network,
		GetLANAddrs:    getLANAddrs,
		CertFP:         certBundle.Fingerprint,
		Ingestor:       agg,
		GetClipboard:   readClipboardSnapshot,
		Logf:           log.Printf,
		OnStatusChange: refreshStatus,
	})

	relayPeers = func() []protocol.DeviceInfo { return relayClient.Status().Devices }
	webUI.SetDevicesProvider(func() []protocol.DeviceInfo {
		return peerList(store.Get(), relayClient.Status().Devices, snapshotLANPeers(), true)
	})
	webUI.SetServerConfigClient(outSender.GetServerConfig, outSender.UpdateServerConfig)

	// Track connection-relevant fields so local toggles don't needlessly drop & reconnect WS.
	var connCfgMu sync.Mutex
	initCfg := store.Network()
	lastServerURL := initCfg.ServerURL
	lastToken := initCfg.Token
	lastDeviceName := initCfg.DeviceName

	store.OnChange(func(cfg config.Config) {
		if cfg.Disconnect {
			cfg.ServerURL = ""
		}
		log.Printf("config updated: relay=%t send_lan_only=%t target=%s", cfg.ServerURL != "", cfg.SendLANOnly, protocol.IDHint(cfg.DefaultTargetID))
		if trayApp != nil {
			trayApp.SetHotkeyConfig(cfg.HotkeyEnabled, cfg.QuickSendHotkey)
		}
		connCfgMu.Lock()
		reconnect := cfg.ServerURL != lastServerURL || cfg.Token != lastToken || cfg.DeviceName != lastDeviceName
		if cfg.Token != lastToken {
			lanPeersMu.Lock()
			lanToken = cfg.Token
			clear(lanPeers)
			lanPeersMu.Unlock()
		}
		if reconnect {
			lastServerURL = cfg.ServerURL
			lastToken = cfg.Token
			lastDeviceName = cfg.DeviceName
		}
		connCfgMu.Unlock()
		if reconnect {
			relayClient.NotifyConfigChanged()
		}
		refreshStatus(relayClient.Status())
	})

	runCtx, cancelRun := context.WithCancel(context.Background())

	const waitForPhoneTimeout = 15 * time.Second

	resolveTargetByID := func(ctx context.Context, preferredID string, allowActiveDiscovery bool) (protocol.DeviceInfo, bool) {
		cfg := store.Network()
		if allowActiveDiscovery {
			fresh := discoverAndCacheLANPeers(ctx, cfg)
			if d, ok := chooseTarget(cfg, relayClient.Status().Devices, fresh, preferredID); ok && d.LANFound {
				return d, true
			}
		}
		st := relayClient.Status()
		if d, ok := chooseTarget(cfg, st.Devices, snapshotLANPeers(), preferredID); ok {
			return d, true
		}
		if allowActiveDiscovery && !st.Connected && cfg.ServerURL != "" && cfg.Token != "" {
			fetchCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			if fetched, err := outSender.FetchDevices(fetchCtx); err == nil {
				return chooseTarget(cfg, fetched, snapshotLANPeers(), preferredID)
			}
		}
		return protocol.DeviceInfo{}, false
	}

	// waitForPhoneAvailable polls LAN UDP discovery (and VPS WS status when configured)
	// for up to 15 seconds until the user opens the AirClip Android homepage.
	waitForPhoneAvailable := func(ctx context.Context, preferredID string, localOnly bool) (protocol.DeviceInfo, bool) {
		deadline := time.Now().Add(waitForPhoneTimeout)
		for time.Now().Before(deadline) {
			if ctx.Err() != nil {
				return protocol.DeviceInfo{}, false
			}
			cfg := store.Network()
			discovered := discoverAndCacheLANPeers(ctx, cfg)
			cfg.SendLANOnly = cfg.SendLANOnly || localOnly
			if target, ok := chooseTarget(cfg, relayClient.Status().Devices, discovered, preferredID); ok && (target.LANFound || target.Online) {
				return target, true
			}
			select {
			case <-ctx.Done():
				return protocol.DeviceInfo{}, false
			case <-time.After(500 * time.Millisecond):
			}
		}
		return protocol.DeviceInfo{}, false
	}

	sendFilesSmart := func(preferredTargetID string, paths []string) {
		cfg := store.Network()
		if strings.TrimSpace(cfg.Token) == "" {
			trayApp.ShowNotification("AirClip 未配置", "请先右键打开「配置服务器与密钥...」完成配置")
			return
		}
		hasServer := serverAllowed(cfg, preferredTargetID)

		target, ok := resolveTargetByID(runCtx, preferredTargetID, true)
		if !ok {
			if !hasServer {
				trayApp.ShowNotification(
					"AirClip 等待手机端接收",
					"未检测到在线手机，请在 15 秒内打开手机端 AirClip 首页，打开后将自动开始传输",
				)
				target, ok = waitForPhoneAvailable(runCtx, preferredTargetID, true)
				if !ok {
					trayApp.ShowNotification("AirClip 等待超时", targetHint(cfg, preferredTargetID))
					return
				}
			} else {
				trayApp.ShowNotification("AirClip 未发现目标设备", targetHint(cfg, preferredTargetID))
				return
			}
		}

		res, err := outSender.SendFiles(runCtx, target, paths, protocol.SyncSourceShare)
		if err != nil {
			var apiErr *sender.APIError
			needWaitForPhone := errors.Is(err, sender.ErrLANProbe) ||
				(errors.As(err, &apiErr) && (apiErr.Code == "TARGET_OFFLINE_TOO_LARGE" || apiErr.Code == "OFFLINE_QUOTA_FULL"))

			if needWaitForPhone {
				if errors.Is(err, sender.ErrLANProbe) {
					trayApp.ShowNotification("AirClip 等待局域网直连", "安全连接失败，未上传公网。请保持手机 AirClip 在前台，15 秒内将重试。")
				} else {
					trayApp.ShowNotification(
						"AirClip 文件超过服务器缓冲上限",
						"请 15 秒内打开手机端 AirClip 首页，打开后将自动开始在线/局域网传输",
					)
				}
				waitedTarget, found := waitForPhoneAvailable(runCtx, target.DeviceID, target.LANOnly)
				if found {
					res, err = outSender.SendFiles(runCtx, waitedTarget, paths, protocol.SyncSourceShare)
				}
			}
		}

		if err != nil {
			log.Printf("send files to %s failed: %v", target.Hint(), err)
			trayApp.ShowNotification("AirClip 发送失败", sender.FriendlyError(err))
			return
		}

		log.Printf("sent %d files (%d bytes) to %s via %s", res.Count, res.Bytes, target.Hint(), res.Mode)
		if res.Mode == protocol.ModeOffline {
			trayApp.ShowNotification(
				"AirClip 已通过公网暂存发送",
				fmt.Sprintf("已发送 %d 个文件到 %s（公网暂存）；如需局域网高速直传，请打开手机端 AirClip 首页", res.Count, res.TargetName),
			)
		} else {
			trayApp.ShowNotification(
				"AirClip 文件已发送",
				fmt.Sprintf("已发送 %d 个文件到 %s（%s）", res.Count, res.TargetName, sender.RouteLabel(res.Mode)),
			)
		}
	}

	dispatchPull = sendFilesSmart
	lanServer.SetClipboardProvider(readClipboardSnapshot)
	handleManualPushClipboard := func(id string) {
		cfg := store.Network()
		if strings.TrimSpace(cfg.Token) == "" {
			trayApp.ShowNotification("AirClip 未配置", "请先右键打开「配置服务器与密钥...」完成配置")
			return
		}
		hasServer := serverAllowed(cfg, id)
		target, ok := resolveTargetByID(runCtx, id, true)
		if !ok {
			if !hasServer {
				trayApp.ShowNotification(
					"AirClip 等待手机端接收",
					"纯局域网模式下请 15 秒内打开手机端 AirClip 首页，打开后将自动发送",
				)
				target, ok = waitForPhoneAvailable(runCtx, id, true)
				if !ok {
					trayApp.ShowNotification("AirClip 等待超时", targetHint(cfg, ""))
					return
				}
			} else {
				trayApp.ShowNotification("AirClip 未发现目标设备", targetHint(cfg, ""))
				return
			}
		}

		content, err := clip.Read()
		if err != nil {
			trayApp.ShowNotification("AirClip 读取剪贴板失败", err.Error())
			return
		}
		if content.Kind == clipboard.ContentEmpty {
			trayApp.ShowNotification("AirClip 剪贴板为空", "当前剪贴板中没有可发送的文本、图片或文件")
			return
		}

		if content.Kind == clipboard.ContentFiles {
			sendFilesSmart(target.DeviceID, content.Files)
			return
		}

		var res sender.PushResult
		var sendErr error
		var label string

		sendOnce := func(t protocol.DeviceInfo) (sender.PushResult, error) {
			switch content.Kind {
			case clipboard.ContentText:
				label = "文本"
				return outSender.SendText(runCtx, t, content.Text, protocol.SyncSourceClipboard)
			case clipboard.ContentImage:
				label = "截图"
				return outSender.SendImageBytes(runCtx, t, "", content.PNGBytes, protocol.SyncSourceClipboard)
			default:
				return sender.PushResult{}, errors.New("不支持的剪贴板类型")
			}
		}

		res, sendErr = sendOnce(target)
		if errors.Is(sendErr, sender.ErrLANProbe) {
			trayApp.ShowNotification(
				"AirClip 等待手机端接收",
				"请 15 秒内打开手机端 AirClip 首页，打开后将自动开始传输",
			)
			if waitedTarget, found := waitForPhoneAvailable(runCtx, target.DeviceID, target.LANOnly); found {
				res, sendErr = sendOnce(waitedTarget)
			}
		}

		if sendErr != nil {
			log.Printf("manual push (%s) to %s failed: %v", content.Kind, target.Hint(), sendErr)
			trayApp.ShowNotification("AirClip 发送失败", sender.FriendlyError(sendErr))
			return
		}
		log.Printf("manual pushed %s (%d bytes) to %s via %s", label, res.Bytes, target.Hint(), res.Mode)
		if res.Mode == protocol.ModeOffline {
			trayApp.ShowNotification(
				"AirClip 已通过公网暂存发送",
				fmt.Sprintf("已将%s发送到 %s（公网暂存）；如需局域网直传请打开手机端 App", label, res.TargetName),
			)
		} else {
			trayApp.ShowNotification(
				"AirClip 已发送",
				fmt.Sprintf("已将%s发送到 %s（%s）", label, res.TargetName, sender.RouteLabel(res.Mode)),
			)
		}
	}

	var shutdownOnce sync.Once
	shutdown := func() {
		shutdownOnce.Do(func() {
			log.Printf("AirClip shutting down...")
			cancelRun()
			relayClient.Close()
			if discovery != nil {
				_ = discovery.Close()
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = lanServer.Close(ctx)
			_ = webUI.Close(ctx)
			agg.Close()
			if trayApp != nil {
				trayApp.Quit()
			}
		})
	}

	desk := &desktop{}
	home := func() { desk.open(runCtx, "home") }
	desk.handle = desktopHandler(runCtx, desk, store, appDir, cacheDir, history, func() []protocol.DeviceInfo {
		return peerList(store.Network(), relayClient.Status().Devices, snapshotLANPeers(), true)
	}, func() {
		found := discoverAndCacheLANPeers(runCtx, store.Network())
		syncCtx, cancel := context.WithTimeout(runCtx, 2*time.Second)
		outSender.SyncLANRoutes(syncCtx, routePeers(store.Get(), found))
		cancel()
		_ = store.SyncRoutes(runCtx)
	}, sendFilesSmart, handleManualPushClipboard, func() string {
		addrs := getLANAddrs()
		first := ""
		if len(addrs) > 0 {
			first = addrs[0]
		}
		return qr.BuildPairURI(store.Network(), first, certBundle.Fingerprint)
	}, shutdown, func() bool { return relayClient.Status().Connected }, outSender, func() { trayApp.ShowDropZone() })
	trayApp = tray.NewApp(tray.Callbacks{
		OnHome: home, OnTransfers: func() { desk.open(runCtx, "live") },
		DiscoverLAN: func() {
			discoverAndCacheLANPeers(runCtx, store.Get())
			refreshStatus(relayClient.Status())
		},
		GetMenuState: func() tray.MenuState {
			cfg := store.Network()
			st := relayClient.Status()
			remotes := peerList(cfg, st.Devices, snapshotLANPeers(), false)
			conn, statusText := trayStatus(cfg, st, remotes)
			autoEnabled, _ := autostart.IsEnabled()
			targetOpts := make([]tray.TargetOption, 0, len(remotes))
			for _, d := range remotes {
				targetOpts = append(targetOpts, tray.TargetOption{
					DeviceID: d.DeviceID, Name: d.DisplayName(), Platform: d.Platform,
					Online: d.Online, LANFound: d.LANFound, Presence: d.Presence(),
					Active: d.DeviceID == cfg.DefaultTargetID, Allowed: cfg.Allowed(d.DeviceID),
				})
			}
			if len(targetOpts) == 1 && cfg.DefaultTargetID == "" {
				targetOpts[0].Active = true
			}

			return tray.MenuState{
				Connected:       conn,
				Tooltip:         statusText,
				DefaultID:       cfg.DefaultTargetID,
				DefaultAllowed:  cfg.Allowed(cfg.DefaultTargetID),
				Targets:         targetOpts,
				HotkeyEnabled:   cfg.HotkeyEnabled,
				QuickSendHotkey: cfg.QuickSendHotkey,
				AutoStart:       autoEnabled,
			}
		},
		GetKeys:         store.Get,
		OnPushClipboard: func() { handleManualPushClipboard("") },
		OnPickFiles:     func() { desk.open(runCtx, "picker") },
		OnDropFiles: func(targetDeviceID string, paths []string) {
			sendFilesSmart(targetDeviceID, paths)
		},
		OnSelectTarget: func(deviceID string) {
			_, err := store.Update(func(c *config.Config) {
				c.DefaultTargetID = deviceID
			})
			if err != nil {
				trayApp.ShowNotification("AirClip 设置失败", err.Error())
				return
			}
			name := protocol.IDHint(deviceID)
			for _, d := range peerList(store.Get(), relayClient.Status().Devices, snapshotLANPeers(), false) {
				if d.DeviceID == deviceID {
					name = d.DisplayName()
					break
				}
			}
			trayApp.ShowNotification("AirClip 默认目标已切换", fmt.Sprintf("当前发送目标：%s", name))
		},
		OnShowQR:     func() { desk.open(runCtx, "pair") },
		OnOpenConfig: func() { desk.open(runCtx, "network") },
		OnToggleAuto: func() {
			enabled, err := autostart.IsEnabled()
			if err != nil {
				trayApp.ShowNotification("AirClip 开机自启检测失败", err.Error())
				return
			}
			next := !enabled
			if err := autostart.SetEnabled(next); err != nil {
				trayApp.ShowNotification("AirClip 开机自启设置失败", err.Error())
				return
			}
			if next {
				trayApp.ShowNotification("AirClip 开机自启已开启", "下次登录 Windows 时将自动在托盘后台启动")
			} else {
				trayApp.ShowNotification("AirClip 开机自启已关闭", "已从当前用户启动项移除")
			}
		},
		OnOpenCacheDir: func() {
			dir := receiveDir(appDir, store.Get())
			err := os.MkdirAll(dir, 0700)
			if err == nil {
				err = tray.OpenShell(dir)
			}
			if err != nil {
				trayApp.ShowNotification("AirClip 打开接收文件夹失败", err.Error())
			}
		},
		OnClearCache: func() {
			stats, err := cleanStaging(cacheDir)
			if err != nil {
				trayApp.ShowNotification("AirClip 清理缓存失败", err.Error())
				return
			}
			freedMB := float64(stats.FreedBytes) / (1024 * 1024)
			trayApp.ShowNotification("AirClip 缓存已清理", fmt.Sprintf("已移除 %d 个缓存目录，释放 %.2f MiB", stats.RemovedDirs, freedMB))
		},
		Outgoing: func(id string) ([]tray.PendingFile, error) { return pendingFiles(runCtx, store.Network(), id) },
		OnQuit:   shutdown,
	})

	openPage := func(page string) bool {
		var getURL func() (string, error)
		switch page {
		case "::airclip-home::":
			home()
			return true
		case "::airclip-web-config::":
			getURL = webUI.ConfigURL
		case "::airclip-web-pair::":
			getURL = webUI.PairURL
		default:
			return false
		}
		u, err := getURL()
		if err == nil {
			err = tray.OpenShell(u)
		}
		if err != nil {
			trayApp.ShowNotification("AirClip 打开网页失败", err.Error())
		}
		return true
	}
	go serveExplorer(pipeEndpoint(), nil, func(id string, paths []string) {
		if len(paths) == 1 && openPage(paths[0]) {
			return
		}
		sendFilesSmart(id, paths)
	})
	if launch != "" {
		go func() {
			select {
			case <-trayApp.Ready():
				openPage(launch)
			case <-runCtx.Done():
			}
		}()
	}
	if fromExplorer {
		go func() {
			select {
			case <-trayApp.Ready():
				sendFilesSmart("", os.Args[2:])
			case <-runCtx.Done():
			}
		}()
	}
	relayClient.Start(runCtx)
	// Start after the tray is assigned. Configuration writes also notify it.
	go func() {
		ticker := time.NewTicker(6 * time.Second)
		defer ticker.Stop()
		for {
			cfg := store.Network()
			for _, peer := range relayClient.Status().Devices {
				if peer.Online && peer.DeviceID != cfg.DeviceID && !cfg.Hidden(peer.DeviceID) {
					store.PeerPolicy(peer.DeviceID)
				}
			}
			_ = store.SyncRoutes(runCtx)
			select {
			case <-runCtx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	// Refresh on a worker so a LAN-only phone appears before a drag starts.
	go func() {
		tick := time.NewTicker(10 * time.Second)
		defer tick.Stop()
		for {
			found := discoverAndCacheLANPeers(runCtx, store.Get())
			refreshStatus(relayClient.Status())
			syncCtx, cancel := context.WithTimeout(runCtx, 3*time.Second)
			outSender.SyncLANRoutes(syncCtx, routePeers(store.Get(), found))
			cancel()
			select {
			case <-runCtx.Done():
				return
			case <-tick.C:
			}
		}
	}()

	// Graceful exit on Ctrl+C / SIGTERM if started from terminal.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		shutdown()
	}()

	// Helpful startup status sync + first-run pure-LAN hint.
	go func() {
		time.Sleep(800 * time.Millisecond)
		refreshStatus(relayClient.Status())

		cfg := store.Network()
		if strings.TrimSpace(cfg.ServerURL) == "" {
			trayApp.ShowNotification("AirClip 纯局域网已就绪", "无需服务器：右键托盘点击「显示配对二维码」，手机扫码即可直连")
		}
	}()

	if err := trayApp.Run(); err != nil {
		log.Printf("tray loop exited with error: %v", err)
	}
	shutdown()
}

func runSendCLI(paths []string) {
	appDir, err := config.AppDataDir()
	if err == nil {
		_ = os.MkdirAll(appDir, 0o700)
		if logFile := initLogger(filepath.Join(appDir, "airclip.log")); logFile != nil {
			defer logFile.Close()
		}
	}

	if len(paths) == 0 {
		tray.ShowMessageBox("AirClip 发送", "未选择任何文件。", true)
		return
	}

	cfgPath, err := config.DefaultConfigPath()
	if err != nil {
		tray.ShowMessageBox("AirClip 发送失败", fmt.Sprintf("无法定位配置文件：%v", err), true)
		return
	}
	cfg, err := config.LoadFromPath(cfgPath, config.PortableConfigPath())
	if err != nil {
		tray.ShowMessageBox("AirClip 发送失败", fmt.Sprintf("加载配置失败：%v", err), true)
		return
	}
	if strings.TrimSpace(cfg.Token) == "" {
		tray.ShowMessageBox("AirClip 未配置", "请先启动 AirClip 托盘程序生成密钥或配置服务器。", true)
		return
	}

	if cfg.Disconnect {
		cfg.ServerURL = ""
	}
	outSender := sender.New(func() config.Config { return cfg })

	hasServer := serverAllowed(cfg, "")
	fresh := lan.DiscoverPeers(context.Background(), cfg.Token, lan.DefaultDiscoveryPort, 800*time.Millisecond)
	target, ok := chooseTarget(cfg, nil, fresh, "")
	if !ok && hasServer {
		fetchCtx, cancelFetch := context.WithTimeout(context.Background(), 15*time.Second)
		fetched, err := outSender.FetchDevices(fetchCtx)
		cancelFetch()
		if err != nil {
			log.Printf("cli --send FetchDevices failed (will try UDP LAN discovery): %v", err)
		} else {
			target, ok = chooseTarget(cfg, fetched, fresh, "")
		}
	}
	if !ok && !hasServer {
		// Pure LAN: wait up to 15s for user to open Android AirClip homepage.
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			udpCtx, cancelUDP := context.WithTimeout(context.Background(), 700*time.Millisecond)
			udpPeers := lan.DiscoverPeers(udpCtx, cfg.Token, lan.DefaultDiscoveryPort, 500*time.Millisecond)
			cancelUDP()
			if t, found := chooseTarget(cfg, nil, udpPeers, ""); found {
				target = t
				ok = true
				break
			}
			time.Sleep(400 * time.Millisecond)
		}
	}
	if !ok {
		tray.ShowMessageBox("AirClip 未发现目标设备", targetHint(cfg, ""), true)
		return
	}

	res, err := outSender.SendFiles(context.Background(), target, paths, protocol.SyncSourceShare)
	if err != nil {
		log.Printf("cli --send failed to %s: %v", target.Hint(), err)
		tray.ShowMessageBox("AirClip 发送失败", sender.FriendlyError(err), true)
		return
	}
	log.Printf("cli --send succeeded: %d files (%d bytes) -> %s via %s", res.Count, res.Bytes, target.Hint(), res.Mode)
	if res.Mode == protocol.ModeOffline {
		tray.ShowMessageBox("AirClip 已通过公网暂存发送", fmt.Sprintf("已发送 %d 个文件到 %s（公网暂存）；如需局域网直传请打开手机端 AirClip 首页。", res.Count, res.TargetName), false)
	}
}

func initLogger(path string) *os.File {
	if info, err := os.Stat(path); err == nil && info.Size() > 2*1024*1024 {
		_ = os.Truncate(path, 0)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil
	}
	log.SetOutput(f)
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	return f
}
