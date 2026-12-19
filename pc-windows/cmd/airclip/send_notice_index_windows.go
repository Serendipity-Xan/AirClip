package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"airclip/pc-windows/internal/config"
)

const noticeLifetime = 7 * 24 * time.Hour
const noticeLimit = 256
const noticeIndexName = "send-notices.dat"

type noticeScene uint8

const (
	noticeBind noticeScene = iota
	noticeStart
	noticeFailure
	noticeStored
	noticeDelivered
)

type noticeRef struct {
	Key, Group, Peer, Server, Batch string
	Epoch, Version                  uint64
	Tracked                         bool
}

func makeNoticeRef(c config.Config, peer, key string) noticeRef {
	return noticeRef{Key: key, Group: groupKey(c), Peer: peer, Server: c.ServerURL, Epoch: c.ReceiptEpoch, Version: c.WindowsPeerVersion(peer)}
}
func (r noticeRef) valid(c config.Config) bool {
	return noticeKey(r.Key) && c.Token != "" && r.Group == groupKey(c) && r.Epoch == c.ReceiptEpoch && r.Server == c.ServerURL && r.Peer != "" && r.Peer != c.DeviceID && !c.Hidden(r.Peer) && !c.WindowsRemoved(r.Peer) && r.Version == c.WindowsPeerVersion(r.Peer)
}
func noticeKey(s string) bool { return len(s) == 32 && strings.Trim(s, "0123456789abcdef") == "" }
func randomNoticeKey() string { var b [16]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }

type noticeEvent struct {
	ref                 noticeRef
	scene               noticeScene
	title, kind, status string
	total               int
}
type noticeLink struct {
	Token   string
	Refs    []noticeRef
	Expires int64
	Scene   noticeScene
}

func (l noticeLink) valid(c config.Config, now time.Time) bool {
	if !noticeKey(l.Token) || len(l.Refs) == 0 || len(l.Refs) > noticeLimit || l.Expires <= now.Unix() || l.Expires > now.Add(noticeLifetime).Unix() {
		return false
	}
	for _, r := range l.Refs {
		if !r.valid(c) {
			return false
		}
	}
	return true
}

// No paths, contents, credentials, transfer permissions or raw receipt handles.
// Protect even the peer/batch mapping with the user's DPAPI key.
type sendNoticeHub struct {
	current func() config.Config
	history *journal
	path    string
	show    func(string, string, bool, string)
	events  chan noticeEvent
	mu      sync.Mutex
	links   []noticeLink
}

func openNoticeHub(root string, current func() config.Config, history *journal, show func(string, string, bool, string)) *sendNoticeHub {
	h := &sendNoticeHub{current: current, history: history, show: show, events: make(chan noticeEvent, 512), path: filepath.Join(root, noticeIndexName)}
	st, err := os.Lstat(h.path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > 2<<20 {
		return h
	}
	data, err := os.ReadFile(h.path)
	if err != nil {
		return h
	}
	raw, err := draftCrypt(data, false)
	if err != nil {
		return h
	}
	defer clear(raw)
	var links []noticeLink
	if json.Unmarshal(raw, &links) == nil && len(links) <= noticeLimit {
		h.links = links
		h.prune(current(), time.Now())
	}
	return h
}
func (h *sendNoticeHub) prune(c config.Config, now time.Time) {
	h.links = slices.DeleteFunc(h.links, func(l noticeLink) bool { return !l.valid(c, now) })
}
func (h *sendNoticeHub) save() bool {
	data, err := json.Marshal(h.links)
	if err != nil {
		return false
	}
	defer clear(data)
	blob, err := draftCrypt(data, true)
	if err != nil || len(blob) > 2<<20 {
		return false
	}
	f, err := os.CreateTemp(filepath.Dir(h.path), ".notice-*")
	if err != nil {
		return false
	}
	defer os.Remove(f.Name())
	_, err = f.Write(blob)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err != nil || e != nil {
		return false
	}
	return os.Rename(f.Name(), h.path) == nil
}
func (h *sendNoticeHub) enqueue(e noticeEvent) {
	// Never block a transport worker, wait-slot lock or cancellation on the UI.
	select {
	case h.events <- e:
	default:
	}
}
func (h *sendNoticeHub) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case e := <-h.events:
			h.handle(e)
		}
	}
}
func (h *sendNoticeHub) handle(e noticeEvent) {
	c := h.current()
	p := c.SendNotices()
	r := e.ref
	if r.Key != "" && !r.valid(c) {
		return
	}
	if e.scene == noticeBind {
		h.mu.Lock()
		defer h.mu.Unlock()
		changed := false
		for i := range h.links {
			l := &h.links[i]
			if len(l.Refs) != 1 {
				continue
			}
			old := l.Refs[0]
			if old.Key == r.Key && old.Peer == r.Peer && old.Group == r.Group && old.Batch == "" && old.valid(c) {
				l.Refs[0] = r
				changed = true
			}
		}
		if changed {
			h.save()
		}
		return
	}
	enabled := p.Enabled && (e.scene == noticeStart && (p.Start || e.title == recoveredSendTitle) || e.scene == noticeFailure && p.Failure || (e.scene == noticeStored || e.scene == noticeDelivered) && p.Success)
	if !enabled && e.scene != noticeDelivered {
		return
	}
	body := e.status
	if r.Key != "" {
		body = fmt.Sprintf("%s · %s %d 项", noticeDevice(c, r.Peer), e.kind, e.total)
		if e.status != "" {
			body += "\n" + e.status
		}
	}
	var token string
	if r.Key != "" {
		h.mu.Lock()
		now := time.Now()
		h.prune(c, now)
		for _, l := range h.links {
			if l.Scene == noticeDelivered || e.scene == noticeStored && l.Scene == noticeStored {
				for _, old := range l.Refs {
					if old.Batch != "" && old.Batch == r.Batch && old.Peer == r.Peer {
						h.mu.Unlock()
						return
					}
				}
			}
		}
		token = h.remember([]noticeRef{r}, e.scene, now)
		h.mu.Unlock()
	}
	if enabled {
		h.show("AirClip "+e.title, body, p.Sound, token)
	}
}
func (h *sendNoticeHub) remember(refs []noticeRef, scene noticeScene, now time.Time) string {
	l := noticeLink{Token: randomNoticeKey(), Refs: refs, Scene: scene, Expires: now.Add(noticeLifetime).Unix()}
	if len(h.links) >= noticeLimit {
		h.links = slices.Delete(h.links, 0, 1)
	}
	h.links = append(h.links, l)
	if !h.save() {
		return ""
	}
	return l.Token
}
func (h *sendNoticeHub) find(token string, c config.Config) (noticeLink, bool) {
	if !noticeKey(token) {
		return noticeLink{}, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, l := range h.links {
		if l.Token == token && l.valid(c, time.Now()) {
			l.Refs = slices.Clone(l.Refs)
			return l, true
		}
	}
	return noticeLink{}, false
}

// Only durable, complete Dev13 LAN receipts are eligible after interruption.
// No network on startup, no inference from the server's pending list, and no
// resurrection of deleted history. Old outboxes lack a notification identity.
func (h *sendNoticeHub) catchUp(ledger *deliveryShelf) {
	c := h.current()
	now := time.Now()
	p := c.SendNotices()
	ledger.mu.Lock()
	var candidates []delivery
	for id, d := range ledger.index {
		if !ledger.busy[id] && d.valid(c) && noticeKey(d.NoticeID) && len(d.Items) > 0 && countDelivery(d).Delivered == len(d.Items) {
			candidates = append(candidates, d)
		}
	}
	ledger.mu.Unlock()
	if len(candidates) == 0 {
		return
	}
	rows, _ := h.history.snapshot()
	present := map[string]bool{}
	for _, row := range rows {
		if row.Sending && row.At.After(now.Add(-noticeLifetime)) {
			present[row.Batch] = true
		}
	}
	h.mu.Lock()
	h.prune(c, now)
	seen := map[string]bool{}
	for _, l := range h.links {
		if l.Scene == noticeDelivered {
			for _, r := range l.Refs {
				seen[r.Batch] = true
			}
		}
	}
	var refs []noticeRef
	total := 0
	for _, d := range candidates {
		if seen[d.ID] || !present[d.ID] || len(refs) == noticeLimit {
			continue
		}
		r := makeNoticeRef(c, d.Scope.Peer, d.NoticeID)
		r.Batch = d.ID
		r.Tracked = true
		refs = append(refs, r)
		total += len(d.Items)
	}
	if len(refs) == 0 {
		h.mu.Unlock()
		return
	}
	token := h.remember(refs, noticeDelivered, now)
	h.mu.Unlock()
	if !p.Enabled || !p.Success || token == "" {
		return
	}
	body := fmt.Sprintf("%d 批 · 文件 %d 项", len(refs), total)
	if len(refs) == 1 {
		body = fmt.Sprintf("%s · 文件 %d 项", noticeDevice(c, refs[0].Peer), total)
	}
	h.show("AirClip 已送达", body, p.Sound, token)
}
