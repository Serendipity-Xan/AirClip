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
	store.OnChange(desk.phone.changed)
	var outgoing outbox
	return func(q command) (any, error) {
		if q.Action == "pullPhone" {
			return desk.phone.start(ctx, store, peers, q)
		}
		c := store.Get()
		dir := receiveDir(root, c)
		switch q.Action {
		case "snapshot":
			rows := desktopDevices(c, peers())
			h.Lock()
			version := h.version
			h.Unlock()
			return objectMap{
				"devices": rows, "target": c.DefaultTargetID, "id": c.DeviceID, "name": c.DeviceName,
				"sendWait": desk.sends.waiting(), "sendGroup": c.GroupGeneration,
				"theme": c.Theme, "accent": c.Accent,
				"phoneGroup": c.GroupGeneration, "phonePull": desk.phone.status(),
				"server": c.ServerURL, "disconnect": c.Disconnect, "online": !c.Disconnect && c.ServerURL != "" && online(),
				"dir": dir, "configPath": store.Path(), "tasks": transfer.Snapshot(), "page": desk.takePage(), "version": version,
				"filesKey": c.FilesKey, "clipboardKey": c.ClipboardKey, "dragKey": c.QuickSendHotkey, "dragEnabled": c.HotkeyEnabled,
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
				transfer.Apply(q.IDs, q.State, q.Whole)
			}
		case "cancelPhone":
			if q.Version > 0 {
				desk.phone.stop(q.Version)
			}
		case "refresh":
			go refresh()
		case "sendChoice":
			return nil, desk.sends.decide(q.ID, q.Flag)
		case "drop", "push":
			auth := store.Network()
			if q.Version < 0 || uint64(q.Version) != auth.GroupGeneration || q.Value != auth.ServerURL {
				return nil, errSendChanged
			}
			if q.Action == "push" {
				go push(auth, q.ID)
			} else {
				if err := checkClipboardFiles(q.Files); err != nil {
					return nil, err
				}
				go send(auth, q.ID, q.Files)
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
		case "dropzone":
			dropzone()
		case "limits":
			if err := setDesktopPreference(store, q); err != nil {
				return nil, err
			}
			limits := store.Get()
			if _, err := desk.cache.PruneStaging(limits.CacheRetentionDays, limits.CacheMaxMB, time.Now()); err != nil {
				return nil, errors.New("设置已保存，临时缓存未能全部清理，请检查目录权限")
			}
		case "keys", "toggle", "hide", "appearance":
			return nil, setDesktopPreference(store, q)
		case "system":
			return desktopSystemSettings()
		case "vps", "pending", "revoke":
			return desktopRelayAction(ctx, store, &outgoing, outSender, q)
		case "quit":
			go shutdown()
		case "open":
			return nil, openReceiveDir(cache, dir)
		case "default":
			if q.ID == c.DeviceID || c.Hidden(q.ID) {
				return nil, errors.New("请选择可见的其他设备")
			}
			_, e := store.Update(func(v *config.Config) { v.DefaultTargetID = q.ID })
			return nil, e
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
			_, e := store.Update(func(v *config.Config) {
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
