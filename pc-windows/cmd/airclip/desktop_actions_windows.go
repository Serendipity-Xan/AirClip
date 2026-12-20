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
	"path/filepath"
	"strings"
	"time"
)

type objectMap = map[string]any

func desktopHandler(ctx context.Context, desk *desktop, store *config.Store, root, cache string, h *journal, peers func() []protocol.DeviceInfo, refresh func(), send func(config.Config, string, []string), push func(config.Config, string), pair func() string, shutdown func(), online func() bool, outSender *sender.Sender, dropzone func()) func(command) (any, error) {
	desk.phone.root, desk.phone.cache, desk.phone.history = root, cache, h
	store.OnChange(desk.phone.changed)
	desk.phone.serverOnline = online
	book := &peerBook{}
	if desk.sends != nil && desk.sends.book != nil {
		book = desk.sends.book
	}
	roster := func(c config.Config) desktopRoster {
		raw := peers()
		if !sameLANGroup(c, store.Network()) {
			return desktopRoster{confirm: true}
		}
		return book.roster(c, raw)
	}
	sources := func() []protocol.DeviceInfo {
		c := store.Network()
		if desk.sends == nil || desk.sends.book == nil {
			// A standalone pull host supplies its own list. Don't synthesize
			// missing send-only preferences as additional sources there.
			var out []protocol.DeviceInfo
			for _, d := range peers() {
				if validDesktopID(c, d.DeviceID) && !c.Hidden(d.DeviceID) && !c.WindowsRemoved(d.DeviceID) && (d.Online || d.LANFound || c.WindowsListed(d.DeviceID)) {
					out = append(out, d)
				}
			}
			return out
		}
		return roster(c).visible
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
			devices := roster(c)
			all, numbers, confirm := devices.visible, devices.numbers, devices.confirm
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
			version, historyWarning := h.status()
			tasks, wait, drafts, preparations, displayBatches := desk.sends.transferDisplay()
			serverMS, unreachable := desk.probe.snapshot(c, time.Now())
			var received any
			if desk.received != nil {
				cards := desk.received.ReceiveCards()
				received = cards[:min(20, len(cards))]
			}
			return objectMap{
				"otherDevices": managementDevices(c, devices.other), "removedDevices": managementDevices(c, devices.removed),
				"confirmTarget": confirm, "canRepair": hasRemovedPeers(c), "listVersion": c.WindowsListVersion, "devices": rows, "target": c.DefaultTargetID, "id": c.DeviceID, "name": c.DeviceName,
				"lanReceived": received, "lanBatches": desk.sends.deliveries(), "unsent": drafts, "sendWait": wait, "sendPreparations": preparations, "displayBatches": displayBatches, "sendGroup": c.GroupGeneration,
				"sendNotices": c.SendNotices(), "taskbarScope": c.TaskbarScope, "taskbarColor": c.TaskbarColor,
				"theme": c.Theme, "accent": c.Accent, "dropPosition": c.DropPosition,
				"phoneGroup": c.GroupGeneration, "phonePull": desk.phone.status(), "pullSource": c.DefaultPullID,
				"server": c.ServerURL, "serverInvalid": c.ServerURL != "" && !config.ValidServerURL(c.ServerURL),
				"disconnect": c.Disconnect, "online": c.NetworkConfig().ServerURL != "" && online(),
				"serverMs": serverMS, "serverUnreachable": unreachable,
				"dir": dir, "configPath": store.Path(), "historyWarning": historyWarning, "tasks": tasks, "page": desk.takePage(), "version": version,
				"filesKey": c.FilesKey, "clipboardKey": c.ClipboardKey, "pullKey": c.PullKey, "hotkeysGlobal": c.HotkeysGlobal, "dragKey": c.QuickSendHotkey, "dragEnabled": c.HotkeyEnabled,
				"lanOnly": c.SendLANOnly, "autoCopy": !c.DisableClipboardWrite, "atomic": c.BatchMode == config.BatchModeAtomic, "bitmap": c.SingleImageMode == config.SingleImageBitmap,
				"lanPort": c.LANPort, "cacheDays": c.CacheRetentionDays, "cacheMB": c.CacheMaxMB, "relayThreads": c.RelayMaxThreads,
			}, nil
		case "history":
			entries, v := h.snapshot()
			return objectMap{"list": entries, "version": v}, nil
		case "copyHistoryText", "removeHistoryText":
			return nil, h.textAction(q.ID, q.Action == "removeHistoryText", &desk.phone)
		case "dismissReceived":
			if desk.received != nil && len(q.ID) == 12 && len(q.Value) == 32 {
				cards := desk.received.ReceiveCards()
				for i, card := range cards {
					if card.Key == q.ID && card.Revision == q.Value {
						return nil, desk.received.DismissReceiveCards(cards[i:i+1], true)
					}
				}
			}
			return nil, errors.New("局域网接收记录已变化，请刷新后重试")
		case "review":
			return h.review(desk.received)
		case "clear":
			return nil, h.clearReviewed(q.Token, desk.received)
		case "clean":
			return desk.cache.PruneStaging(0, 0, time.Now())
		case "resolve":
			return nil, transfer.ResolveFailure(q.ID, q.Value, q.State)
		case "control":
			if q.State == transfer.Running || q.State == transfer.Paused || q.State == transfer.Cancelled {
				return nil, transfer.Apply(q.IDs, q.State, q.Whole)
			}
		case "cancelPhone":
			if q.Version > 0 {
				desk.phone.stop(q.Version)
			}
		case "refresh":
			// Already dispatched on a worker. Reply after discovery so the toast
			// describes this probe's visible roster, not the previous snapshot.
			refresh()
			current := store.Get()
			if !sameLANGroup(c, current) || c.ServerURL != current.ServerURL || c.Disconnect != current.Disconnect {
				return nil, errSendChanged
			}
			rows := roster(current).visible
			live := 0
			for _, peer := range rows {
				if peer.Online || peer.LANFound && !peer.LANChecking {
					live++
				}
			}
			return objectMap{"visible": len(rows), "online": live}, nil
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
		case "pair", "pairInfo":
			uri := pair()
			b, err := qr.EncodePNG(uri, 320)
			if q.Action == "pairInfo" {
				if uint64(q.Version) != c.GroupGeneration || !sameLANGroup(c, store.Network()) {
					return nil, errSendChanged
				}
				return objectMap{"uri": uri, "png": base64.StdEncoding.EncodeToString(b)}, err
			}
			return base64.StdEncoding.EncodeToString(b), err
		case "pairURI":
			return pair(), nil
		case "token":
			if q.State == "connection" && !currentDesktopConnection(c, q) {
				return nil, errDesktopConnectionChanged
			}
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
			return nil, h.pruneAfterSave(store, desk.cache)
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
		case "hide":
			if !c.Hidden(q.ID) && (!q.Flag || roster(c).numbers[q.ID] == 0) {
				return nil, errSendChanged
			}
			return nil, setDesktopPreference(store, q)
		case "port", "threads", "dragSettings", "toggle", "appearance", "taskbarSettings", "sendNoticeSettings":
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
		case "addDevice", "restoreDevice":
			return nil, roster(c).add(store, q)
		case "removeDevice":
			return nil, removeDesktopPeer(store, c, roster(c).visible, q)
		case "findRemoved", "repairDevice":
			return repairDesktopPeer(ctx, store, q, discoverForRepair)
		case "defaultPull":
			return nil, desk.phone.setSource(store, sources, q)
		case "default":
			if q.ID != "" && roster(c).numbers[q.ID] == 0 {
				return nil, errors.New("请选择可见的其他设备")
			}
			return nil, updateDesktopPeer(store, q, func(v *config.Config) { v.DefaultTargetID = q.ID })
		case "device":
			if err := validateDeviceEdit(c, q); err != nil {
				return nil, err
			}
			if q.Address != "" {
				ap, err := netip.ParseAddrPort(q.Address)
				if err != nil || ap.Port() == 0 {
					return nil, errors.New("请填写 IP 和端口，例如 10.0.0.2:18443")
				}
			}
			var peer protocol.DeviceInfo
			for _, p := range roster(c).visible {
				if p.DeviceID == q.ID {
					peer = p
					break
				}
			}
			if peer.DeviceID == "" {
				return nil, errSendChanged
			}
			if pin := c.Routes[q.ID].Fingerprint; pin != "" && peer.LANCertFP != "" && !strings.EqualFold(pin, peer.LANCertFP) {
				return nil, errors.New("设备证书已变化，请重新核实设备")
			}
			var stale error
			e := updateDesktopPeer(store, q, func(v *config.Config) {
				if stale = validateDeviceEdit(*v, q); stale != nil {
					return
				}
				if v.Aliases == nil {
					v.Aliases = map[string]string{}
				}
				if v.Pinned == nil {
					v.Pinned = map[string]bool{}
				}
				id := q.ID
				if q.State == "sync" {
					v.SetRoute(id, q.Mask, q.Address)
				} else if v.Routes == nil {
					v.Routes = make(map[string]config.Route)
				}
				r := v.Routes[id]
				r.Address = q.Address
				if v.Aliases[id] == "" {
					r.Name = peer.DisplayName()
				}
				if peer.LANCertFP != "" && r.Fingerprint == "" {
					r.Fingerprint = peer.LANCertFP
				}
				v.Routes[id] = r
				v.Aliases[id] = strings.TrimSpace(q.Alias)
				v.Pinned[id] = q.Flag
			})
			if stale != nil {
				return nil, stale
			}
			if e == nil && q.State == "sync" {
				go func(target protocol.DeviceInfo) {
					current := store.Network()
					if !currentPeerChoice(current, c.GroupGeneration, q.PeerVersion, q.ID) || current.Token != c.Token {
						return
					}
					if outSender != nil {
						syncCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
						outSender.SyncLANRoutes(syncCtx, routePeers(current, []protocol.DeviceInfo{target}))
						cancel()
					}
					_ = store.SyncRoutesFor(ctx, current)
				}(peer)
			}
			return nil, e
		case "settings":
			// Older clients saved both panels in one request. A network-only
			// change must still work when a removable receive drive is absent.
			local := q.State == "local" || q.State == ""
			directory, rename := local || q.State == "directory", local || q.State == "rename"
			network := q.State == "connection" || q.State == "network" || q.State == ""
			if !directory && !rename && !network {
				return nil, errors.New("未知的设置页")
			}
			q.Token = strings.TrimSpace(q.Token)
			q.Alias = strings.TrimSpace(q.Alias)
			if network && q.Value != "" && !config.ValidServerURL(q.Value) {
				return nil, errors.New("请输入有效的 HTTP 或 HTTPS 地址，可含路径和 1–65535 端口，不能含用户信息、空格、查询或片段")
			}
			if q.State == "rename" && q.Alias == "" {
				return nil, errors.New("请填写本机名称")
			}
			if directory {
				if !filepath.IsAbs(q.Address) {
					return nil, errors.New("请选择完整保存路径")
				}
				q.Address = filepath.Clean(q.Address)
				if err := prepareReceiveDir(cache, q.Address, true); err != nil {
					return nil, err
				}
			}
			var stale bool
			saved, e := store.Update(func(v *config.Config) {
				if network {
					if q.State == "connection" {
						if !currentDesktopConnection(*v, q) {
							stale = true
							return
						}
					} else {
						v.Disconnect = q.Flag
					}
					v.ServerURL = q.Value
					if q.Token != "" {
						v.Token = q.Token
					}
				}
				if directory {
					v.ReceiveDir = q.Address
				}
				if rename && q.Alias != "" {
					v.DeviceName = q.Alias
				}
			})
			if stale {
				return nil, errDesktopConnectionChanged
			}
			if q.State == "connection" && e == nil {
				return objectMap{"address": saved.ServerURL, "version": saved.GroupGeneration}, nil
			}
			return nil, e
		}
		return nil, nil
	}
}
