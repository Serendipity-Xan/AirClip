package main

import (
	"crypto/rand"
	"errors"
	"strings"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

// Config.Normalize only validates the binding on Windows. Recompute it on a
// copy, never by signing an old selection into the current group.
func validateMacPullSource(c *config.Config) {
	id := c.DefaultPullID
	// A changed route pin is a visible mismatch, not permission to forget
	// the saved identity. Check the route separately in pullSourceLocked.
	check := *c
	check.Routes = nil
	check.SetPullSource(id, c.PullFingerprint)
	if !otherDevice(c, id) || c.MacRemovedDeviceIDs[id] || strings.TrimSpace(c.PullFingerprint) == "" ||
		check.DefaultPullID != id || check.PullBinding != c.PullBinding {
		c.SetPullSource("", "")
	}
}

// Only the random key crosses the bridge. A row that disappears, becomes
// ineligible or changes identity loses its key, even if it later returns.
type pullIdentity struct {
	binding, fingerprint, platform, address, server string
	channels                                        int
	lanOnly                                         bool
	generation, session, epoch                      uint64
}

type pullChoice struct {
	identity pullIdentity
	key      string
}

func newPullChoice(identity pullIdentity) pullChoice {
	return pullChoice{identity: identity, key: rand.Text()}
}

type pullSource struct {
	phone              protocol.DeviceInfo
	identity           pullIdentity
	available, changed bool
}

func (a *engine) selectedPhoneLocked(c config.Config, id, key string, useDefault bool) (protocol.DeviceInfo, bool) {
	choice := a.pullChoices[id]
	if key == "" || choice.key != key {
		return protocol.DeviceInfo{}, false
	}
	source := a.pullSourceLocked(c, id)
	if !source.available || source.identity != choice.identity || useDefault && c.DefaultPullID != id {
		return protocol.DeviceInfo{}, false
	}
	return source.phone, true
}

func (a *engine) setDefaultPullLocked(c config.Config, req command) error {
	stale := errors.New("拉取来源已变化，请刷新后重新选择")
	if req.Session != a.netState.session || a.netState.ctx != nil && a.netState.ctx.Err() != nil {
		return stale
	}
	validateMacPullSource(&c)
	if c.DefaultPullID != req.ExpectedPull || req.ID == req.ExpectedPull || req.ID == "" && req.PullKey != "" {
		return stale
	}
	if req.ID != "" {
		phone, ok := a.selectedPhoneLocked(c, req.ID, req.PullKey, false)
		if !ok {
			return stale
		}
		if strings.TrimSpace(phone.LANCertFP) == "" {
			return errors.New("来源设备未提供设备指纹，只能临时拉取")
		}
	}
	// Route sync also writes the store. Recheck the published choice and
	// previous preference on the exact config being committed.
	var saved bool
	updated, err := a.store.Update(func(next *config.Config) {
		current := *next
		validateMacPullSource(&current)
		if !current.SameRoutePeer(c, req.ID) || current.ReceiptEpoch != c.ReceiptEpoch ||
			current.DefaultPullID != req.ExpectedPull || current.PullBinding != c.PullBinding || current.PullFingerprint != c.PullFingerprint {
			return
		}
		var fp string
		if req.ID != "" {
			phone, ok := a.selectedPhoneLocked(current, req.ID, req.PullKey, false)
			if !ok {
				return
			}
			fp = phone.LANCertFP
		}
		next.SetPullSource(req.ID, fp)
		saved = true
	})
	if err != nil {
		return errors.New("无法保存默认拉取来源")
	}
	if !saved {
		return stale
	}
	a.publishDevices(updated)
	return nil
}
