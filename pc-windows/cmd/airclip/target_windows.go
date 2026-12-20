package main

import (
	"fmt"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/relay"
	"airclip/pc-windows/internal/sender"
)

func rosterPeers(c config.Config, st relay.Status, local []protocol.DeviceInfo) []protocol.DeviceInfo {
	st = st.ForDeviceGroup(c)
	rows := peerList(c, st.Devices, local, true)
	for i := range rows {
		rows[i].Online = rows[i].Online && st.Connected
		rows[i].PublicKnown = rows[i].PublicKnown && st.Connected
	}
	return rows
}

// Online describes relay presence only. Keep signed UDP addresses and certificate
// together instead of mixing fresh endpoints with old registration data.
func peerList(cfg config.Config, remote, local []protocol.DeviceInfo, includeHidden bool) []protocol.DeviceInfo {
	byID := make(map[string]protocol.DeviceInfo, len(remote)+len(local))
	duplicates := make(map[string]bool)
	for _, d := range remote {
		if _, found := byID[d.DeviceID]; found {
			duplicates[d.DeviceID] = true
		}
		byID[d.DeviceID] = d
	}
	for id := range duplicates {
		delete(byID, id)
	}
	for _, d := range local {
		prev := byID[d.DeviceID]
		if d.Name == "" || d.Name == d.DeviceID {
			d.Name = prev.Name
		}
		if d.Platform == "" {
			d.Platform = prev.Platform
		}
		d.Online = prev.Online
		d.PublicKnown = prev.PublicKnown
		d.LANFound = true
		d.LANOnly = !prev.Online
		byID[d.DeviceID] = d
	}
	for id, r := range cfg.Routes {
		if _, exists := byID[id]; !exists && r.Name != "" {
			byID[id] = protocol.DeviceInfo{DeviceID: id, Name: r.Name, LANCertFP: r.Fingerprint}
		}
	}
	out := make([]protocol.DeviceInfo, 0, len(byID))
	for _, d := range byID {
		if !validDesktopID(cfg, d.DeviceID) || cfg.WindowsRemoved(d.DeviceID) {
			continue
		}
		if includeHidden || (!cfg.Hidden(d.DeviceID) && (d.Online || d.LANFound || cfg.WindowsListed(d.DeviceID))) {
			if alias := cfg.Aliases[d.DeviceID]; !includeHidden && alias != "" {
				d.Name = alias
			}
			out = append(out, d)
		}
	}
	return sender.RemoteDevices(out, cfg.DeviceID)
}

// A configured virtual LAN endpoint may never be found by a UDP broadcast.
func routePeers(cfg config.Config, discovered []protocol.DeviceInfo) []protocol.DeviceInfo {
	seen := map[string]bool{}
	out := append([]protocol.DeviceInfo(nil), discovered...)
	for _, peer := range discovered {
		seen[peer.DeviceID] = true
	}
	for id, r := range cfg.Routes {
		if !seen[id] && r.Address != "" && r.Fingerprint != "" && !cfg.Hidden(id) && !cfg.WindowsRemoved(id) {
			out = append(out, protocol.DeviceInfo{DeviceID: id, LANCertFP: r.Fingerprint, LANAddrs: []string{r.Address}})
		}
	}
	return out
}
func serverAllowed(cfg config.Config, preferredID string) bool {
	if preferredID == "" {
		preferredID = cfg.DefaultTargetID
	}
	return cfg.Allowed(preferredID)&(config.Direct|config.Relay) != 0
}

func chooseTarget(cfg config.Config, remote, local []protocol.DeviceInfo, preferredID string) (protocol.DeviceInfo, bool) {
	if preferredID == "" {
		preferredID = cfg.DefaultTargetID
	}
	d, ok := sender.ResolveTarget(peerList(cfg, remote, local, false), cfg.DeviceID, preferredID)
	if !ok || (!d.Online && !d.LANFound && cfg.Routes[d.DeviceID].Address == "" && cfg.Allowed(d.DeviceID) == config.Local && len(d.LANAddrs) == 0) {
		return protocol.DeviceInfo{}, false
	}
	d.LANOnly = (d.LANOnly && cfg.Routes[d.DeviceID].Effective() == 0) || cfg.Allowed(d.DeviceID) == config.Local
	return d, true
}

func targetHint(cfg config.Config, preferredID string) string {
	if preferredID == "" {
		preferredID = cfg.DefaultTargetID
	}
	if preferredID != "" {
		return "未发现指定设备 " + protocol.IDHint(preferredID) + "，请核对手机本机 ID，或在托盘「默认发送目标」中重新选择。"
	}
	return "未发现可自动选择的设备。请打开手机 AirClip 首页，多台设备均离线时请在托盘指定目标。"
}

func trayStatus(cfg config.Config, st relay.Status, peers []protocol.DeviceInfo) (bool, string) {
	if cfg.Token == "" {
		return false, "AirClip · 未配置"
	}
	n := 0
	for _, d := range peers {
		if d.Online || d.LANFound {
			n++
		}
	}
	state := "公网重连中"
	if cfg.ServerURL == "" {
		state = "纯局域网"
	} else if st.Connected {
		state = "公网已连接"
	}
	if cfg.SendLANOnly && cfg.ServerURL != "" {
		state += " · 默认仅局域网"
	}
	return st.Connected || cfg.ServerURL == "" || n > 0, fmt.Sprintf("AirClip · %s · 发现 %d 台其他设备", state, n)
}
