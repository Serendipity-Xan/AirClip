package main

import (
	"context"
	"strings"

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
func (a *engine) phoneLocked(c config.Config, id string) (protocol.DeviceInfo, bool) {
	if !otherDevice(&c, id) || c.Hidden(id) || c.Token == "" || c.Routes[id].Conflict != 0 {
		return protocol.DeviceInfo{}, false
	}
	local, found := a.discovered[id]
	found = found && !a.expiredLocked(id)
	remote := a.netState.devices[id]
	online := a.netState.connected && remote.Online
	android := func(p protocol.DeviceInfo) bool {
		return p.DeviceID == id && strings.EqualFold(p.Platform, "android")
	}
	// Manual probes authenticate the pin and ID but supply no platform.
	// Only a live registration for this ID can fill that missing field.
	if found && local.Platform == "" && online && android(remote) {
		local.Platform = remote.Platform
	}
	if (found && !android(local)) || (online && !android(remote)) {
		return protocol.DeviceInfo{}, false
	}
	allowed := c.Allowed(id)
	relay := online && allowed&config.Relay != 0
	if found && allowed&config.Local != 0 {
		local.LANOnly = !relay
		return local, true
	}
	if online && allowed&config.Local != 0 && (c.Routes[id].Address != "" || (len(remote.LANAddrs) > 0 && remote.LANCertFP != "")) {
		remote.LANOnly = !relay
		return remote, true
	}
	return remote, relay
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
	phone, ok := a.phoneLocked(auth, req.Target)
	if !ok {
		reply["message"] = "请选择在线且通道可用的 Android 手机，并保持手机 AirClip 在前台。"
		_ = a.emit(reply)
		return
	}
	ctx, cancel := context.WithCancel(n.ctx)
	pending := &phoneRequest{id: req.ID, cancel: cancel}
	a.phonePull = pending
	a.workers.Go(func() {
		defer cancel()
		result, err := phoneclip.Pull(ctx, a.store.Network, auth, phone)
		a.peerMu.Lock()
		defer a.peerMu.Unlock()
		if a.phonePull != pending {
			return
		}
		a.phonePull = nil
		if ctx.Err() != nil || n.session != req.Session || req.GroupEpoch != a.groupEpoch {
			return
		}
		a.store.GroupLock.RLock()
		defer a.store.GroupLock.RUnlock()
		current := a.store.Network()
		peer, live := a.phoneLocked(current, req.Target)
		switch {
		case err == context.DeadlineExceeded:
			reply["message"] = "拉取超时，请保持手机 AirClip 在前台后重试。"
		case err != nil:
			reply["message"] = err.Error()
		case !live || !result.Valid(current) || (result.Via == config.Relay && peer.LANOnly) ||
			(result.Via == config.Local && !strings.EqualFold(peer.LANCertFP, phone.LANCertFP)):
			reply["message"] = "手机或通道已变化，请重新拉取。"
		default:
			// Base64 keeps the JSON line bounded even for Unicode/control-heavy
			// text. Only AppKit receives this event, never the transfer journal.
			reply["kind"], reply["body"] = result.Kind, result.Body
		}
		_ = a.emit(reply)
	})
}
