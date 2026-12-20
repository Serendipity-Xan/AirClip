package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

// Only presentation data survives discovery expiry. Never cache an address,
// a credential, an online flag or a transport permission in the picker.
type peerIdentity struct{ ID, Name, Platform string }
type peerOrder struct {
	Group       string
	Known       []peerIdentity
	Confirm     bool
	ListVersion uint64               `json:",omitempty"`
	Filtered    bool                 `json:",omitempty"`
	Other       []peerIdentity       `json:",omitempty"`
	Seen        map[string]int64     `json:",omitempty"`
	Groups      map[string]peerOrder `json:",omitempty"`
}
type peerBook struct {
	mu         sync.Mutex
	path       string
	order      peerOrder
	generation uint64
	dirty      bool
}

func groupKey(c config.Config) string {
	return c.WindowsGroupKey()
}
func openPeerBook(path string, c config.Config) *peerBook {
	b := &peerBook{path: path, generation: c.GroupGeneration}
	data, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(data, &b.order)
	}
	if err != nil || b.order.Group == "" {
		b.order = peerOrder{Group: groupKey(c), Filtered: true, Confirm: !errors.Is(err, os.ErrNotExist)}
	} else if !b.order.Filtered {
		// Dev19 numbered every server row, including never-online devices.
		// Keep their names for manual addition only.
		b.order.Other, b.order.Known = b.order.Known, nil
		b.order.Filtered, b.dirty = true, true
	}
	b.syncConfig(c)
	return b
}
func (b *peerBook) save() error {
	if !b.dirty || b.path == "" {
		return nil
	}
	data, err := json.Marshal(b.order)
	if err != nil {
		return err
	}
	tmp := b.path + ".tmp"
	if err = os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	if err = os.Rename(tmp, b.path); err != nil {
		return err
	}
	b.dirty = false
	return nil
}

// Caller holds the book lock. An older poll must never revive a previous group.
func (b *peerBook) syncConfig(c config.Config) bool {
	if c.GroupGeneration < b.generation || c.WindowsListVersion < b.order.ListVersion {
		return false
	}
	key := groupKey(c)
	if key != b.order.Group || b.generation != c.GroupGeneration {
		if b.order.Group == "" {
			b.order.Group, b.order.Filtered = key, true
		} else if key != b.order.Group {
			groups := b.order.Groups
			if groups == nil {
				groups = make(map[string]peerOrder)
			}
			b.order.Groups = nil
			groups[b.order.Group] = b.order
			b.order = groups[key]
			if b.order.Group != key || !b.order.Filtered {
				b.order = peerOrder{}
			}
			delete(groups, key)
			b.order.Group, b.order.Groups, b.order.Filtered = key, groups, true
		}
		b.dirty = true
		b.generation = c.GroupGeneration
	}
	// Reconcile from the durable removal revision, not the latest visibility.
	// Even an old file recovered after re-pair cannot restore a deleted slot.
	if c.WindowsListVersion != b.order.ListVersion {
		removed := func(p peerIdentity) bool {
			return c.WindowsRemoved(p.ID) || c.WindowsPeers[p.ID].LastRemoval > b.order.ListVersion
		}
		for id := range b.order.Seen {
			if removed(peerIdentity{ID: id}) {
				delete(b.order.Seen, id)
			}
		}
		b.order.Known = slices.DeleteFunc(b.order.Known, removed)
		b.order.Other = slices.DeleteFunc(b.order.Other, removed)
		b.order.ListVersion = c.WindowsListVersion
		b.dirty = true
	}
	if c.DefaultTargetID != "" && b.order.Confirm {
		b.order.Confirm = false
		b.dirty = true
	}
	return true
}
func (b *peerBook) changed(c config.Config) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.syncConfig(c) {
		_ = b.save()
	}
}
func (b *peerBook) confirmed(c config.Config) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.generation != c.GroupGeneration || b.order.Group != groupKey(c) || b.order.ListVersion != c.WindowsListVersion {
		return errSendChanged
	}
	if b.order.Confirm {
		b.order.Confirm = false
		b.dirty = true
	}
	return b.save()
}

// All rows in one picker share a single authority snapshot per refresh tick.
type pickerGuard struct {
	store *config.Store
	auth  config.Config
}

func (g *pickerGuard) valid(now config.Config, id string) bool {
	return !now.Hidden(id) && !now.WindowsRemoved(id) && now.SameRoutePeer(g.auth, id) && now.ServerURL == g.auth.ServerURL && now.Disconnect == g.auth.Disconnect
}

type numberedPeer struct {
	protocol.DeviceInfo
	Number int
}

func (b *peerBook) list(c config.Config, peers []protocol.DeviceInfo) ([]numberedPeer, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.listLocked(c, peers)
}

func (b *peerBook) listLocked(c config.Config, peers []protocol.DeviceInfo) ([]numberedPeer, bool) {
	if !b.syncConfig(c) {
		return nil, true
	}
	fresh := map[string]protocol.DeviceInfo{}
	now := time.Now()
	for _, p := range desktopPeers(c, peers) {
		if p.DeviceID != "" && p.DeviceID != c.DeviceID && !c.Hidden(p.DeviceID) {
			// Remember observations only, never the time the picker refreshed.
			// Persist at most one change per displayed minute per device.
			old := b.order.Seen[p.DeviceID]
			if validDesktopSeen(p.LastSeen, now) && (p.LastSeen > old || !validDesktopSeen(old, now)) {
				if b.order.Seen == nil {
					b.order.Seen = make(map[string]int64)
				}
				b.order.Seen[p.DeviceID] = p.LastSeen
				b.dirty = b.dirty || old/60 != p.LastSeen/60
			}
			fresh[p.DeviceID] = p
		}
	}
	other := make(map[string]peerIdentity, len(b.order.Other))
	for _, entry := range b.order.Other {
		if validDesktopID(c, entry.ID) && !c.WindowsRemoved(entry.ID) {
			other[entry.ID] = entry
		}
	}
	var out []numberedPeer
	appendPeer := func(i int) {
		old := b.order.Known[i]
		id := old.ID
		if c.Hidden(id) || c.WindowsRemoved(id) || !validDesktopID(c, id) {
			return
		}
		d := fresh[id]
		delete(fresh, id)
		d.DeviceID = id
		if d.Name == "" || d.Name == id {
			d.Name = old.Name
		}
		if d.Platform == "" {
			d.Platform = old.Platform
		}
		if entry := (peerIdentity{id, d.Name, d.Platform}); entry != old {
			b.order.Known[i] = entry
			b.dirty = true
		}
		if alias := c.Aliases[id]; alias != "" {
			d.Name = alias
		}
		out = append(out, numberedPeer{d, i + 1})
	}
	for i := range b.order.Known {
		appendPeer(i)
	}
	added := make([]string, 0, len(fresh))
	for id, d := range fresh {
		if d.Online || d.LANFound || c.WindowsListed(id) {
			added = append(added, id)
		}
	}
	slices.Sort(added)
	for _, id := range added {
		entry := other[id]
		entry.ID = id
		b.order.Known = append(b.order.Known, entry)
		b.dirty = true
		appendPeer(len(b.order.Known) - 1)
	}
	// Retain unverified display rows for management after a disconnect, but
	// keep them out of Known and out of the numbering space.
	for id, d := range fresh {
		entry := other[id]
		entry.ID = id
		if d.Name != "" && d.Name != id {
			entry.Name = d.Name
		}
		if d.Platform != "" {
			entry.Platform = d.Platform
		}
		other[id] = entry
	}
	for _, entry := range b.order.Known {
		delete(other, entry.ID)
	}
	unlisted := make([]peerIdentity, 0, len(other))
	for _, entry := range other {
		unlisted = append(unlisted, entry)
	}
	slices.SortFunc(unlisted, func(a, b peerIdentity) int { return strings.Compare(a.ID, b.ID) })
	if !slices.Equal(unlisted, b.order.Other) {
		b.order.Other, b.dirty = unlisted, true
	}
	err := b.save()
	return out, c.WindowsConfirm != 0 || b.order.Confirm || err != nil
}
func (q *windowsSends) candidates(c config.Config, local []protocol.DeviceInfo) ([]numberedPeer, bool) {
	peers := rosterPeers(c, q.status(), local)
	if q.store != nil && !sameLANGroup(c, q.store.Network()) {
		return nil, true
	}
	book := q.book
	if book == nil {
		book = &peerBook{order: peerOrder{Group: groupKey(c)}, generation: c.GroupGeneration}
	}
	return book.list(c, peers)
}
func (q *windowsSends) selectPeer(ctx context.Context, c config.Config, force bool) (string, error) {
	return q.selectSend(ctx, c, force, &sendSelection{auth: c})
}

func hasSendPeer(peers []numberedPeer, except string) bool {
	return slices.ContainsFunc(peers, func(p numberedPeer) bool {
		return p.DeviceID != except && (p.Online || p.LANFound)
	})
}

// force is an explicit request for the full list (including offline rows).
// Reuse a default's initial check in dispatch, never after a manual pick.
func (q *windowsSends) selectSend(ctx context.Context, c config.Config, force bool, w *sendSelection) (string, error) {
	var local []protocol.DeviceInfo
	if q.local != nil {
		local = q.local()
	}
	peers, confirm := q.candidates(c, local)
	title := "选择接收设备"
	if id := c.DefaultTargetID; !force && id != "" {
		w.peer = id
		if c.Routes[id].Conflict != 0 || c.Allowed(id) == 0 {
			return "", errSendPermission
		}
		if !w.valid(q.store.Network()) || q.store.Network().DefaultTargetID != id {
			return "", errSendChanged
		}
		if slices.ContainsFunc(peers, func(p numberedPeer) bool { return p.DeviceID == id && p.Online }) {
			return id, nil
		}
		attempt, cancel := context.WithTimeout(ctx, time.Second)
		p, route := q.probe(attempt, w)
		cancel()
		now := q.store.Network()
		if ctx.Err() != nil || !w.valid(now) || now.DefaultTargetID != id {
			return "", errSendChanged
		}
		if p.DeviceID != id {
			return "", errSendChanged
		}
		peers, confirm = q.candidates(c, w.discovered)
		if route == config.Local || p.Online || !hasSendPeer(peers, id) {
			w.first = &sendProbe{p, route}
			return id, nil
		}
		title = "选择接收设备 · 默认设备已离线"
		for i := range peers {
			if peers[i].DeviceID == id {
				peers[i].LANFound = false
			}
		}
		w.discovered = nil
		w.pin = ""
	} else {
		if len(peers) == 1 && !confirm && !force {
			return peers[0].DeviceID, nil
		}
		if !hasSendPeer(peers, "") && q.discover != nil && (!force || len(peers) == 0) {
			attempt, cancel := context.WithTimeout(ctx, time.Second)
			local = q.discover(attempt, c)
			cancel()
			peers, confirm = q.candidates(c, local)
		}
		if ctx.Err() != nil {
			return "", context.Cause(ctx)
		}
		if len(peers) == 1 && !confirm && !force {
			w.discovered = local
			return peers[0].DeviceID, nil
		}
		if len(peers) == 0 || !force && !hasSendPeer(peers, "") {
			return "", q.noSendTarget(c, peers)
		}
	}
	if q.pick == nil {
		return "", errors.New("请明确选择接收设备")
	}
	var rows []pickerRow
	hints := map[string]int{}
	for _, p := range peers {
		hints[p.Hint()]++
	}
	guard := &pickerGuard{store: q.store, auth: c}
	for _, p := range peers {
		hint := p.Hint()
		if hints[hint] > 1 {
			hint = p.DeviceID
		}
		label := strings.Join(strings.Fields(p.DisplayName()+" "+p.Platform), " ") + " · " + hint
		rows = append(rows, pickerRow{ID: p.DeviceID, Label: label, Number: p.Number, Online: p.Online || p.LANFound,
			guard: guard, ctx: ctx, Platform: p.Platform, pin: p.LANCertFP,
		})
	}
	id, remember := q.pick(title, rows, true)
	if ctx.Err() != nil || id == "" {
		return "", context.Canceled
	}
	w.peer = id
	for _, p := range peers {
		if p.DeviceID == id {
			w.pin = p.LANCertFP
		}
	}
	if c.Routes[id].Conflict != 0 || c.Allowed(id) == 0 {
		return "", errSendPermission
	}
	if !slices.ContainsFunc(peers, func(d numberedPeer) bool { return d.DeviceID == id }) || !w.valid(q.store.Network()) {
		return "", errSendChanged
	}
	if remember || c.WindowsConfirm != 0 {
		saved := false
		_, err := q.store.Update(func(v *config.Config) {
			check := v.NetworkConfig()
			if w.valid(check) && v.DefaultTargetID == c.DefaultTargetID && v.WindowsConfirm == c.WindowsConfirm {
				if remember {
					v.DefaultTargetID = id
				}
				v.WindowsConfirm = 0
				saved = true
			}
		})
		if err != nil {
			return "", err
		}
		if !saved {
			return "", errSendChanged
		}
	}
	if q.book != nil && confirm {
		if err := q.book.confirmed(c); err != nil {
			return "", err
		}
	}
	return id, nil
}
