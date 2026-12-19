package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"golang.org/x/sys/windows"
)

const (
	unsentItem  = "unsent"
	pendingItem = "pending"
	savedItem   = "delivered"
	stoppedItem = "cancelled"
)

var errStoppedPending = errors.New("本批已停止发送，仍有待确认项，仅可核对收件结果")
var errStoppedBatch = errors.New("本批已停止发送，已送达项保留")
var errLedger = errors.New("无法更新本机交付记录，已停止发送。请勿整批重发")
var errInterrupted = errors.New("请在首页核对局域网收件结果，有效断点可继续，待确认项不会重发")
var errNotAvailable = errors.New("原设备暂不可达或无法核对，未安排稍后重发")

// Only unsent is permission to dispatch. Once pending is durable, neither an
// error nor an absent receipt ever sends an item back to unsent.
type deliveryFile struct {
	Path     string
	Identity draftFile
	State    string
	// Dev3 had no durable cancellation flag for dispatched files. Never
	// promote a legacy ambiguous item into a resumable one.
	ExitBytes    int64  `json:",omitempty"`
	AllowPartial bool   `json:",omitempty"`
	Partial      *int64 `json:"-"` // UI hint only. Never persist a lease or a transfer ID.
}
type delivery struct {
	NoticeID                         string `json:",omitempty"`
	ID, DraftID, Target, Certificate string
	Scope                            sendDraft
	Epoch                            uint64
	ExitPaused                       bool `json:",omitempty"`
	BatchCancelled                   bool `json:",omitempty"`
	RequireGap                       bool `json:",omitempty"` // negotiated before first dispatch; absent in older ledgers
	Items                            []deliveryFile
	Feedback                         string `json:"-"` // last explicit action, never restored as evidence
}

func (d delivery) valid(c config.Config) bool {
	return d.Epoch == c.ReceiptEpoch && d.Scope.Mask&config.Local != 0 && d.Scope.valid(c) && d.Certificate != "" && (d.Scope.Pin == "" || strings.EqualFold(d.Scope.Pin, d.Certificate))
}
func (d delivery) has(state string) bool {
	return slices.ContainsFunc(d.Items, func(f deliveryFile) bool { return f.State == state })
}
func prepareDelivery(w *sendSelection, p protocol.DeviceInfo) (delivery, error) {
	var key [16]byte
	if _, err := rand.Read(key[:]); err != nil {
		return delivery{}, errLedger
	}
	c := w.auth
	d := delivery{NoticeID: w.notice.id(), ID: "b_" + hex.EncodeToString(key[:]), DraftID: w.draftID, Epoch: c.ReceiptEpoch, Certificate: p.LANCertFP, Target: p.DisplayName() + " · " + protocol.IDHint(p.DeviceID),
		Scope: sendDraft{Group: groupKey(c), Server: c.ServerURL, Peer: w.peer, PeerVersion: c.WindowsPeerVersion(w.peer), Pin: c.Routes[w.peer].Fingerprint, Disconnected: c.Disconnect, Mask: c.Allowed(w.peer)}}
	if p.DeviceID != w.peer || !d.valid(c) || len(w.approved) == 0 || len(w.content.Files) != len(w.approved) {
		return delivery{}, errSendChanged
	}
	for i, path := range w.content.Files {
		stamp, err := draftIdentity(path, w.approved[i])
		if err != nil {
			return delivery{}, errDraftSource
		}
		d.Items = append(d.Items, deliveryFile{Path: path, Identity: stamp, State: unsentItem, AllowPartial: true})
	}
	return d, nil
}

type deliveryCard struct {
	ID, Target, Hold, Feedback      string
	Items                           []string
	CanCheck, CanResume, HasPartial bool
}

// Values in index are immutable snapshots. Keep slow network / file reads
// outside mu; actions take an exclusive lease even across repeated UI clicks.
type deliveryShelf struct {
	mu      sync.Mutex
	dir     string
	index   map[string]delivery
	closing bool
	busy    map[string]bool
}

func (s *deliveryShelf) path(id string) string { return filepath.Join(s.dir, id+".lan") }
func openDeliveryShelf(dir string, c config.Config, drafts *draftShelf) *deliveryShelf {
	s := &deliveryShelf{dir: dir, index: map[string]delivery{}, busy: map[string]bool{}}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".lan")
		if !ok || !e.Type().IsRegular() || len(id) != 34 || !strings.HasPrefix(id, "b_") {
			continue
		}
		if _, err := hex.DecodeString(id[2:]); err != nil {
			continue
		}
		data, err := os.ReadFile(s.path(id))
		if err != nil {
			continue
		}
		raw, err := draftCrypt(data, false)
		if err != nil {
			continue
		}
		var d delivery
		err = json.Unmarshal(raw, &d)
		clear(raw)
		if err != nil || d.ID != id || len(d.Items) == 0 {
			continue
		}
		// A crash before removing the earlier draft cannot have issued a POST.
		if !d.valid(c) || (drafts != nil && d.DraftID != "" && drafts.index[d.DraftID].Card.ID == d.DraftID) {
			_ = os.Remove(s.path(id))
			continue
		}
		s.index[id] = d
	}
	return s
}
func (s *deliveryShelf) write(d delivery) error {
	raw, err := json.Marshal(d)
	if err != nil {
		return errLedger
	}
	defer clear(raw)
	blob, err := draftCrypt(raw, true)
	if err != nil || os.MkdirAll(s.dir, 0700) != nil {
		return errLedger
	}
	f, err := os.CreateTemp(s.dir, ".delivery-*")
	if err != nil {
		return errLedger
	}
	defer os.Remove(f.Name())
	_, err = f.Write(blob)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err != nil || e != nil {
		return errLedger
	}
	from, e1 := windows.UTF16PtrFromString(f.Name())
	to, e2 := windows.UTF16PtrFromString(s.path(d.ID))
	if e1 != nil || e2 != nil || windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH) != nil {
		return errLedger
	}
	s.index[d.ID] = d
	return nil
}
func (s *deliveryShelf) remove(id string) error {
	if err := os.Remove(s.path(id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errLedger
	}
	delete(s.index, id)
	return nil
}
func (s *deliveryShelf) changed(c config.Config) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, d := range s.index {
		if !d.valid(c) {
			_ = s.remove(id)
			delete(s.index, id)
		}
	}
}
func (q *windowsSends) deliveries() []deliveryCard {
	if q == nil || q.ledger == nil {
		return nil
	}
	s := q.ledger
	s.mu.Lock()
	defer s.mu.Unlock()
	c := q.store.Network()
	var cards []deliveryCard
	for id, d := range s.index {
		if !d.valid(c) || s.busy[id] {
			continue
		}
		card := deliveryCard{ID: id, Target: d.Target, Feedback: d.Feedback, CanCheck: d.has(pendingItem), CanResume: !d.BatchCancelled && d.has(unsentItem)}
		if !d.BatchCancelled && (card.CanCheck || card.CanResume) {
			card.Hold = "传输中断，等待手动处理"
			if d.ExitPaused {
				card.Hold = "已暂停并退出，等待手动继续"
			}
		}
		for i, it := range d.Items {
			label := "待确认"
			switch it.State {
			case pendingItem:
				if !d.BatchCancelled && it.AllowPartial && it.Partial != nil {
					label = fmt.Sprintf("已接收 %d / %d 字节 · 可续传", *it.Partial, it.Identity.Size)
					card.HasPartial, card.CanResume = true, true
				} else if d.ExitPaused && it.AllowPartial && it.ExitBytes > 0 {
					label = fmt.Sprintf("待确认 · 退出时发送进度 %d / %d 字节", it.ExitBytes, it.Identity.Size)
				} else if !it.AllowPartial {
					label = "待确认 · 仅可核对"
				}
			case savedItem:
				label = "已送达"
			case stoppedItem:
				label = "已取消"
			case unsentItem:
				label = "未发送"
			}
			card.Items = append(card.Items, fmt.Sprintf("%d. %s · %s", i+1, label, filepath.Base(it.Path)))
		}
		if d.BatchCancelled {
			card.Hold = "本批已停止发送，已送达项保留"
		} else if d.RequireGap && card.CanCheck && !card.HasPartial {
			// A negotiated successor must not jump over an unproven item.
			card.CanResume = false
			card.Hold += "。请先核对前项，未确认前不能继续后续文件"
		}
		cards = append(cards, card)
	}
	slices.SortFunc(cards, func(a, b deliveryCard) int { return strings.Compare(a.ID, b.ID) })
	return cards
}
func (f *deliveryFile) stop() {
	f.Partial = nil
	f.AllowPartial = false
	if f.State == unsentItem {
		f.State = stoppedItem
	}
}
func (d delivery) hasPartial() bool {
	return slices.ContainsFunc(d.Items, func(it deliveryFile) bool { return it.State == pendingItem && it.AllowPartial && it.Partial != nil })
}

// Only explicit continuation, never a receipt check, consumes the exit hold.
func (s *deliveryShelf) resumeAfterExit(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.index[id]
	if s.closing || !ok || !s.busy[id] || d.BatchCancelled {
		return errSendChanged
	}
	d.ExitPaused = false
	d.Items = slices.Clone(d.Items)
	for i := range d.Items {
		d.Items[i].ExitBytes = 0
	}
	return s.write(d)
}

// Remember the negotiated capability before the first POST. Losing contact
// with that receiver is not permission to dispatch through the legacy path.
func (s *deliveryShelf) requireGap(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.index[id]
	if !ok || !s.busy[id] || d.BatchCancelled {
		return errSendChanged
	}
	if d.RequireGap {
		return nil
	}
	d.RequireGap = true
	return s.write(d)
}

// Latch an explicit local or verified peer cancellation in one write. Pending results remain
// eligible for reconciliation even though no item may be dispatched again.
func (s *deliveryShelf) cancelBatch(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.index[id]
	if !ok || !s.busy[id] {
		return errSendChanged
	}
	if d.BatchCancelled {
		return nil
	}
	d.BatchCancelled = true
	d.Items = slices.Clone(d.Items)
	for i := range d.Items {
		d.Items[i].stop()
	}
	if err := s.write(d); err != nil {
		// Do not permit any more attempts in this process on a write failure.
		// The receiver's record must still be re-checked on next launch.
		s.index[id] = d
		return err
	}
	return nil
}
