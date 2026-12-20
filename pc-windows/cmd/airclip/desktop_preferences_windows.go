package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"airclip/pc-windows/internal/autostart"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/qr"
	"airclip/pc-windows/internal/sender"
	"airclip/pc-windows/internal/sendto"
)

// Include preferences saved before the device was last seen. In particular,
// restoring a hidden device must not require it to be online.
func desktopPeers(c config.Config, peers []protocol.DeviceInfo) []protocol.DeviceInfo {
	filtered := make([]protocol.DeviceInfo, 0, len(peers))
	seen := make(map[string]bool, len(peers))
	for _, p := range peers {
		if !validDesktopID(c, p.DeviceID) || c.WindowsRemoved(p.DeviceID) || seen[p.DeviceID] {
			continue
		}
		filtered = append(filtered, p)
		seen[p.DeviceID] = true
	}
	peers = filtered
	var missing []string
	remember := func(id string) {
		if validDesktopID(c, id) && !seen[id] && !c.WindowsRemoved(id) && (c.Hidden(id) || c.WindowsListed(id)) {
			missing = append(missing, id)
			seen[id] = true
		}
	}
	for _, id := range c.HiddenDeviceIDs {
		remember(id)
	}
	for id := range c.Routes {
		remember(id)
	}
	for id, pinned := range c.Pinned {
		if pinned {
			remember(id)
		}
	}
	for id := range c.WindowsPeers {
		remember(id)
	}
	for id := range c.Aliases {
		remember(id)
	}
	remember(c.DefaultTargetID)
	remember(c.DefaultPullID)
	slices.Sort(missing)
	for _, id := range missing {
		p := c.WindowsPeers[id]
		name := c.Routes[id].Name
		if name == "" {
			name = p.Name
		}
		peers = append(peers, protocol.DeviceInfo{DeviceID: id, Name: name, Platform: p.Platform})
	}
	return peers
}

// Bind the editor to the preference the user saw, including concurrent
// proposals with the same mask. A sync acknowledgement or a transient loss
// of connectivity doesn't change this revision.
func desktopRouteRevision(c config.Config, id string) string {
	r := c.Routes[id]
	data, _ := json.Marshal([]any{c.ServerURL, c.Disconnect, c.SendLANOnly, c.Aliases[id], c.Pinned[id],
		r.Address, r.Fingerprint, r.Effective(), r.A, r.B, r.Conflict, r.OtherA, r.OtherB})
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func validateDeviceEdit(c config.Config, q command) error {
	if q.Value != desktopRouteRevision(c, q.ID) {
		return errors.New("设备、服务器或通道设置已变化，请重新打开设备详情")
	}
	if q.State == "local" && q.Mask == 0 {
		return nil
	}
	if q.State != "sync" || q.Mask < 1 || q.Mask > 7 {
		return errors.New("请至少保留一个有效通道")
	}
	if q.Mask&(config.Direct|config.Relay) != 0 {
		if c.ServerURL == "" {
			return errors.New("请先在网络与传输中配置服务器，再开启 P2P 或公网中转")
		}
		if !config.ValidServerURL(c.ServerURL) {
			return errors.New("服务器地址无效，请先在网络与传输中修改")
		}
		if c.Disconnect {
			return errors.New("已完全断开服务器，请先在网络与传输中恢复连接")
		}
	}
	return nil
}

func desktopDevices(c config.Config, peers []protocol.DeviceInfo) []objectMap {
	rows := make([]objectMap, 0, len(peers))
	for _, p := range desktopPeers(c, peers) {
		id := p.DeviceID
		r := c.Routes[id]
		mask := r.Effective()
		if mask == 0 {
			mask = c.Allowed(id)
		}
		var lanMS any
		if p.LANFound && !p.LANChecking && p.LANDiscovery > 0 {
			lanMS = p.LANDiscovery.Milliseconds()
		}
		rows = append(rows, objectMap{
			"publicKnown": p.PublicKnown, "lanMs": lanMS, "lanChecking": p.LANChecking,
			"group": c.GroupGeneration, "peerVersion": c.WindowsPeerVersion(id),
			"id": id, "name": p.DisplayName(), "platform": p.Platform, "alias": c.Aliases[id], "keep": c.Pinned[id], "hidden": c.Hidden(id),
			"presence": desktopPresence(p, time.Now()), "online": p.Online, "lan": p.LANFound,
			"available": !c.Hidden(id), "routeRevision": desktopRouteRevision(c, id), "allowed": c.Allowed(id),
			"mask": mask, "address": r.Address, "pending": r.Pending(), "source": r.Source, "conflict": r.Conflict,
		})
	}
	return rows
}

func desktopSystemSettings() (objectMap, error) {
	auto, err := autostart.IsEnabled()
	if err != nil {
		return nil, fmt.Errorf("无法读取开机启动状态：%w", err)
	}
	sendTo, err := sendto.IsEnabled()
	if err != nil {
		return nil, fmt.Errorf("无法读取「发送到」状态：%w", err)
	}
	return objectMap{"autostart": auto, "sendTo": sendTo}, nil
}

var errDesktopConnectionChanged = errors.New("服务器或设备组已变化，请重新打开网络与传输")

func currentDesktopConnection(c config.Config, q command) bool {
	return q.Version >= 0 && uint64(q.Version) == c.GroupGeneration && q.Address == c.ServerURL
}

// Persist only the fields edited in this panel. Other settings can change
// independently through the tray while a desktop form is open.
func setDesktopPreference(store *config.Store, q command) error {
	var update func(*config.Config)
	switch q.Action {
	case "dragSettings":
		drag := strings.TrimSpace(q.Value)
		if drag != "" {
			spec, err := config.ParseHotkey(drag)
			if err != nil || !spec.IsDragTrigger() {
				return errors.New("请选择有效的鼠标拖拽组合")
			}
			drag = spec.Canonical()
		}
		if q.Flag && drag == "" {
			return errors.New("请设置拖拽浮窗快捷键")
		}
		update = func(c *config.Config) {
			c.HotkeyEnabled = q.Flag
			if drag != "" {
				c.QuickSendHotkey = drag
			}
		}
	case "keys":
		files, clip, drag, err := qr.ValidateKeys(strings.TrimSpace(q.Value), strings.TrimSpace(q.Alias), strings.TrimSpace(q.Address))
		if err != nil {
			return err
		}
		if q.Flag && drag == "" {
			return errors.New("请设置拖拽浮窗快捷键")
		}
		update = func(c *config.Config) {
			c.FilesKey, c.ClipboardKey, c.HotkeyEnabled = files, clip, q.Flag
			if drag != "" {
				c.QuickSendHotkey = drag
			}
		}
	case "toggle":
		switch q.ID {
		case "autostart":
			return autostart.SetEnabled(q.Flag)
		case "sendTo":
			return sendto.SetEnabled(q.Flag)
		case "disconnect":
			update = func(c *config.Config) { c.Disconnect = q.Flag }
		case "lanOnly":
			update = func(c *config.Config) { c.SendLANOnly = q.Flag }
		case "dragEnabled":
			update = func(c *config.Config) { c.HotkeyEnabled = q.Flag }
		case "autoCopy":
			update = func(c *config.Config) { c.DisableClipboardWrite = !q.Flag }
		case "atomic":
			update = func(c *config.Config) {
				c.BatchMode = config.BatchModeImmediate
				if q.Flag {
					c.BatchMode = config.BatchModeAtomic
				}
			}
		case "bitmap":
			update = func(c *config.Config) {
				c.SingleImageMode = config.SingleImageFile
				if q.Flag {
					c.SingleImageMode = config.SingleImageBitmap
				}
			}
		default:
			return errors.New("未知的设置项")
		}
	case "hide":
		if q.ID == "" || q.ID == store.Get().DeviceID {
			return errors.New("请选择其他设备")
		}
		update = func(c *config.Config) {
			if q.Flag && !c.Hidden(q.ID) {
				c.HiddenDeviceIDs = append(c.HiddenDeviceIDs, q.ID)
			} else if !q.Flag && c.Hidden(q.ID) {
				c.AddWindowsPeer(q.ID, c.Routes[q.ID].Name, "")
				c.HiddenDeviceIDs = slices.DeleteFunc(c.HiddenDeviceIDs, func(id string) bool { return id == q.ID })
			}
		}
	case "port":
		if q.Mask < 1 || q.Mask > 65535 {
			return errors.New("局域网端口范围为 1–65535")
		}
		update = func(c *config.Config) { c.LANPort = q.Mask }
	case "threads":
		if q.Mask < config.MinRelayMaxThreads || q.Mask > config.MaxRelayMaxThreads {
			return fmt.Errorf("中转线程数范围为 %d–%d", config.MinRelayMaxThreads, config.MaxRelayMaxThreads)
		}
		update = func(c *config.Config) { c.RelayMaxThreads = q.Mask }
	case "limits":
		var v struct{ LANPort, CacheDays, CacheMB, RelayThreads int }
		if json.Unmarshal([]byte(q.Value), &v) != nil {
			return errors.New("端口、缓存和线程数必须为整数")
		}
		switch {
		case q.State != "" && q.State != "storage":
			return errors.New("未知的存储设置")
		case q.State == "" && (v.LANPort < 1 || v.LANPort > 65535):
			return errors.New("局域网端口范围为 1–65535")
		case v.CacheDays < 1 || v.CacheDays > 365:
			return errors.New("缓存与传输记录保留期限为 1–365 天")
		case v.CacheMB < 64 || v.CacheMB > 102400:
			return errors.New("缓存容量范围为 64–102400 MiB")
		case q.State == "" && (v.RelayThreads < config.MinRelayMaxThreads || v.RelayThreads > config.MaxRelayMaxThreads):
			return fmt.Errorf("中转线程数范围为 %d–%d", config.MinRelayMaxThreads, config.MaxRelayMaxThreads)
		}
		update = func(c *config.Config) {
			c.CacheRetentionDays, c.CacheMaxMB = v.CacheDays, v.CacheMB
			if q.State == "" { // Legacy combined form.
				c.LANPort, c.RelayMaxThreads = v.LANPort, v.RelayThreads
			}
		}
	case "sendNoticeSettings":
		p, ok := config.ParseSendNoticeSettings(q.Value)
		if !ok {
			return errors.New("无效的发送通知设置")
		}
		update = func(c *config.Config) { c.SetSendNotices(p) }
	case "taskbarSettings":
		if !config.ValidTaskbarSettings(q.Value, q.State) {
			return errors.New("无效的任务栏统计范围或颜色")
		}
		update = func(c *config.Config) {
			c.TaskbarScope, c.TaskbarColor = q.Value, strings.ToUpper(q.State)
		}
	case "appearance":
		if (q.Value != "" || q.State == "") && q.Value != "system" && q.Value != "dark" && q.Value != "light" {
			return errors.New("无效的主题")
		}
		if q.State != "" && !config.ValidAccent(q.State) {
			return errors.New("无效的强调色")
		}
		update = func(c *config.Config) {
			if q.Value != "" {
				c.Theme = q.Value
			}
			if q.State != "" {
				c.Accent = q.State
			}
		}
	default:
		return errors.New("未知的设置操作")
	}
	if q.Action == "hide" {
		return updateDesktopPeer(store, q, update)
	}
	_, err := store.Update(update)
	return err
}

func desktopRelayAction(ctx context.Context, store *config.Store, outgoing *outbox, client *sender.Sender, q command) (any, error) {
	c := store.Network()
	if c.Disconnect || c.ServerURL == "" || c.Token == "" {
		return nil, errors.New("请先配置并启用服务器")
	}
	if q.Action == "pending" || q.Action == "revoke" {
		var revoke string
		if q.Action == "revoke" {
			revoke = strings.TrimSpace(q.Value)
			if revoke == "" || revoke == "." || revoke == ".." || strings.ContainsAny(revoke, `/\`) {
				return nil, errors.New("缺少有效的暂存文件编号")
			}
		}
		items, err := outgoing.load(ctx, store, revoke)
		if err != nil {
			return nil, err
		}
		rows := make([]objectMap, 0, len(items))
		for _, item := range items {
			rows = append(rows, objectMap{"id": item.ID, "name": item.Name, "expires": item.Expires, "inFlight": item.InFlight})
		}
		return rows, nil
	}
	if q.State == "bound" {
		if q.Version < 0 || uint64(q.Version) != c.GroupGeneration || q.ID != c.ServerURL {
			return nil, errDesktopConnectionChanged
		}
		// Never re-read credentials from a different group after the check.
		client = sender.New(func() config.Config { return c })
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var srv protocol.ServerConfigResponse
	var err error
	if q.Value == "" && q.Address == "" {
		srv, err = client.GetServerConfig(ctx)
	} else {
		mb, e := strconv.ParseInt(strings.TrimSpace(q.Value), 10, 64)
		if e != nil || mb < 50 || mb > math.MaxInt64/(1024*1024) {
			return nil, errors.New("VPS 暂存容量须为至少 50 MB 的有效整数")
		}
		hours, e := strconv.ParseInt(strings.TrimSpace(q.Address), 10, 64)
		if e != nil || hours < 1 || hours > math.MaxInt64/int64(time.Hour) {
			return nil, errors.New("VPS 暂存期限须为至少 1 小时的有效整数")
		}
		srv, err = client.UpdateServerConfig(ctx, mb, hours*3600)
		if err == nil && (srv.MaxOfflineMB != mb || srv.OfflineTTLSeconds != hours*3600) {
			return nil, errors.New("服务器未完整应用暂存设置，请检查服务器版本并重新读取")
		}
	}
	if err != nil {
		return nil, err
	}
	return objectMap{"mb": srv.MaxOfflineMB, "hours": float64(srv.OfflineTTLSeconds) / 3600}, nil
}
