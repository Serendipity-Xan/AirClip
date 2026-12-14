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
	"airclip/pc-windows/internal/tray"
)

const singleInstanceMutexName = `Local\AirClip_Windows_SingleInstance`

func main() {
	// CLI --send mode bypasses the single-instance tray mutex so Explorer "Send to -> AirClip"
	// works seamlessly even while the background AirClip tray process is already running.
	if len(os.Args) >= 2 && os.Args[1] == "--send" {
		runSendCLI(os.Args[2:])
		return
	}

	mutexHandle, acquired, err := tray.AcquireSingleInstance(singleInstanceMutexName)
	if err == nil && !acquired {
		// Another AirClip tray instance is already running.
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
	store, err := config.NewStore(cfgPath, config.PortableConfigPath())
	if err != nil {
		log.Fatalf("load config: %v", err)
	}

	certBundle, err := lan.LoadOrCreateCert(appDir)
	if err != nil {
		log.Fatalf("load/create LAN TLS cert: %v", err)
	}
	log.Printf("AirClip starting: device_id=%s cert_fp=%s", store.Get().DeviceID, certBundle.Fingerprint)

	cacheDir, err := config.DefaultCacheDir()
	if err != nil {
		log.Fatalf("resolve cache dir: %v", err)
	}
	cacheMgr, err := receiver.NewCacheManager(cacheDir)
	if err != nil {
		log.Fatalf("init cache manager: %v", err)
	}

	var trayApp *tray.App
	clip := clipboard.NewWinClipboard()
	echoGuard := clipboard.NewEchoGuard(clipboard.DefaultEchoTTL)
	outSender := sender.New(store.Get)

	agg := receiver.NewAggregator(receiver.AggregatorOptions{
		Cache:             cacheMgr,
		Clipboard:         clip,
		EchoGuard:         echoGuard,
		GetConfig:         store.Get,
		InactivityTimeout: receiver.DefaultInactivityTimeout,
		OnDelivered: func(ev receiver.DeliveryEvent) {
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

	lanServer, err := lan.StartServer(store.Get().LANPort, certBundle, store.Get, agg)
	if err != nil {
		agg.Close()
		log.Fatalf("start LAN HTTPS server: %v", err)
	}
	log.Printf("LAN HTTPS receiver listening on port %d", lanServer.Port())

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

	mergePeerLists := func(wsDevices []protocol.DeviceInfo, extra []protocol.DeviceInfo) []protocol.DeviceInfo {
		byID := make(map[string]protocol.DeviceInfo, len(wsDevices)+len(extra))
		for _, d := range wsDevices {
			if d.DeviceID != "" {
				byID[d.DeviceID] = d
			}
		}
		for _, d := range extra {
			if d.DeviceID == "" {
				continue
			}
			if prev, exists := byID[d.DeviceID]; exists {
				merged := prev
				if d.Online {
					merged.Online = true
				}
				if d.LANCertFP != "" {
					merged.LANCertFP = d.LANCertFP
				}
				if d.Name != "" && (merged.Name == "" || merged.Name == merged.DeviceID) {
					merged.Name = d.Name
				}
				if d.Platform != "" && merged.Platform == "" {
					merged.Platform = d.Platform
				}
				seen := make(map[string]struct{}, len(merged.LANAddrs)+len(d.LANAddrs))
				var addrs []string
				for _, a := range append(append([]string(nil), d.LANAddrs...), merged.LANAddrs...) {
					if a == "" {
						continue
					}
					if _, dup := seen[a]; !dup {
						seen[a] = struct{}{}
						addrs = append(addrs, a)
					}
				}
				merged.LANAddrs = addrs
				if d.LastSeen > merged.LastSeen {
					merged.LastSeen = d.LastSeen
				}
				byID[d.DeviceID] = merged
			} else {
				byID[d.DeviceID] = d
			}
		}
		out := make([]protocol.DeviceInfo, 0, len(byID))
		for _, d := range byID {
			out = append(out, d)
		}
		return out
	}

	snapshotLANPeers := func() []protocol.DeviceInfo {
		lanPeersMu.Lock()
		defer lanPeersMu.Unlock()
		out := make([]protocol.DeviceInfo, 0, len(lanPeers))
		for _, d := range lanPeers {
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
		for _, d := range found {
			if d.DeviceID == "" || d.DeviceID == cfg.DeviceID {
				continue
			}
			lanPeers[d.DeviceID] = d
		}
		lanPeersMu.Unlock()
		return found
	}

	formatTrayStatus := func(st relay.Status) (connected bool, statusText, tooltip string) {
		cfg := store.Get()
		if strings.TrimSpace(cfg.ServerURL) == "" {
			if strings.TrimSpace(cfg.Token) != "" {
				lanAddrs := getLANAddrs()
				if len(lanAddrs) > 0 {
					return true,
						fmt.Sprintf("AirClip · 纯局域网就绪 (%s)", lanAddrs[0]),
						fmt.Sprintf("AirClip · 纯局域网就绪（%s，右键扫码直连，无需服务器）", lanAddrs[0])
				}
				return true, "AirClip · 纯局域网就绪", "AirClip · 纯局域网就绪（无需服务器，右键显示配对二维码）"
			}
			return false, "AirClip · 未配置", "AirClip · 未配置（右键打开设置）"
		}
		if st.Connected {
			totalDevices := len(st.Devices)
			if totalDevices == 0 {
				totalDevices = st.OnlinePeers + 1
			}
			statusText = fmt.Sprintf("AirClip · 已连接 (%d 台设备)", totalDevices)
			tooltip = fmt.Sprintf("AirClip · 已连接（%d 台其他设备在线）", st.OnlinePeers)
			return true, statusText, tooltip
		}
		return false, "AirClip · 离线重连中", "AirClip · 离线重连中"
	}

	relayClient = relay.NewClient(relay.Options{
		GetConfig:   store.Get,
		GetLANAddrs: getLANAddrs,
		CertFP:      certBundle.Fingerprint,
		Ingestor:    agg,
		Logf:        log.Printf,
		OnStatusChange: func(st relay.Status) {
			if trayApp != nil {
				conn, _, tip := formatTrayStatus(st)
				trayApp.UpdateStatus(conn, tip)
			}
		},
	})

	webUI.SetDevicesProvider(func() []protocol.DeviceInfo {
		return relayClient.Status().Devices
	})

	// Track connection-relevant fields so local toggles don't needlessly drop & reconnect WS.
	var connCfgMu sync.Mutex
	initCfg := store.Get()
	lastServerURL := initCfg.ServerURL
	lastToken := initCfg.Token
	lastDeviceName := initCfg.DeviceName

	store.OnChange(func(cfg config.Config) {
		log.Printf("config updated: server_url=%s batch_mode=%s single_image_mode=%s auto_text=%v auto_img=%v target=%s",
			cfg.ServerURL, cfg.BatchMode, cfg.SingleImageMode, cfg.AutoSyncClipboardText, cfg.AutoSyncClipboardImage, cfg.DefaultTargetID)
		if trayApp != nil {
			trayApp.SetHotkeyEnabled(cfg.HotkeyEnabled)
		}
		connCfgMu.Lock()
		reconnect := cfg.ServerURL != lastServerURL || cfg.Token != lastToken || cfg.DeviceName != lastDeviceName
		if reconnect {
			lastServerURL = cfg.ServerURL
			lastToken = cfg.Token
			lastDeviceName = cfg.DeviceName
		}
		connCfgMu.Unlock()
		if reconnect {
			relayClient.NotifyConfigChanged()
		}
	})

	runCtx, cancelRun := context.WithCancel(context.Background())
	relayClient.Start(runCtx)

	resolveTarget := func(ctx context.Context, allowActiveDiscovery bool) (protocol.DeviceInfo, bool) {
		cfg := store.Get()
		combined := mergePeerLists(relayClient.Status().Devices, snapshotLANPeers())
		if target, ok := sender.ResolveTarget(combined, cfg.DeviceID, cfg.DefaultTargetID); ok {
			return target, true
		}
		if allowActiveDiscovery && cfg.ServerURL != "" && cfg.Token != "" {
			fetchCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			if fetched, err := outSender.FetchDevices(fetchCtx); err == nil {
				combined = mergePeerLists(fetched, snapshotLANPeers())
				if target, ok := sender.ResolveTarget(combined, cfg.DeviceID, cfg.DefaultTargetID); ok {
					return target, true
				}
			}
		}
		if allowActiveDiscovery && strings.TrimSpace(cfg.Token) != "" {
			discovered := discoverAndCacheLANPeers(ctx, cfg)
			combined = mergePeerLists(combined, discovered)
			if target, ok := sender.ResolveTarget(combined, cfg.DeviceID, cfg.DefaultTargetID); ok {
				return target, true
			}
		}
		return protocol.DeviceInfo{}, false
	}

	var autoSyncMu sync.Mutex
	var lastAutoHash string
	var lastAutoAt time.Time

	handleAutoClipboardSync := func() {
		cfg := store.Get()
		if !cfg.AutoSyncClipboardText && !cfg.AutoSyncClipboardImage {
			return
		}
		if strings.TrimSpace(cfg.Token) == "" {
			return
		}

		content, err := clip.Read()
		if err != nil || content.Kind == clipboard.ContentEmpty {
			return
		}
		if echoGuard.IsSuppressed(content.Hash) {
			log.Printf("clipboard auto-sync skipped by EchoGuard (kind=%s)", content.Kind)
			return
		}

		// Never auto-push CF_HDROP files on Ctrl+C (files require explicit Ctrl+Alt+S, tray picker, or SendTo).
		if content.Kind == clipboard.ContentFiles {
			return
		}

		// Deduplicate duplicate OS WM_CLIPBOARDUPDATE bursts within 2 seconds.
		autoSyncMu.Lock()
		if content.Hash != "" && content.Hash == lastAutoHash && time.Since(lastAutoAt) < 2*time.Second {
			autoSyncMu.Unlock()
			return
		}
		lastAutoHash = content.Hash
		lastAutoAt = time.Now()
		autoSyncMu.Unlock()

		switch content.Kind {
		case clipboard.ContentText:
			if !cfg.AutoSyncClipboardText {
				return
			}
			if len(content.Text) == 0 || len(content.Text) > sender.MaxAutoSyncTextBytes {
				return
			}
			target, ok := resolveTarget(runCtx, false)
			if !ok {
				return
			}
			sendCtx, cancel := context.WithTimeout(runCtx, 25*time.Second)
			defer cancel()
			res, err := outSender.SendText(sendCtx, target, content.Text, protocol.SyncSourceClipboard)
			if err != nil {
				log.Printf("auto-sync text to %s failed: %v", target.Name, err)
				var apiErr *sender.APIError
				if errors.As(err, &apiErr) && apiErr.StatusCode == 409 && trayApp != nil {
					trayApp.ShowNotification("AirClip 自动同步失败", sender.FriendlyError(err))
				}
				return
			}
			log.Printf("auto-synced clipboard text (%d bytes) to %s via %s", res.Bytes, res.TargetName, res.Mode)

		case clipboard.ContentImage:
			if !cfg.AutoSyncClipboardImage {
				return
			}
			if len(content.PNGBytes) == 0 || len(content.PNGBytes) > sender.MaxAutoSyncImageBytes {
				return
			}
			target, ok := resolveTarget(runCtx, false)
			if !ok {
				return
			}
			sendCtx, cancel := context.WithTimeout(runCtx, 60*time.Second)
			defer cancel()
			res, err := outSender.SendImageBytes(sendCtx, target, "", content.PNGBytes, protocol.SyncSourceClipboard)
			if err != nil {
				log.Printf("auto-sync image to %s failed: %v", target.Name, err)
				var apiErr *sender.APIError
				if errors.As(err, &apiErr) && apiErr.StatusCode == 409 && trayApp != nil {
					trayApp.ShowNotification("AirClip 自动同步失败", sender.FriendlyError(err))
				}
				return
			}
			log.Printf("auto-synced clipboard screenshot (%d bytes) to %s via %s", res.Bytes, res.TargetName, res.Mode)
		}
	}

	handleManualPushClipboard := func() {
		cfg := store.Get()
		if strings.TrimSpace(cfg.Token) == "" {
			trayApp.ShowNotification("AirClip 未配置", "请先右键打开「配置服务器与密钥...」完成配置")
			return
		}
		target, ok := resolveTarget(runCtx, true)
		if !ok {
			if strings.TrimSpace(cfg.ServerURL) == "" {
				trayApp.ShowNotification("AirClip 未发现局域网目标设备", "纯局域网模式下，请在手机端开启「实时接收」后再发送")
			} else {
				trayApp.ShowNotification("AirClip 未发现目标设备", "请先在手机端扫码配对，或检查网络连接")
			}
			return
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

		var res sender.PushResult
		var sendErr error
		var label string

		switch content.Kind {
		case clipboard.ContentText:
			label = "文本"
			res, sendErr = outSender.SendText(runCtx, target, content.Text, protocol.SyncSourceClipboard)
		case clipboard.ContentImage:
			label = "截图"
			res, sendErr = outSender.SendImageBytes(runCtx, target, "", content.PNGBytes, protocol.SyncSourceClipboard)
		case clipboard.ContentFiles:
			label = fmt.Sprintf("%d 个文件", len(content.Files))
			res, sendErr = outSender.SendFiles(runCtx, target, content.Files, protocol.SyncSourceShare)
		}

		if sendErr != nil {
			log.Printf("manual push (%s) to %s failed: %v", content.Kind, target.Name, sendErr)
			trayApp.ShowNotification("AirClip 发送失败", sender.FriendlyError(sendErr))
			return
		}
		log.Printf("manual pushed %s (%d bytes) to %s via %s", label, res.Bytes, res.TargetName, res.Mode)
		trayApp.ShowNotification(
			"AirClip 已发送",
			fmt.Sprintf("已将%s发送到 %s（%s）", label, res.TargetName, sender.RouteLabel(res.Mode)),
		)
	}

	handlePickFiles := func() {
		cfg := store.Get()
		if strings.TrimSpace(cfg.Token) == "" {
			trayApp.ShowNotification("AirClip 未配置", "请先右键打开「配置服务器与密钥...」完成配置")
			return
		}
		target, ok := resolveTarget(runCtx, true)
		if !ok {
			if strings.TrimSpace(cfg.ServerURL) == "" {
				trayApp.ShowNotification("AirClip 未发现局域网目标设备", "纯局域网模式下，请在手机端开启「实时接收」后再发送")
			} else {
				trayApp.ShowNotification("AirClip 未发现目标设备", "请先在手机端扫码配对，或检查网络连接")
			}
			return
		}

		paths, err := tray.PickFiles(fmt.Sprintf("选择要发送到 %s 的文件", target.Name))
		if err != nil {
			trayApp.ShowNotification("AirClip 打开文件选择器失败", err.Error())
			return
		}
		if len(paths) == 0 {
			return
		}

		res, err := outSender.SendFiles(runCtx, target, paths, protocol.SyncSourceShare)
		if err != nil {
			log.Printf("pick-files send to %s failed: %v", target.Name, err)
			trayApp.ShowNotification("AirClip 发送失败", sender.FriendlyError(err))
			return
		}
		log.Printf("sent %d picked files (%d bytes) to %s via %s", res.Count, res.Bytes, res.TargetName, res.Mode)
		trayApp.ShowNotification(
			"AirClip 文件已发送",
			fmt.Sprintf("已发送 %d 个文件到 %s（%s）", res.Count, res.TargetName, sender.RouteLabel(res.Mode)),
		)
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

	trayApp = tray.NewApp(tray.Callbacks{
		GetMenuState: func() tray.MenuState {
			cfg := store.Get()
			st := relayClient.Status()
			conn, statusText, tooltip := formatTrayStatus(st)
			autoEnabled, _ := autostart.IsEnabled()
			sendToEnabled, _ := sendto.IsEnabled()

			allDevices := mergePeerLists(st.Devices, snapshotLANPeers())
			remotes := sender.RemoteDevices(allDevices, cfg.DeviceID)
			activeTarget, hasTarget := sender.ResolveTarget(allDevices, cfg.DeviceID, cfg.DefaultTargetID)
			targetOpts := make([]tray.TargetOption, 0, len(remotes))
			for _, d := range remotes {
				name := d.Name
				if name == "" {
					name = d.DeviceID
				}
				targetOpts = append(targetOpts, tray.TargetOption{
					DeviceID: d.DeviceID,
					Name:     name,
					Platform: d.Platform,
					Online:   d.Online,
					Active:   hasTarget && d.DeviceID == activeTarget.DeviceID,
				})
			}
			activeName := ""
			if hasTarget {
				activeName = activeTarget.Name
				if activeName == "" {
					activeName = activeTarget.DeviceID
				}
			}

			return tray.MenuState{
				Connected:       conn,
				StatusText:      statusText,
				Tooltip:         tooltip,
				ActiveTarget:    activeName,
				Targets:         targetOpts,
				AutoSyncText:    cfg.AutoSyncClipboardText,
				AutoSyncImage:   cfg.AutoSyncClipboardImage,
				HotkeyEnabled:   cfg.HotkeyEnabled,
				BatchAtomic:     cfg.BatchMode == config.BatchModeAtomic,
				SingleImgBitmap: cfg.SingleImageMode == config.SingleImageBitmap,
				AutoStart:       autoEnabled,
				SendToEnabled:   sendToEnabled,
			}
		},
		OnPushClipboard:    handleManualPushClipboard,
		OnPickFiles:        handlePickFiles,
		OnClipboardChanged: handleAutoClipboardSync,
		OnSelectTarget: func(deviceID string) {
			_, err := store.Update(func(c *config.Config) {
				c.DefaultTargetID = deviceID
			})
			if err != nil {
				trayApp.ShowNotification("AirClip 设置失败", err.Error())
				return
			}
			name := deviceID
			for _, d := range relayClient.Status().Devices {
				if d.DeviceID == deviceID && d.Name != "" {
					name = d.Name
					break
				}
			}
			trayApp.ShowNotification("AirClip 默认目标已切换", fmt.Sprintf("当前发送目标：%s", name))
		},
		OnToggleAutoText: func() {
			updated, err := store.Update(func(c *config.Config) {
				c.AutoSyncClipboardText = !c.AutoSyncClipboardText
			})
			if err != nil {
				trayApp.ShowNotification("AirClip 设置失败", err.Error())
				return
			}
			if updated.AutoSyncClipboardText {
				trayApp.ShowNotification("AirClip 剪贴板文本自动同步已开启", "复制文本（≤64KB）将自动同步到目标设备")
			} else {
				trayApp.ShowNotification("AirClip 剪贴板文本自动同步已暂停", "你仍可随时按 Ctrl+Alt+S 手动推送")
			}
		},
		OnToggleAutoImage: func() {
			updated, err := store.Update(func(c *config.Config) {
				c.AutoSyncClipboardImage = !c.AutoSyncClipboardImage
			})
			if err != nil {
				trayApp.ShowNotification("AirClip 设置失败", err.Error())
				return
			}
			if updated.AutoSyncClipboardImage {
				trayApp.ShowNotification("AirClip 单张截图自动同步已开启", "截图（≤10MB）将自动压缩为 PNG 同步到目标设备")
			} else {
				trayApp.ShowNotification("AirClip 单张截图自动同步已关闭", "截图仅在手动按 Ctrl+Alt+S 时发送")
			}
		},
		OnShowQR: func() {
			u, err := webUI.PairURL()
			if err != nil {
				log.Printf("start pair webui failed: %v", err)
				return
			}
			if err := tray.OpenShell(u); err != nil {
				log.Printf("open pair URL failed: %v", err)
			}
		},
		OnOpenConfig: func() {
			u, err := webUI.ConfigURL()
			if err != nil {
				log.Printf("start config webui failed: %v", err)
				return
			}
			if err := tray.OpenShell(u); err != nil {
				log.Printf("open config URL failed: %v", err)
			}
		},
		OnToggleBatch: func() {
			updated, err := store.Update(func(c *config.Config) {
				if c.BatchMode == config.BatchModeAtomic {
					c.BatchMode = config.BatchModeImmediate
				} else {
					c.BatchMode = config.BatchModeAtomic
				}
			})
			if err != nil {
				trayApp.ShowNotification("AirClip 设置失败", err.Error())
				return
			}
			if updated.BatchMode == config.BatchModeAtomic {
				trayApp.ShowNotification("AirClip 批量模式已切换", "当前：收齐后一次性写入剪贴板（适合多文件批量发送）")
			} else {
				trayApp.ShowNotification("AirClip 批量模式已切换", "当前：逐个到达立即写入剪贴板")
			}
		},
		OnToggleImage: func() {
			updated, err := store.Update(func(c *config.Config) {
				if c.SingleImageMode == config.SingleImageBitmap {
					c.SingleImageMode = config.SingleImageFile
				} else {
					c.SingleImageMode = config.SingleImageBitmap
				}
			})
			if err != nil {
				trayApp.ShowNotification("AirClip 设置失败", err.Error())
				return
			}
			if updated.SingleImageMode == config.SingleImageBitmap {
				trayApp.ShowNotification("AirClip 单图模式已切换", "当前：单图优先写入位图 CF_DIB（适合直接 Ctrl+V）")
			} else {
				trayApp.ShowNotification("AirClip 单图模式已切换", "当前：单图按文件写入剪贴板 CF_HDROP")
			}
		},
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
		OnToggleSendTo: func() {
			enabled, err := sendto.IsEnabled()
			if err != nil {
				trayApp.ShowNotification("AirClip「发送到」检测失败", err.Error())
				return
			}
			next := !enabled
			if err := sendto.SetEnabled(next); err != nil {
				trayApp.ShowNotification("AirClip「发送到」设置失败", err.Error())
				return
			}
			if next {
				trayApp.ShowNotification("已添加到资源管理器「发送到」", "在任意文件上右键 → 发送到 → AirClip 即可一键发送")
			} else {
				trayApp.ShowNotification("已移除资源管理器「发送到」快捷方式", "你可以随时在托盘菜单重新开启")
			}
		},
		OnOpenCacheDir: func() {
			if err := tray.OpenShell(cacheMgr.Root()); err != nil {
				log.Printf("open cache dir failed: %v", err)
			}
		},
		OnClearCache: func() {
			stats, err := cacheMgr.ClearAll()
			if err != nil {
				trayApp.ShowNotification("AirClip 清理缓存失败", err.Error())
				return
			}
			freedMB := float64(stats.FreedBytes) / (1024 * 1024)
			trayApp.ShowNotification("AirClip 缓存已清理", fmt.Sprintf("已移除 %d 个缓存目录，释放 %.2f MiB", stats.RemovedDirs, freedMB))
		},
		OnQuit: shutdown,
	})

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
		st := relayClient.Status()
		conn, _, tip := formatTrayStatus(st)
		trayApp.UpdateStatus(conn, tip)

		cfg := store.Get()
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

	outSender := sender.New(func() config.Config { return cfg })

	var devices []protocol.DeviceInfo
	if strings.TrimSpace(cfg.ServerURL) != "" {
		fetchCtx, cancelFetch := context.WithTimeout(context.Background(), 15*time.Second)
		fetched, err := outSender.FetchDevices(fetchCtx)
		cancelFetch()
		if err != nil {
			log.Printf("cli --send FetchDevices failed (will try UDP LAN discovery): %v", err)
		} else {
			devices = fetched
		}
	}
	if _, ok := sender.ResolveTarget(devices, cfg.DeviceID, cfg.DefaultTargetID); !ok {
		udpCtx, cancelUDP := context.WithTimeout(context.Background(), 1200*time.Millisecond)
		udpPeers := lan.DiscoverPeers(udpCtx, cfg.Token, lan.DefaultDiscoveryPort, 800*time.Millisecond)
		cancelUDP()
		devices = append(devices, udpPeers...)
	}

	target, ok := sender.ResolveTarget(devices, cfg.DeviceID, cfg.DefaultTargetID)
	if !ok {
		if strings.TrimSpace(cfg.ServerURL) == "" {
			tray.ShowMessageBox("AirClip 未发现局域网目标设备", "纯局域网模式下，请先在手机端开启「实时接收」后再发送。", true)
		} else {
			tray.ShowMessageBox("AirClip 未发现目标设备", "当前集群中没有可发送的其他设备，请先在手机端扫码配对。", true)
		}
		return
	}

	res, err := outSender.SendFiles(context.Background(), target, paths, protocol.SyncSourceShare)
	if err != nil {
		log.Printf("cli --send failed to %s: %v", target.Name, err)
		tray.ShowMessageBox("AirClip 发送失败", sender.FriendlyError(err), true)
		return
	}
	log.Printf("cli --send succeeded: %d files (%d bytes) -> %s via %s", res.Count, res.Bytes, res.TargetName, res.Mode)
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
