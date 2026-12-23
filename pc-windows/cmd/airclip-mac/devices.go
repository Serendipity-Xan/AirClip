package main

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/qr"
)

const blockedRoute = "通道策略未启用局域网，请在设备通道设置中启用局域网直连"

// The UDP responder and outbound probes are independent of the HTTPS listener.
func (a *engine) startDiscovery(listenErr error, probe func()) {
	if listenErr != nil {
		a.notice("error", discoveryFailure(listenErr))
	}
	go probe()
}

func discoveryFailure(err error) string {
	const fallback = "，仍可主动探测设备"
	switch {
	case errors.Is(err, syscall.EADDRINUSE):
		return "局域网发现端口被占用，请检查其他实例" + fallback
	case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
		return "没有权限监听局域网发现端口，请检查系统网络权限" + fallback
	default:
		return "无法监听局域网发现端口" + fallback
	}
}

// Use the current listener for both the native QR panel and explicit copy.
func (a *engine) pairURI(c config.Config) (string, bool) {
	if c.Disconnect {
		c.ServerURL = ""
	}
	addr := ""
	if addrs := lan.LocalLANAddrs(a.server.Port()); len(addrs) > 0 {
		addr = addrs[0]
	}
	return qr.BuildPairURI(c, addr, a.server.CertFingerprint()) + "&platform=" + protocol.PlatformMacOS, addr != ""
}

type legacyDevice struct {
	ID, Name, Platform string
}

// Import preview.2's UserDefaults cache once on init. It carries no live
// routing information. Existing configuration wins over a stale cache.
func migrateLegacyDevices(c *config.Config, init command) {
	for _, d := range init.LegacyDevices {
		if !otherDevice(c, d.ID) || c.MacRemovedDeviceIDs[d.ID] {
			continue
		}
		if c.Routes[d.ID].Name == "" {
			rememberDevice(c, protocol.DeviceInfo{DeviceID: d.ID, Name: strings.TrimSpace(d.Name)})
		}
		if c.DefaultTargetID == "" && d.ID == init.LegacyTarget && !c.Hidden(d.ID) {
			c.DefaultTargetID = d.ID
		}
	}
}

func clearGroupDevices(c *config.Config) {
	c.Routes, c.Aliases, c.Pinned, c.HiddenDeviceIDs = nil, nil, nil, nil
	c.MacRemovedDeviceIDs = nil
	c.DefaultTargetID = ""
	c.SetPullSource("", "")
}

func otherDevice(c *config.Config, id string) bool {
	return id != "" && id != c.DeviceID && len(id) <= 160 && strings.TrimSpace(id) == id && strings.IndexFunc(id, unicode.IsControl) < 0
}

// Offline snapshots and legacy imports filter removed IDs before reaching
// here. A fresh LAN reply or online server entry can restore the name, but
// not a previous selection, alias or address.
func rememberDevice(c *config.Config, p protocol.DeviceInfo) {
	delete(c.MacRemovedDeviceIDs, p.DeviceID)
	if c.Routes == nil {
		c.Routes = make(map[string]config.Route)
	}
	r := c.Routes[p.DeviceID]
	r.Name = p.DisplayName()
	c.Routes[p.DeviceID] = r
}

func validLANPeer(c *config.Config, p protocol.DeviceInfo) bool {
	if !otherDevice(c, p.DeviceID) || strings.TrimSpace(p.LANCertFP) == "" {
		return false
	}
	r := c.Routes[p.DeviceID]
	return r.Address == "" || (r.Fingerprint != "" && strings.EqualFold(r.Fingerprint, p.LANCertFP))
}

// Called under peerMu with a snapshot of recent authenticated LAN replies.
func (a *engine) updatePeers(peers []protocol.DeviceInfo) {
	c := a.store.Get()
	a.discovered = make(map[string]protocol.DeviceInfo, len(peers))
	for _, p := range peers {
		if !validLANPeer(&c, p) {
			continue
		}
		p.LANOnly = true
		a.discovered[p.DeviceID] = p
	}
	// A discovery cycle with no name changes should perform no disk writes.
	for id, p := range a.discovered {
		if c.Routes[id].Name != p.DisplayName() {
			var err error
			c, err = a.store.Update(func(next *config.Config) {
				for _, peer := range a.discovered {
					rememberDevice(next, peer)
				}
			})
			if err != nil {
				a.notice("error", "无法保存设备列表，离线后可能无法显示")
			}
			break
		}
	}
	a.publishDevices(c)
	a.resolveWaitLocked()
}

func (a *engine) knownDevices(c *config.Config) map[string]protocol.DeviceInfo {
	known := maps.Clone(a.discovered)
	if known == nil {
		known = make(map[string]protocol.DeviceInfo)
	}
	for id, p := range a.netState.devices {
		if _, ok := known[id]; !ok {
			known[id] = p
		}
	}
	// Route sync can repopulate a policy without any live presence.
	add := func(id string) {
		if _, ok := known[id]; ok || c.MacRemovedDeviceIDs[id] || !otherDevice(c, id) {
			return
		}
		p := protocol.DeviceInfo{DeviceID: id, Name: c.Routes[id].Name}
		switch {
		case strings.HasPrefix(id, "and-"):
			p.Platform = "android"
		case strings.HasPrefix(id, "mac-"):
			p.Platform = protocol.PlatformMacOS
		case strings.HasPrefix(id, "win-"):
			p.Platform = protocol.PlatformWindows
		}
		known[id] = p
	}
	for id := range c.Routes {
		add(id)
	}
	for id := range c.Aliases {
		add(id)
	}
	for id, keep := range c.Pinned {
		if keep {
			add(id)
		}
	}
	for _, id := range c.HiddenDeviceIDs {
		add(id)
	}
	add(c.DefaultTargetID)
	add(c.DefaultPullID)
	return known
}

// The native client gets management rows, including hidden and offline IDs.
// The sender gets only visible, live destinations keyed by the exact same ID.
func (a *engine) publishDevices(c config.Config) {
	validateMacPullSource(&c)
	known := a.knownDevices(&c)
	choices := make(map[string]pullChoice)
	a.peers = make(map[string]protocol.DeviceInfo, len(a.discovered))
	rows := make([]event, 0, len(known))
	for _, id := range slices.Sorted(maps.Keys(known)) {
		p := known[id]
		_, online := a.discovered[id]
		online = online && !a.expiredLocked(id)
		hidden := c.Hidden(id)
		serverOnline := a.netState.devices[id].Online
		r := c.Routes[id]
		mask, reason := c.Allowed(id)&config.Local, ""
		direct := a.directAvailableLocked(c, id)
		storage := canStore(c, id)
		if mask == 0 && !hidden && !storage && !direct {
			reason = blockedRoute
		}
		source := a.pullSourceLocked(c, id)
		var key string
		if source.available {
			p.Platform = source.phone.Platform
			choice := a.pullChoices[id]
			if choice.key == "" || choice.identity != source.identity {
				choice = newPullChoice(source.identity)
			}
			choices[id], key = choice, choice.key
		}
		rows = append(rows, event{"id": id, "name": p.DisplayName(), "platform": p.Platform, "canPull": source.available,
			"pullKey": key, "pullChanged": source.changed, "lastSeen": a.observations.Seen[id],
			"canDefaultPull": source.available && strings.TrimSpace(source.phone.LANCertFP) != "",
			"mask":           mask, "canDirect": direct, "canStore": storage, "policyMask": c.Routes[id].Effective(), "blockedReason": reason,
			"lanOnline": online, "serverOnline": serverOnline, "pending": r.Pending(), "conflict": r.Conflict, "address": r.Address,
			"alias": c.Aliases[id], "online": online || serverOnline, "hidden": hidden, "keep": c.Pinned[id]})
		if online && !hidden {
			if alias := c.Aliases[id]; alias != "" {
				p.Name = alias // Local status and transfer labels only.
			}
			a.peers[id] = p
		}
	}
	a.observations.flush()
	a.pullChoices = choices
	_ = a.emit(event{"event": "devices", "devices": rows, "target": c.DefaultTargetID, "defaultPull": c.DefaultPullID})
	a.pruneInvitesLocked(c)
	if a.waiting != nil {
		a.refreshOfferLocked(a.waiting, c, false)
	}
}

func (a *engine) deviceCommand(req command) error {
	a.peerMu.Lock()
	defer a.peerMu.Unlock()
	c := a.store.Get()
	if req.GroupEpoch != a.groupEpoch {
		return errors.New("设备组已重新导入，请重新选择设备")
	}
	if req.Op == "defaultPull" {
		return a.setDefaultPullLocked(c, req)
	}
	id, text := req.ID, strings.TrimSpace(req.Text)
	if req.Op == "pairURI" || req.Op == "pairQR" {
		if req.Session != a.netState.session {
			return errors.New("连接已更改，请重新配对")
		}
		uri, _ := a.pairURI(c)
		reply := event{"event": req.Op, "id": req.ID, "session": req.Session, "groupEpoch": a.groupEpoch}
		if req.Op == "pairQR" {
			png, err := qr.EncodePNG(uri, 512)
			if err != nil {
				return errors.New("无法生成配对码")
			}
			reply["qr"] = png
		} else {
			reply["uri"] = uri
		}
		return a.emit(reply)
	}
	if req.Op == "alias" || req.Op == "rename" {
		if req.Session != a.netState.session {
			return errors.New("连接已更新，请重新编辑")
		}
		if req.Session != 0 {
			id = req.Target
		}
		if containsPairLink(text) {
			return errors.New("请勿将配对链接用作设备名称或备注")
		}
		if (req.Op == "rename" && text == "") || utf8.RuneCountInString(text) > 48 || strings.IndexFunc(req.Text, unicode.IsControl) >= 0 {
			return errors.New("本机名称不能为空，名称和备注限 48 个字符且不能含控制字符")
		}
	}
	if req.Op != "rename" && !(req.Op == "default" && id == "") {
		if _, ok := a.knownDevices(&c)[id]; !ok {
			return errors.New("设备记录已不存在，请刷新后重试")
		}
	}
	if c.Hidden(id) && req.Op != "restore" && req.Op != "rename" {
		return errors.New("请先恢复显示此设备")
	}
	// A stale offline row may have come online since Swift showed the prompt.
	if _, online := a.discovered[id]; req.Op == "remove" && (online && !a.expiredLocked(id) || a.netState.devices[id].Online) {
		return errors.New("设备已上线，请刷新后重试")
	}
	switch req.Op {
	case "rename", "alias", "pin", "unpin", "default", "hide", "restore", "remove":
	default:
		return errors.New("未知设备操作")
	}
	previousName := c.DeviceName
	c, err := a.store.Update(func(next *config.Config) {
		switch req.Op {
		case "rename":
			next.DeviceName = text
		case "alias":
			if text == "" {
				delete(next.Aliases, id)
			} else {
				if next.Aliases == nil {
					next.Aliases = make(map[string]string)
				}
				next.Aliases[id] = text
			}
		case "pin":
			if next.Pinned == nil {
				next.Pinned = make(map[string]bool)
			}
			next.Pinned[id] = true
		case "unpin":
			delete(next.Pinned, id)
		case "default":
			next.DefaultTargetID = id
		case "hide":
			if !next.Hidden(id) {
				next.HiddenDeviceIDs = append(next.HiddenDeviceIDs, id)
			}
			// Normalize only validates the pull binding on Windows.
			if next.DefaultPullID == id {
				next.SetPullSource("", "")
			}
		case "restore", "remove":
			next.HiddenDeviceIDs = slices.DeleteFunc(next.HiddenDeviceIDs, func(v string) bool { return v == id })
			if req.Op == "remove" {
				delete(next.Aliases, id)
				delete(next.Pinned, id)
				if next.MacRemovedDeviceIDs == nil {
					next.MacRemovedDeviceIDs = make(map[string]bool)
				}
				next.MacRemovedDeviceIDs[id] = true
				// Forget local metadata without widening a restricted route
				// or discarding unsynced policy edits and conflicts.
				r := next.Routes[id]
				r.Name, r.Address, r.Fingerprint = "", "", ""
				if r == (config.Route{}) {
					delete(next.Routes, id)
				} else {
					next.Routes[id] = r
				}
				if next.DefaultPullID == id {
					next.SetPullSource("", "")
				}
				if next.DefaultTargetID == id {
					next.DefaultTargetID = ""
				}
			}
		}
	})
	if err != nil {
		return errors.New("无法保存设备设置")
	}
	if req.Op == "rename" {
		if previousName != c.DeviceName && a.netState.cancel != nil {
			a.restartNetworkLocked(req)
			a.publishDevices(c)
		} else if req.Session != 0 {
			a.emitNetworkLocked(req)
		}
		a.wake()
		return nil
	}
	if req.Op == "remove" {
		// Forget locally. An authenticated new reply can rediscover the peer.
		delete(a.netState.devices, id)
		delete(a.discovered, id)
		delete(a.recent, id)
		a.observations.forget(id)
		a.discoveryEpoch++
		a.wake()
	}
	if req.Op == "hide" || req.Op == "remove" {
		delete(a.recovery, id)
		a.refreshHints = slices.DeleteFunc(a.refreshHints, func(p protocol.DeviceInfo) bool { return p.DeviceID == id })
		if a.checking != nil && a.checking.req.Target == id {
			a.cancelDropCheckLocked()
		}
		if a.waiting != nil && a.waiting.req.Target == id {
			a.cancelWaitLocked("")
		}
	}
	a.publishDevices(c)
	if req.Op == "alias" && req.Session != 0 {
		a.emitNetworkLocked(req)
	}
	a.resolveWaitLocked()
	return nil
}
