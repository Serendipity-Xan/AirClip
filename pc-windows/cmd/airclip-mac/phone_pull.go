package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/phoneclip"
	"airclip/pc-windows/internal/protocol"
)

type phoneRequest struct {
	id     string
	cancel context.CancelFunc
}

func (a *engine) cancelPhone(id string) {
	a.peerMu.Lock()
	defer a.peerMu.Unlock()
	if a.phonePull != nil && a.phonePull.id == id {
		a.phonePull.cancel()
		a.phonePull = nil
	}
}

// Resolve only the clicked ID, never a default, saved name or platform guessed
// from the ID. A discovered phone may also have a live relay registration.
func (a *engine) pullSourceLocked(c config.Config, id string) pullSource {
	var source pullSource
	if !otherDevice(&c, id) || c.Hidden(id) || c.MacRemovedDeviceIDs[id] || c.Token == "" {
		return source
	}
	local, found := a.discovered[id]
	found = found && !a.expiredLocked(id)
	if observation, ok := a.recent[id]; ok && observation.peer.LANOnly && c.Routes[id].Address != "" && time.Since(observation.platformSeen) >= presenceTTL {
		local.Platform = ""
	}
	remote := a.netState.devices[id]
	online := a.netState.connected && remote.Online
	saved := id == c.DefaultPullID
	route := c.Routes[id]
	if saved && route.Fingerprint != "" && !strings.EqualFold(route.Fingerprint, c.PullFingerprint) {
		source.changed = true
		return source
	}
	if !found && !online {
		return source
	}
	// Manual probes authenticate the pin and ID but supply no platform.
	if found && local.Platform == "" && online {
		local.Platform = remote.Platform
	}
	phone := remote
	if found {
		phone = local
	}
	platform := strings.ToLower(phone.Platform)
	android := platform == "android"
	if phone.DeviceID != id || !android && platform != protocol.PlatformWindows && platform != protocol.PlatformMacOS ||
		found && !validLANPeer(&c, local) || online && remote.DeviceID != id ||
		found && online && (!strings.EqualFold(local.Platform, remote.Platform) ||
			remote.LANCertFP != "" && !strings.EqualFold(local.LANCertFP, remote.LANCertFP)) {
		source.changed = saved
		return source
	}
	if route.Address != "" {
		if strings.TrimSpace(route.Fingerprint) == "" {
			source.changed = saved
			return source
		}
		if phone.LANCertFP == "" {
			phone.LANCertFP = route.Fingerprint
		}
		// ProbeLiveLAN adds the manual endpoint. Do not race it against
		// other addresses advertised by this peer.
		phone.LANAddrs = nil
	}
	allowed := c.Allowed(id)
	// A roster entry by itself is not evidence of desktop LAN presence.
	// Android retains B1's ability to probe pinned registration hints.
	hasLAN := route.Address != "" || found && len(phone.LANAddrs) != 0
	if android {
		hasLAN = route.Address != "" || found || len(phone.LANAddrs) != 0
	}
	lan := allowed&config.Local != 0 && strings.TrimSpace(phone.LANCertFP) != "" && hasLAN
	// Bind each published key to ONE transport. A failed pinned probe is
	// terminal, even if the same device also has an online registration.
	relay := !lan && android && online && allowed&config.Relay != 0 &&
		(remote.LANCertFP != "" || !found && route.Fingerprint == "")
	phone.LANOnly, phone.Online = !relay, online
	source.available = lan || relay
	source.phone = phone
	fp := phone.LANCertFP
	binding, pin := c.PullBinding, c.PullFingerprint
	c.SetPullSource(id, fp)
	source.changed = saved && (c.DefaultPullID != id || binding != c.PullBinding || pin == "" || !strings.EqualFold(pin, fp))
	source.available = source.available && !source.changed && c.DefaultPullID == id && route.Conflict == 0
	source.identity = pullIdentity{
		platform: platform, lanOnly: phone.LANOnly, address: route.Address,
		server: c.NetworkConfig().ServerURL, channels: allowed & (config.Local | config.Relay),
		binding: c.PullBinding, fingerprint: strings.ToLower(fp),
		generation: c.GroupGeneration, session: a.netState.session, epoch: a.groupEpoch,
	}
	return source
}

func (a *engine) pullPhone(req command) {
	a.peerMu.Lock()
	defer a.peerMu.Unlock()
	n := &a.netState
	if req.ID == "" || req.Session != n.session || req.GroupEpoch != a.groupEpoch || n.ctx == nil || n.ctx.Err() != nil {
		return
	}
	if a.phonePull != nil {
		a.phonePull.cancel()
		a.phonePull = nil
	}
	reply := event{"event": "phoneClipboard", "id": req.ID, "target": req.Target, "session": req.Session, "groupEpoch": req.GroupEpoch, "kind": "error"}
	auth := a.store.Network()
	phone, ok := a.selectedPhoneLocked(auth, req.Target, req.PullKey, req.UseDefault)
	if !ok {
		reply["message"] = "请选择在线且通道可用的来源设备，电脑需通过局域网连接。"
		_ = a.emit(reply)
		return
	}
	// PullLive owns the consent/header and idle deadlines. Also bound a
	// trickling response without shortening the phone's 40s lease.
	ctx, cancel := context.WithTimeout(n.ctx, 3*time.Minute)
	pending := &phoneRequest{id: req.ID, cancel: cancel}
	a.phonePull = pending
	a.workers.Go(func() {
		defer cancel()
		currentLocked := func() config.Config {
			c := a.store.Network()
			_, ok := a.selectedPhoneLocked(c, req.Target, req.PullKey, req.UseDefault)
			if ctx.Err() != nil || a.phonePull != pending || !ok || !c.SameRoutePeer(auth, req.Target) || c.ServerURL != auth.ServerURL {
				return config.Config{}
			}
			return c
		}
		currentConfig := func() config.Config {
			a.peerMu.Lock()
			defer a.peerMu.Unlock()
			return currentLocked()
		}
		check := func() error {
			if currentConfig().Token == "" {
				return errors.New("来源设备或通道已变化，请重新拉取。")
			}
			return nil
		}
		progress := func(state string) {
			message := pullProgressMessage(state)
			if message == "" {
				return
			}
			a.peerMu.Lock()
			defer a.peerMu.Unlock()
			if currentLocked().Token != "" {
				_ = a.emit(event{"event": "phoneProgress", "id": req.ID, "target": req.Target,
					"session": req.Session, "groupEpoch": req.GroupEpoch, "message": message})
			}
		}
		file := pullFile{dir: auth.ReceiveDir, private: filepath.Dir(a.store.Path())}
		defer file.cleanup()
		result, err := phoneclip.PullLive(ctx, currentConfig, auth, phone, phoneclip.LiveOptions{
			RelayOnly: !phone.LANOnly, BeforeRead: check, Waiting: check,
			ProgressState: progress, Stage: file.stage,
		})
		a.peerMu.Lock()
		defer a.peerMu.Unlock()
		if a.phonePull != pending {
			return
		}
		a.phonePull = nil
		if n.session != req.Session || req.GroupEpoch != a.groupEpoch {
			return
		}
		a.store.GroupLock.RLock()
		defer a.store.GroupLock.RUnlock()
		current := a.store.Network()
		peer, live := a.selectedPhoneLocked(current, req.Target, req.PullKey, req.UseDefault)
		switch {
		case errors.Is(ctx.Err(), context.Canceled):
			return
		case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
			reply["message"] = "拉取超时，请检查来源设备并重新拉取。"
		case err != nil:
			reply["message"] = pullFailure(err)
		case !live || !result.Valid(current) || (result.Via == config.Local) != peer.LANOnly || !strings.EqualFold(peer.LANCertFP, phone.LANCertFP):
			reply["message"] = "来源设备或通道已变化，请重新拉取。"
		case result.Kind == "files":
			path, err := file.publish(ctx, current.ReceiveDir)
			if err != nil {
				reply["message"] = err.Error()
			} else {
				reply["kind"], reply["paths"] = "files", []string{path}
			}
		case result.Kind == "queued":
			reply["kind"] = "queued"
			reply["message"] = "已请求来源设备回传，请查看传输和收件记录。"
		default:
			// Base64 keeps the JSON line bounded even for Unicode/control-heavy
			// text. Only AppKit receives this event, never the transfer journal.
			reply["kind"], reply["body"] = result.Kind, result.Body
		}
		file.cleanup() // No staging name remains when the native side receives the path.
		_ = a.emit(reply)
	})
}

// Only verified 102 states are prompts. A successful request write alone
// ("sent") is not evidence of a prompt, including on legacy relays.
func pullProgressMessage(state string) string {
	switch state {
	case "locked":
		return "请先解锁手机，再确认拉取"
	case "open":
		return "请打开手机 AirClip 确认"
	case "confirm":
		return "请在手机弹窗中确认拉取"
	case "pending":
		return "请在手机上确认拉取"
	}
	return ""
}
