package main

import (
	"context"
	"errors"
	"strings"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

// Only presentation identity crosses the bridge. Picking never issues a read.
type pullChoice struct {
	RelayOnly            bool
	auth                 config.Config
	peer                 protocol.DeviceInfo // local only, recheck the pin when the WebView confirms
	ID, Platform, Server string
	Group, PeerVersion   uint64
	Mask                 int
	Disconnect           bool
}

func (choice *pullChoice) valid(now config.Config) bool {
	now = now.NetworkConfig()
	return now.SameRoutePeer(choice.auth, choice.ID) && now.ServerURL == choice.Server && now.Disconnect == choice.Disconnect && now.Allowed(choice.ID) == choice.Mask && now.Routes[choice.ID].Conflict == 0
}

// An online Android source may require separate relay consent after the LAN
// ping failed. It is safe to offer only before any read was attempted.
func (p *desktopPhonePull) offerPullRelay(ctx context.Context, ticket int64, store *config.Store, c config.Config, d protocol.DeviceInfo, peers func() []protocol.DeviceInfo) bool {
	if !strings.EqualFold(d.Platform, "android") || !d.Online || c.Allowed(d.DeviceID)&config.Relay == 0 || p.serverOnline == nil || !p.serverOnline() {
		return false
	}
	choice := &pullChoice{auth: c, peer: d, ID: d.DeviceID, Platform: d.Platform, Group: c.GroupGeneration, PeerVersion: c.WindowsPeerVersion(d.DeviceID), Server: c.ServerURL, Disconnect: c.Disconnect, Mask: c.Allowed(d.DeviceID), RelayOnly: true}
	now := store.Network()
	current, ok := explicitPhone(now, peers(), d.DeviceID)
	if !ok || current.LANOnly || !samePullPeer(current, d) || !choice.valid(now) {
		return false
	}
	p.endSelection(ctx, ticket, choice, "", false)
	return true
}

func (p *desktopPhonePull) sourceBlocked(c config.Config, d protocol.DeviceInfo) string {
	id := d.DeviceID
	if p.lan.conflicted(c, id) {
		return "来源设备证书冲突，请重新核实设备"
	}
	if c.Routes[id].Conflict != 0 {
		return "请先解决通道设置冲突"
	}
	if d.Platform == "" {
		return "平台未知，请重新探测"
	}
	switch strings.ToLower(d.Platform) {
	case "android":
		if c.Allowed(id)&config.Local == 0 && (c.Allowed(id)&config.Relay == 0 || !d.Online || d.LANOnly || p.serverOnline != nil && !p.serverOnline()) {
			return "请启用局域网直连或连接可用的在线中转"
		}
	case protocol.PlatformWindows, protocol.PlatformMacOS:
		if c.Allowed(id)&config.Local == 0 {
			return "电脑来源需启用局域网直连"
		}
	default:
		return "拉取能力未知，请重新探测"
	}
	if !pullPinMatches(c, d) {
		return "来源设备证书已变化，请重新核实设备"
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	k := p.unsupported[id]
	expires := k.until
	k.until = time.Time{}
	if time.Now().Before(expires) && k == pullKey(c, d) {
		return "当前版本不支持拉取，请升级来源设备"
	}
	return ""
}

func pullPinMatches(c config.Config, d protocol.DeviceInfo) bool {
	id, fp := d.DeviceID, d.LANCertFP
	if fp == "" {
		return true
	}
	pin := c.Routes[id].Fingerprint
	return (pin == "" || strings.EqualFold(pin, fp)) &&
		(id != c.DefaultPullID || c.PullFingerprint == "" || strings.EqualFold(c.PullFingerprint, fp))
}

// Discovery and pin verification share a single second. Never replace a
// manual address, follow another peer, or carry LAN permission over to relay.
func (p *desktopPhonePull) refreshSource(ctx context.Context, c config.Config, d protocol.DeviceInfo, until time.Time) (protocol.DeviceInfo, error) {
	id := d.DeviceID
	if c.Allowed(id)&config.Local == 0 || c.Routes[id].Address != "" || p.discover == nil || d.LANFound && len(d.LANAddrs) > 0 {
		return d, nil
	}
	// The shared scan may still be rechecking unrelated peers after the
	// selected UDP row arrived. Reserve time for its pinned HTTPS probe.
	probe, cancel := context.WithDeadline(ctx, until.Add(-320*time.Millisecond))
	defer cancel()
	foundPeers := p.discover(probe, c)
	if len(foundPeers) == 0 && p.lan != nil && ctx.Err() == nil {
		foundPeers = p.lan.snapshot()
	}
	seen := false
	for _, found := range foundPeers {
		if found.DeviceID != id {
			continue
		}
		if seen || found.LANCertFP == "" || !pullPinMatches(c, found) ||
			d.LANCertFP != "" && !strings.EqualFold(d.LANCertFP, found.LANCertFP) ||
			found.Platform != "" && !strings.EqualFold(d.Platform, found.Platform) {
			return d, errSendChanged
		}
		seen = true
		d.LANCertFP, d.LANAddrs, d.LANFound = found.LANCertFP, found.LANAddrs, true
	}
	if p.lan.conflicted(c, id) {
		return d, errSendChanged
	}
	if reason := p.sourceBlocked(c, d); reason != "" {
		return d, errors.New(reason)
	}
	return d, ctx.Err()
}

func (p *desktopPhonePull) setSource(store *config.Store, peers func() []protocol.DeviceInfo, q command) error {
	c := store.Network()
	if !currentPeerChoice(c, uint64(q.Version), q.PeerVersion, q.ID) || q.ID == "" || q.Value != c.DefaultPullID {
		return errSendChanged
	}
	id, pin := "", ""
	if q.Flag {
		d, ok := explicitPhone(c, peers(), q.ID)
		if !ok {
			return errSendChanged
		}
		if reason := p.sourceBlocked(c, d); reason != "" {
			return errors.New(reason)
		}
		id, pin = q.ID, d.LANCertFP
	} else if c.DefaultPullID != q.ID {
		return errSendChanged
	}
	saved := false
	err := updateDesktopPeer(store, q, func(next *config.Config) {
		if next.DefaultPullID == c.DefaultPullID && next.SameRoutePeer(c, q.ID) && next.Allowed(q.ID) == c.Allowed(q.ID) && next.Routes[q.ID].Conflict == c.Routes[q.ID].Conflict {
			next.SetPullSource(id, pin)
			saved = next.DefaultPullID == id
		}
	})
	if err == nil && !saved {
		return errSendChanged
	}
	return err
}

func (p *desktopPhonePull) selectSource(ctx context.Context, store *config.Store, peers func() []protocol.DeviceInfo, q command) (int64, error) {
	return p.selectOwned(ctx, store, peers, q, nil)
}

func (p *desktopPhonePull) selectOwned(ctx context.Context, store *config.Store, peers func() []protocol.DeviceInfo, q command, owner *pullShortcut) (int64, error) {
	c := store.Network()
	if q.Version < 0 || uint64(q.Version) != c.GroupGeneration || q.Value != c.ServerURL || q.ListVersion != c.WindowsListVersion || q.State == "multi" && c.DefaultPullID != "" {
		return 0, errSendChanged
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.hot != owner || ctx.Err() != nil || p.cancel != nil || p.pick == nil || p.writer == nil {
		return 0, errors.New("选机暂不可用，请稍后重试")
	}
	ctx, cancel := context.WithCancel(ctx)
	p.nextTicket++
	id := p.nextTicket
	p.state, p.cancel = phonePullStatus{ID: id}, cancel
	p.trace = newPullTrace("")
	p.trace.Step("picker", "start", time.Time{}, false)
	p.revision = p.writer.Sequence()
	p.valid = func(now config.Config) bool {
		return sameLANGroup(c, now) && c.Disconnect == now.Disconnect && (now.Disconnect || c.ServerURL == now.ServerURL)
	}
	go p.chooseSource(ctx, id, store, c, peers, q.State == "pick", "")
	return id, nil
}

// A failed explicit selection is terminal. Only an implicit default can invite
// a new choice, and the old operation has already finished probing at this point.
func (p *desktopPhonePull) unreachable(ctx context.Context, id int64, store *config.Store, c config.Config, peers func() []protocol.DeviceInfo, d protocol.DeviceInfo, automatic bool) bool {
	if d.Online || p.pick == nil || !store.Network().SameRoutePeer(c, d.DeviceID) {
		return false
	}
	for _, other := range peers() {
		if other.DeviceID == d.DeviceID && other.Online {
			return false
		}
		if other.DeviceID != d.DeviceID && other.DeviceID != c.DeviceID && !c.Hidden(other.DeviceID) && !c.WindowsRemoved(other.DeviceID) && (other.Online || other.LANFound) {
			if !automatic || store.Network().DefaultPullID != d.DeviceID {
				return false
			}
			// The failed probe is finished. From here on, removing that row or
			// remembering another peer must not cancel the user's new choice.
			p.mu.Lock()
			if p.state.ID != id || p.cancel == nil || ctx.Err() != nil {
				p.mu.Unlock()
				return true
			}
			p.valid = func(now config.Config) bool {
				return sameLANGroup(c, now) && c.Disconnect == now.Disconnect && (now.Disconnect || c.ServerURL == now.ServerURL)
			}
			p.mu.Unlock()
			p.chooseSource(ctx, id, store, c, peers, false, d.DeviceID)
			return true
		}
	}
	if d.LANFound {
		return false
	}
	p.endSelection(ctx, id, nil, p.offlineReason(c), true)
	return true
}

func (p *desktopPhonePull) offlineReason(c config.Config) string {
	if c.ServerURL != "" && (p.serverOnline == nil || !p.serverOnline()) {
		return "无法确认设备状态，本次未拉取"
	}
	return "无在线设备"
}

func (p *desktopPhonePull) endSelection(ctx context.Context, id int64, choice *pullChoice, message string, offline bool) {
	p.mu.Lock()
	if ctx.Err() != nil || p.state.ID != id || p.cancel == nil {
		p.mu.Unlock()
		return
	}
	p.cancel()
	p.cancel, p.valid = nil, nil
	notify := offline && message == "无在线设备" && p.noOnline != nil
	p.state = phonePullStatus{ID: id, Choice: choice, Message: message, Silent: notify}
	if choice == nil {
		p.trace.Step("selection", "ended", time.Time{}, true)
	} else if choice.RelayOnly {
		p.trace.Step("relay", "consent_required", time.Time{}, false)
	} else {
		p.trace.Step("picker", "selected", time.Time{}, false)
	}
	p.signalShortcut()
	p.mu.Unlock()
	if notify {
		p.noOnline()
	}
}

func (p *desktopPhonePull) chooseSource(ctx context.Context, ticket int64, store *config.Store, c config.Config, peers func() []protocol.DeviceInfo, manual bool, failed string) {
	end := func(msg string) { p.endSelection(ctx, ticket, nil, msg, false) }
	all := peers()
	numbers := map[string]int{}
	if p.book != nil {
		ordered, _ := p.book.list(c, all)
		for _, d := range ordered {
			numbers[d.DeviceID] = d.Number
		}
	}
	guard := &pickerGuard{store: store, auth: c}
	var rows []pickerRow
	var online bool
	for _, d := range all {
		id := d.DeviceID
		if id == "" || id == c.DeviceID || c.Hidden(id) || c.WindowsRemoved(id) {
			continue
		}
		n := numbers[id]
		if n == 0 && p.book == nil {
			n = len(rows) + 1
		}
		reason := p.sourceBlocked(c, d)
		up := id != failed && (d.Online || d.LANFound)
		online = online || up
		rows = append(rows, pickerRow{ID: id, Number: n, Label: d.DisplayName() + " · " + id, Platform: d.Platform, pin: d.LANCertFP, Online: up, guard: guard, reason: reason, disabled: reason != "", source: true, ctx: ctx})
	}
	if len(rows) == 0 {
		end("未发现其他设备，请配对或重新探测")
		return
	}
	if !manual && !online {
		if failed == "" && p.discover != nil {
			probe, cancel := context.WithTimeout(ctx, time.Second)
			p.discover(probe, c)
			cancel()
			if ctx.Err() != nil {
				return
			}
			// Refresh once from the shared cache before reporting no peers.
			// Do not carry any of the old rows into the picker.
			for _, d := range peers() {
				if d.DeviceID != c.DeviceID && !c.Hidden(d.DeviceID) && !c.WindowsRemoved(d.DeviceID) && (d.LANFound || d.Online) {
					p.chooseSource(ctx, ticket, store, c, peers, true, "")
					return
				}
			}
		}
		p.endSelection(ctx, ticket, nil, p.offlineReason(c), true)
		return
	}
	if ctx.Err() != nil || !sameLANGroup(c, store.Network()) {
		end(errSendChanged.Error())
		return
	}
	id, remember := p.pick("选择拉取来源", rows, true)
	if id == "" || ctx.Err() != nil {
		end("已取消拉取")
		return
	}
	now := store.Network()
	old, known := explicitPhone(c, all, id)
	d, ok := explicitPhone(now, peers(), id)
	// Expired discovery can remove a certificate hint. Retain the original
	// identity for verification without retaining an address or online state.
	if d.LANCertFP == "" {
		d.LANCertFP = old.LANCertFP
	}
	if !known || !ok || !guard.valid(now, id) || !strings.EqualFold(old.Platform, d.Platform) ||
		old.LANCertFP != "" && !strings.EqualFold(old.LANCertFP, d.LANCertFP) || c.Allowed(id) != now.Allowed(id) || p.sourceBlocked(c, old) != "" || p.sourceBlocked(now, d) != "" {
		end("来源设备或通道已变化，请重新选择")
		return
	}
	if remember {
		err := p.setSource(store, func() []protocol.DeviceInfo { return []protocol.DeviceInfo{d} }, command{Action: "defaultPull", ID: id, Version: int64(c.GroupGeneration), PeerVersion: c.WindowsPeerVersion(id), Flag: true, Value: c.DefaultPullID})
		if err != nil {
			end(err.Error())
			return
		}
	}
	p.endSelection(ctx, ticket, &pullChoice{auth: c, peer: d, ID: id, Platform: d.Platform, Group: c.GroupGeneration, PeerVersion: c.WindowsPeerVersion(id), Server: c.ServerURL, Disconnect: c.Disconnect, Mask: c.Allowed(id)}, "", false)
}
