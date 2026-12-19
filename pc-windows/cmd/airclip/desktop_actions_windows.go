package main

import (
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/qr"
	"airclip/pc-windows/internal/sender"
	"airclip/pc-windows/internal/transfer"
	"airclip/pc-windows/internal/tray"
	"context"
	"encoding/base64"
	"errors"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"
	"time"
)

type objectMap = map[string]any

func desktopHandler(ctx context.Context, desk *desktop, store *config.Store, root, cache string, h *journal, peers func() []protocol.DeviceInfo, refresh func(), send func(config.Config, string, []string), push func(config.Config, string), pair func() string, shutdown func(), online func() bool, outSender *sender.Sender, dropzone func()) func(command) (any, error) {
	desk.phone.root, desk.phone.cache, desk.phone.history = root, cache, h
	store.OnChange(desk.phone.changed)
	desk.phone.serverOnline = online
	sources := func() []protocol.DeviceInfo {
		all := peers()
		if desk.sends == nil || desk.sends.book == nil {
			return all
		}
		// Match the visible list, including known LAN peers between observations.
		rows, _ := desk.sends.book.list(store.Network(), all)
		out := make([]protocol.DeviceInfo, 0, len(rows))
		for _, row := range rows {
			out = append(out, row.DeviceInfo)
		}
		return out
	}
	var outgoing outbox
	return func(q command) (any, error) {
		if q.Action == "pullPhone" {
			if q.State == "pick" || q.State == "multi" {
				return desk.phone.selectSource(ctx, store, sources, q)
			}
			return desk.phone.start(ctx, store, sources, q)
		}
		c := store.Get()
		dir := receiveDir(root, c)
		switch q.Action {
		case "snapshot":
			all := peers()
			confirm := false
			numbers := map[string]int{}
			if desk.sends != nil && desk.sends.book != nil {
				var numbered []numberedPeer
				numbered, confirm = desk.sends.book.list(c, all)
				all = nil
				for _, n := range numbered {
					numbers[n.DeviceID] = n.Number
					all = append(all, n.DeviceInfo)
				}
			}
			rows := desktopDevices(c, all)
			desk.phone.annotate(c, all, rows)
			for i, d := range desktopPeers(c, all) {
				if reason := desk.phone.sourceBlocked(c, d); reason != "" {
					rows[i]["pullReason"] = reason
				}
			}
			for _, row := range rows {
				row["number"] = numbers[row["id"].(string)]
			}
			h.Lock()
			version := h.version
			h.Unlock()
			tasks, wait, drafts, preparations, displayBatches := desk.sends.transferDisplay()
			var received any
			if desk.received != nil {
				received = desk.received()
			}
			return objectMap{
				"confirmTarget": confirm, "canRepair": hasRemovedPeers(c), "listVersion": c.WindowsListVersion, "devices": rows, "target": c.DefaultTargetID, "id": c.DeviceID, "name": c.DeviceName,
				"lanReceived": received, "lanBatches": desk.sends.deliveries(), "unsent": drafts, "sendWait": wait, "sendPreparations": preparations, "displayBatches": displayBatches, "sendGroup": c.GroupGeneration,
				"sendNotices": c.SendNotices(), "taskbarScope": c.TaskbarScope, "taskbarColor": c.TaskbarColor,
				"theme": c.Theme, "accent": c.Accent, "dropPosition": c.DropPosition,
				"phoneGroup": c.GroupGeneration, "phonePull": desk.phone.status(), "pullSource": c.DefaultPullID,
				"server": c.ServerURL, "disconnect": c.Disconnect, "online": !c.Disconnect && c.ServerURL != "" && online(),
				"dir": dir, "configPath": store.Path(), "tasks": tasks, "page": desk.takePage(), "version": version,
				"filesKey": c.FilesKey, "clipboardKey": c.ClipboardKey, "pullKey": c.PullKey, "hotkeysGlobal": c.HotkeysGlobal, "dragKey": c.QuickSendHotkey, "dragEnabled": c.HotkeyEnabled,
				"lanOnly": c.SendLANOnly, "atomic": c.BatchMode == config.BatchModeAtomic, "bitmap": c.SingleImageMode == config.SingleImageBitmap,
				"lanPort": c.LANPort, "cacheDays": c.CacheRetentionDays, "cacheMB": c.CacheMaxMB, "relayThreads": c.RelayMaxThreads,
			}, nil
		case "history":
			entries, v := h.snapshot()
			return objectMap{"list": entries, "version": v}, nil
		case "review":
			entries, v := h.snapshot()
			var n int
			var size int64
			dirs := map[string]bool{}
			for _, e := range entries {
				if e.owned() {
					n++
					size += e.Size
					dirs[filepath.Dir(e.Path)] = true
				}
			}
			return objectMap{"count": n, "size": size, "dirs": dirs, "version": v}, nil
		case "clear":
			return nil, h.clear(q.Version, recycleFile)
		case "clean":
			return desk.cache.PruneStaging(0, 0, time.Now())
		case "resolve":
			return nil, transfer.Resolve(q.ID, q.State)
		case "control":
			if q.State == transfer.Running || q.State == transfer.Paused || q.State == transfer.Cancelled {
				return nil, transfer.Apply(q.IDs, q.State, q.Whole)
			}
		case "cancelPhone":
			if q.Version > 0 {
				desk.phone.stop(q.Version)
			}
		case "refresh":
			go refresh()
		case "checkLAN", "continueLAN", "resumeLAN", "removeLAN":
			return nil, desk.sends.deliveryAction(ctx, q.ID, q.Action)
		case "resumeDraft", "discardDraft":
			return nil, desk.sends.draftAction(ctx, q.ID, q.Action == "resumeDraft")
		case "useWAN", "sendChoice", "storeWait", "cancelWait":
			// WebView cards, including stale ones, have no channel authority.
			return nil, errSendChanged
		case "drop", "push":
			auth := store.Network()
			if q.Version < 0 || !currentPeerChoice(auth, uint64(q.Version), q.PeerVersion, q.ID) || q.Value != auth.ServerURL || (q.ID == "" && q.ListVersion != auth.WindowsListVersion) {
				return nil, errSendChanged
			}
			// Home carries the displayed default to detect stale drops and file
			// dialogs. It is not an explicit destination like a tray card.
			if q.ID != auth.DefaultTargetID {
				return nil, errSendChanged
			}
			if q.Action == "push" {
				go push(auth, "")
			} else {
				if err := checkClipboardFiles(q.Files); err != nil {
					return nil, err
				}
				go send(auth, "", q.Files)
			}
		case "pair":
			b, err := qr.EncodePNG(pair(), 320)
			return base64.StdEncoding.EncodeToString(b), err
		case "pairURI":
			return pair(), nil
		case "token":
			return c.Token, nil
		case "openConfig":
			return nil, tray.OpenShell(filepath.Dir(store.Path()))
		case "dropPreview":
			return desk.dropPreview.apply(store, q)
		case "dropzone":
			if dropzone != nil {
				dropzone()
			}
		case "limits":
			if err := setDesktopPreference(store, q); err != nil {
				return nil, err
			}
			limits := store.Get()
			if _, err := desk.cache.PruneStaging(limits.CacheRetentionDays, limits.CacheMaxMB, time.Now()); err != nil {
				return nil, errors.New("设置已保存，临时缓存未能全部清理，请检查目录权限")
			}
		case "shortcutSettings":
			return nil, desk.saveShortcuts(store, q.Value)
		case "shortcutCapture":
			if desk.shortcutCapture == nil {
				return nil, errors.New("快捷键服务不可用")
			}
			return nil, desk.shortcutCapture(q.Flag)
		case "keys":
			if desk.shortcutApply != nil {
				return nil, errors.New("请在快捷键设置中修改")
			}
			return nil, setDesktopPreference(store, q)
		case "dragSettings", "toggle", "hide", "appearance", "taskbarSettings", "sendNoticeSettings":
			return nil, setDesktopPreference(store, q)
		case "system":
			return desktopSystemSettings()
		case "vps", "pending", "revoke":
			return desktopRelayAction(ctx, store, &outgoing, outSender, q)
		case "exitStatus":
			return desk.sends.exitStatus(), nil
		case "quit":
			if shutdown == nil || desk.sends == nil {
				return nil, errExiting
			}
			if err := desk.sends.prepareExit(q.Flag); err != nil {
				return nil, err
			}
			go shutdown()
		case "open":
			return nil, openReceiveDir(cache, dir)
		case "removeDevice":
			return nil, removeDesktopPeer(store, desk.sends, peers, q)
		case "findRemoved", "repairDevice":
			return repairDesktopPeer(ctx, store, q, discoverForRepair)
		case "defaultPull":
			return nil, desk.phone.setSource(store, sources, q)
		case "default":
			if q.ID == c.DeviceID || c.Hidden(q.ID) {
				return nil, errors.New("请选择可见的其他设备")
			}
			return nil, updateDesktopPeer(store, q, func(v *config.Config) { v.DefaultTargetID = q.ID })
		case "device":
			if q.ID == "" || q.ID == c.DeviceID || q.Mask < 1 || q.Mask > 7 {
				return nil, errors.New("至少保留一个通道")
			}
			if c.ServerURL == "" && q.Mask&config.Local == 0 && q.Mask != c.Routes[q.ID].Effective() {
				return nil, errors.New("未配置服务器时，请至少保留局域网通道")
			}
			if q.Address != "" {
				ap, err := netip.ParseAddrPort(q.Address)
				if err != nil || ap.Port() == 0 {
					return nil, errors.New("请填写 IP 和端口，例如 10.0.0.2:18443")
				}
			}
			var peer protocol.DeviceInfo
			for _, p := range desktopPeers(c, peers()) {
				if p.DeviceID == q.ID {
					peer = p
					break
				}
			}
			if peer.DeviceID == "" {
				return nil, errors.New("设备已离线")
			}
			e := updateDesktopPeer(store, q, func(v *config.Config) {
				if v.Aliases == nil {
					v.Aliases = map[string]string{}
				}
				if v.Pinned == nil {
					v.Pinned = map[string]bool{}
				}
				id := q.ID
				v.SetRoute(id, q.Mask, q.Address)
				r := v.Routes[id]
				r.Name = peer.DisplayName()
				if peer.LANCertFP != "" {
					r.Fingerprint = peer.LANCertFP
				}
				v.Routes[id] = r
				v.Aliases[id] = strings.TrimSpace(q.Alias)
				v.Pinned[id] = q.Flag
			})
			if e == nil {
				go func(target protocol.DeviceInfo) {
					if outSender != nil {
						syncCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
						outSender.SyncLANRoutes(syncCtx, routePeers(store.Get(), []protocol.DeviceInfo{target}))
						cancel()
					}
					_ = store.SyncRoutes(ctx)
				}(peer)
			}
			return nil, e
		case "settings":
			// Older clients saved both panels in one request. A network-only
			// change must still work when a removable receive drive is absent.
			local, network := q.State == "local" || q.State == "", q.State == "network" || q.State == ""
			if !local && !network {
				return nil, errors.New("未知的设置页")
			}
			q.Token = strings.TrimSpace(q.Token)
			q.Value = strings.TrimSpace(q.Value)
			q.Alias = strings.TrimSpace(q.Alias)
			if network && q.Value != "" {
				u, err := url.Parse(q.Value)
				if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
					return nil, errors.New("服务器地址无效")
				}
			}
			if local {
				if !filepath.IsAbs(q.Address) {
					return nil, errors.New("请选择完整保存路径")
				}
				q.Address = filepath.Clean(q.Address)
				if err := prepareReceiveDir(cache, q.Address, true); err != nil {
					return nil, err
				}
			}
			_, e := store.Update(func(v *config.Config) {
				if network {
					v.Disconnect = q.Flag
					v.ServerURL = q.Value
					if q.Token != "" {
						v.Token = q.Token
					}
				}
				if local {
					v.ReceiveDir = q.Address
					if q.Alias != "" {
						v.DeviceName = q.Alias
					}
				}
			})
			return nil, e
		}
		return nil, nil
	}
}
