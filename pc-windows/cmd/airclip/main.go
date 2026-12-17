//go:build windows

package main

import (
	"context"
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

	// Keep both legacy launch switches, including forwarding to an existing tray.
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
			forwardLaunch(launch, forwardExplorer, tray.ShowMessageBox)
		}
		// Only the tray owns live route state and the per-batch decision UI.
		if fromExplorer && !forwardExplorer(os.Args[2:]) {
			tray.ShowMessageBox("AirClip 未发送", "无法连接托盘，请重新启动新版 AirClip 后重试。", true)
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

	cache, err := openWindowsStaging(appDir, store.Get)
	if err != nil {
		log.Fatalf("init cache manager: %v", err)
	}
	defer cache.Close()
	cacheDir := cache.Root()

	history := openHistory(appDir)
	transfer.OnSent(history.sent)
	var trayApp *tray.App
	clip := clipboard.NewWinClipboard()
	echoGuard := clipboard.NewEchoGuard(clipboard.DefaultEchoTTL)
	outSender := sender.New(store.Network, store)

	agg := receiver.NewAggregator(receiver.AggregatorOptions{
		Cache:             cache.CacheManager,
		GroupLock:         store.GroupLock.RLocker(),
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

	store.OnChange(agg.GroupChanged)
	lanServer, err := lan.StartServer(store.Get().LANPort, certBundle, store.Get, agg, store)
	if err != nil {
		agg.Close()
		log.Fatalf("start LAN HTTPS server: %v", err)
	}
	log.Printf("LAN HTTPS receiver listening on port %d", lanServer.Port())

	pull := &windowsPull{store: store, read: clip.Read}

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

	webUI := newWebPair(store, getLANAddrs, certBundle.Fingerprint)

	var relayClient *relay.Client
	var lanPeersMu sync.Mutex
	lanPeers := make(map[string]protocol.DeviceInfo)
	lanGeneration := store.Get().GroupGeneration

	snapshotLANPeers := func() []protocol.DeviceInfo {
		lanPeersMu.Lock()
		defer lanPeersMu.Unlock()
		// A store commit is visible before its change listeners run.
		if lanGeneration != store.Get().GroupGeneration {
			return nil
		}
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
		if lanGeneration != cfg.GroupGeneration {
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

	relayClient = relay.NewWindowsClient(relay.Options{
		Store:           store,
		GetConfig:       store.Network,
		GetLANAddrs:     getLANAddrs,
		CertFP:          certBundle.Fingerprint,
		Ingestor:        agg,
		OnClipboardPull: pull.remoteSnapshot,
		Logf:            log.Printf,
		OnStatusChange:  refreshStatus,
	})

	pull.relayPeers = func() []protocol.DeviceInfo {
		if st := relayClient.Status(); st.Connected {
			return st.Devices
		}
		return nil
	}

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
		lanPeersMu.Lock()
		if cfg.GroupGeneration > lanGeneration {
			lanGeneration = cfg.GroupGeneration
			clear(lanPeers)
		}
		lanPeersMu.Unlock()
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

	sends := &windowsSends{store: store, status: relayClient.Status, local: snapshotLANPeers, discover: discoverAndCacheLANPeers}
	store.OnChange(sends.changed)
	sendFilesSmart := func(cfg config.Config, id string, paths []string) {
		res, err := sends.send(runCtx, cfg, id, clipboard.Content{Kind: clipboard.ContentFiles, Files: paths}, time.Now().Add(sendWait))
		sendNotice(trayApp.ShowNotification, res, err)
	}
	pull.dispatch = func(r pullRequest, paths []string, approved []os.FileInfo) {
		cfg := r.network()
		if cfg.Token == "" {
			return
		}
		var peers []protocol.DeviceInfo
		if r.channel == config.Local {
			fresh := discoverAndCacheLANPeers(runCtx, cfg)
			peers = routePeers(cfg, append(fresh, snapshotLANPeers()...))
		} else {
			peers = pull.relayPeers()
		}
		for _, peer := range peers {
			if peer.DeviceID == r.peer {
				res, err := r.sendFiles(runCtx, nil, peer, paths, approved)
				sendNotice(trayApp.ShowNotification, res, err)
				return
			}
		}
		trayApp.ShowNotification("AirClip 回传失败", "未找到原请求设备，未发送文件")
	}
	lanServer.SetAuthenticatedClipboardProvider(pull.authenticatedSnapshot)
	handleManualPushClipboard := func(cfg config.Config, id string) {
		deadline := time.Now().Add(sendWait)
		content, err := clip.Read()
		if err != nil {
			trayApp.ShowNotification("AirClip 读取剪贴板失败", err.Error())
			return
		}
		res, err := sends.send(runCtx, cfg, id, content, deadline)
		sendNotice(trayApp.ShowNotification, res, err)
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

	// Route control is independent of the selected file transports. Log state
	// transitions so a persistent outage does not flood the six-second poll.
	var routeLogMu sync.Mutex
	var lastRouteError string
	syncServerRoutes := func() {
		if store.Network().ServerURL == "" {
			return
		}
		err := store.SyncRoutes(runCtx)
		if runCtx.Err() != nil {
			return
		}
		routeLogMu.Lock()
		defer routeLogMu.Unlock()
		if err != nil {
			if msg := err.Error(); msg != lastRouteError {
				log.Printf("通道策略同步失败，稍后自动重试：%s", msg)
				lastRouteError = msg
			}
		} else if lastRouteError != "" {
			log.Print("通道策略同步已恢复")
			lastRouteError = ""
		}
	}

	desk := &desktop{cache: cache, sends: sends}
	sends.show = func() { desk.open(runCtx, "home") }
	desk.phone.writer, desk.phone.guard = clip, echoGuard
	home := func() { desk.open(runCtx, "home") }
	desk.handle = desktopHandler(runCtx, desk, store, appDir, cacheDir, history, func() []protocol.DeviceInfo {
		return peerList(store.Network(), relayClient.Status().Devices, snapshotLANPeers(), true)
	}, func() {
		found := discoverAndCacheLANPeers(runCtx, store.Network())
		syncCtx, cancel := context.WithTimeout(runCtx, 2*time.Second)
		outSender.SyncLANRoutes(syncCtx, routePeers(store.Get(), found))
		cancel()
		syncServerRoutes()
	}, sendFilesSmart, handleManualPushClipboard, webUI.uri, shutdown, func() bool { return relayClient.Status().Connected }, outSender, func() { trayApp.ShowDropZone() })
	var trayOutbox outbox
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
		OnPushClipboard: func() { handleManualPushClipboard(store.Network(), "") },
		OnPickFiles:     func() { desk.open(runCtx, "picker") },
		OnDropFiles: func(targetDeviceID string, paths []string) {
			sendFilesSmart(store.Network(), targetDeviceID, paths)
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
			if err := openReceiveDir(cacheDir, receiveDir(appDir, store.Get())); err != nil {
				trayApp.ShowNotification("AirClip 打开接收文件夹失败", err.Error())
			}
		},
		OnClearCache: func() {
			stats, err := cache.PruneStaging(0, 0, time.Now())
			if err != nil {
				trayApp.ShowNotification("AirClip 清理缓存失败", err.Error())
				return
			}
			freedMB := float64(stats.FreedBytes) / (1024 * 1024)
			trayApp.ShowNotification("AirClip 缓存已清理", fmt.Sprintf("已清理 %d 个旧会话，释放 %.2f MiB。保留运行中及最近一小时的缓存", stats.RemovedDirs, freedMB))
		},
		Outgoing: func(id string) ([]tray.PendingFile, error) { return trayOutbox.load(runCtx, store, id) },
		OnQuit:   shutdown,
	})

	openPage := func(page string) bool {
		switch page {
		case "::airclip-home::":
			home()
			return true
		case "::airclip-web-config::":
			// The legacy config listener would also expose its own stale /pair.
			desk.open(runCtx, "network")
			return true
		case "::airclip-web-pair::":
		default:
			return false
		}
		u, err := webUI.PairURL()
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
		sendFilesSmart(store.Network(), id, paths)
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
				sendFilesSmart(store.Network(), "", os.Args[2:])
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
			syncServerRoutes()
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
