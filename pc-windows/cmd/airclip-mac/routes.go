package main

import (
	"encoding/hex"
	"errors"
	"net/netip"
	"strings"

	"airclip/pc-windows/internal/config"
)

// Addresses and pins are local metadata, never server policy fields. An
// address-only edit must not initialize a policy or settle a conflict.
func (a *engine) editRouteLocked(req command) error {
	c, id := a.store.Get(), req.Target
	peer, known := a.knownDevices(&c)[id]
	if !known || !otherDevice(&c, id) || c.Hidden(id) {
		return errors.New("请重新选择可见的设备")
	}
	old := c.Routes[id]
	if req.Op == "address" && req.Address == nil {
		return errors.New("未指定局域网地址")
	}
	if req.Op != "address" {
		if req.Mask < 1 || req.Mask > 7 {
			return errors.New("请至少保留一个通道")
		}
		if c.ServerURL == "" && req.Mask&config.Local == 0 && req.Mask != old.Effective() {
			return errors.New("未配置服务器时，请至少保留局域网通道")
		}
		if req.Op == "resolve" && old.Conflict == 0 {
			return errors.New("冲突已更新，请刷新后重试")
		}
		if req.Op == "route" && old.Conflict != 0 {
			return errors.New("请先裁决通道冲突")
		}
	}
	address, pin := old.Address, old.Fingerprint
	if req.Address != nil {
		address = strings.TrimSpace(*req.Address)
		if address != "" {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || ap.Port() == 0 {
				return errors.New("请填写 IP 和非零端口，例如 10.0.0.2:18443")
			}
			address = ap.String()
			if pin == "" || old.Address == "" && peer.LANCertFP != "" {
				pin = peer.LANCertFP
			}
			if b, err := hex.DecodeString(pin); err != nil || len(b) != 32 {
				return errors.New("尚未获得设备指纹，请先让对方上线")
			}
			if peer.LANCertFP != "" && !strings.EqualFold(pin, peer.LANCertFP) {
				return errors.New("设备指纹已变化，请先核对设备并清除旧地址")
			}
		} else {
			pin = ""
		}
	}
	var stale bool
	_, err := a.store.Update(func(v *config.Config) {
		if v.Routes[id] != old {
			stale = true
			return
		}
		if req.Op != "address" {
			v.SetRoute(id, req.Mask, address)
		}
		if v.Routes == nil {
			v.Routes = make(map[string]config.Route)
		}
		r := v.Routes[id]
		r.Address, r.Fingerprint = address, pin
		if r.Name == "" {
			r.Name = peer.DisplayName()
		}
		v.Routes[id] = r
	})
	if err != nil {
		return errors.New("无法保存设备通道")
	}
	if stale {
		return errors.New("设备策略已变化，请刷新后重试")
	}
	if address != old.Address {
		delete(a.recovery, id)
		a.discoveryEpoch++
		if old.Address != "" {
			delete(a.recent, id)
			delete(a.discovered, id)
		}
		a.wake()
	}
	a.requestSyncLocked()
	return nil
}
