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
func (a *engine) pullSourceLocked(c config.Config, id string) pullSource {
	var source pullSource
	if !otherDevice(&c, id) || c.Hidden(id) || c.MacRemovedDeviceIDs[id] || c.Token == "" {
		return source
	}
	local, found := a.discovered[id]
	found = found && !a.expiredLocked(id)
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
	android := func(p protocol.DeviceInfo) bool {
		return p.DeviceID == id && strings.EqualFold(p.Platform, "android")
	}
	// Manual probes authenticate the pin and ID but supply no platform.
	if found && local.Platform == "" && online && android(remote) {
		local.Platform = remote.Platform
	}
	if found && !android(local) || online && !android(remote) ||
		found && online && remote.LANCertFP != "" && !strings.EqualFold(local.LANCertFP, remote.LANCertFP) {
		source.changed = saved
		return source
	}
	allowed := c.Allowed(id)
	// A pinless registration must not inherit the identity of a pinned LAN
	// peer. It can still serve an explicit relay-only choice on its own.
	relay := online && allowed&config.Relay != 0 && (remote.LANCertFP != "" || !found && route.Fingerprint == "")
	lan := allowed&config.Local != 0 && (found || route.Address != "" || len(remote.LANAddrs) > 0 && remote.LANCertFP != "")
	source.available = lan || relay
	phone := remote
	if found {
		phone = local
	} else if phone.LANCertFP == "" && lan && route.Address != "" {
		// This is a pinned manual LAN probe, never an unpinned relay read.
		phone.LANCertFP = route.Fingerprint
	}
	phone.LANOnly = !relay
	source.phone = phone
	fp := phone.LANCertFP
	binding, pin := c.PullBinding, c.PullFingerprint
	c.SetPullSource(id, fp)
	source.changed = saved && (c.DefaultPullID != id || binding != c.PullBinding || pin == "" || !strings.EqualFold(pin, fp))
	source.available = source.available && !source.changed && c.DefaultPullID == id && route.Conflict == 0
	source.identity = pullIdentity{binding: c.PullBinding, fingerprint: strings.ToLower(fp), generation: c.GroupGeneration, session: a.netState.session, epoch: a.groupEpoch}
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
		reply["message"] = "请选择在线且通道可用的 Android 手机，并保持手机 AirClip 在前台。"
		_ = a.emit(reply)
		return
	}
	ctx, cancel := context.WithCancel(n.ctx)
	pending := &phoneRequest{id: req.ID, cancel: cancel}
	a.phonePull = pending
	a.workers.Go(func() {
		defer cancel()
		// Pull checks this snapshot again between a LAN probe and the
		// actual read. Never let a stale choice proceed to the relay.
		currentConfig := func() config.Config {
			a.peerMu.Lock()
			defer a.peerMu.Unlock()
			c := a.store.Network()
			peer, ok := a.selectedPhoneLocked(c, req.Target, req.PullKey, req.UseDefault)
			if a.phonePull != pending || !ok || !phone.LANOnly && peer.LANOnly {
				return config.Config{}
			}
			return c
		}
		result, err := phoneclip.Pull(ctx, currentConfig, auth, phone)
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
		peer, live := a.selectedPhoneLocked(current, req.Target, req.PullKey, req.UseDefault)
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
