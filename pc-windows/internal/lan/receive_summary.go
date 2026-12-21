//go:build windows || darwin

package lan

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

// ReceiveSummary is a display-only snapshot, never an authorization, a wire
// identifier or a list of items that are safe to retry.
type ReceiveSummary struct {
	Key                    string
	Total, Saved, Pending  int
	Cancelled, Unconfirmed bool
}

const (
	receiveIndexName  = "receive-view-v1.json"
	receiveRetention  = 7 * 24 * time.Hour
	receiveBatchLimit = 64
	receiveItemLimit  = 2048
	receiveIndexBytes = 512 << 10
)

// Only receipt locators and fingerprints, never names, raw IDs or paths. The
// receipt files, not this optional index, establish delivery after restart.
type receiveItem struct{ Locator, Fingerprint string }
type receiveBatch struct {
	Batch, Peer string
	Total       int
	Updated     int64
	Items       []receiveItem
	Dismissed   bool `json:",omitempty"` // display only; a new claim restores the complete batch
	saved       atomic.Int32
	stop        atomic.Int32 // 0 none, 1 durable, -1 unconfirmed
}

func (r *receiveBatch) recent(now time.Time) bool {
	at := time.UnixMilli(r.Updated)
	return !at.After(now) && now.Sub(at) < receiveRetention
}

func receivePeer(c config.Config, id string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("receive-view1:%x:%d:%q:%q:%d", sha256.Sum256([]byte(c.Token)), c.ReceiptEpoch, c.DeviceID, id, c.LANPeerVersion(id)))))
}

func receiveBatchID(path string) string { return strings.TrimPrefix(filepath.Base(path), "cancel-") }

func (r *receiveBatch) cancellation(err error) {
	if err != nil {
		r.stop.Store(-1)
	} else {
		r.stop.Store(1)
	}
}

func readViewFile(path string, limit int64) []byte {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil
	}
	return data
}

// Called once before the listener is exposed. Malformed or missing evidence
// cannot promote a pending item to a successful delivery.
func (b *receiptBook) loadReceiveIndex() {
	var rows []*receiveBatch
	data := readViewFile(filepath.Join(b.dir, receiveIndexName), receiveIndexBytes)
	if json.Unmarshal(data, &rows) != nil || len(rows) > receiveBatchLimit {
		return
	}
	now := time.Now()
	seen := make(map[string]bool)
	count := 0
	for _, r := range rows {
		if r == nil || !receiptDigest.MatchString(r.Batch) || !receiptDigest.MatchString(r.Peer) || seen[r.Batch] || len(r.Items) == 0 || len(r.Items) > r.Total || !r.recent(now) {
			continue
		}
		seen[r.Batch] = true
		count += len(r.Items)
		if count > receiveItemLimit {
			break
		}
		valid := true
		for _, it := range r.Items {
			if !receiptDigest.MatchString(it.Locator) || !receiptDigest.MatchString(it.Fingerprint) || seen[it.Locator] {
				valid = false
				break
			}
			seen[it.Locator] = true
			switch string(readViewFile(filepath.Join(b.dir, it.Locator), 128)) {
			case "delivered:" + it.Fingerprint, sequencedDelivery + it.Fingerprint:
				r.saved.Add(1)
			case "pending:" + it.Fingerprint:
			default:
				valid = false
			}
			if !valid {
				break
			}
		}
		if !valid || int(r.saved.Load()) == r.Total {
			continue
		}
		if total, err := b.cancelled(filepath.Join(b.dir, "cancel-"+r.Batch)); err != nil || total == r.Total {
			r.cancellation(err)
		}
		b.views = append(b.views, r)
	}
}

// Called under gapMu after the real pending claim succeeds. The index is
// best effort: a failed write never rejects the transfer or changes a receipt.
func (e *lanReceipt) indexClaim(c config.Config, m protocol.TransferMeta) {
	if m.BatchTotal > receiveItemLimit || m.BatchTotal < 1 {
		return
	}
	now := time.Now()
	batch, peer := receiveBatchID(e.cancelPath), receivePeer(c, e.from)
	var row *receiveBatch
	rows := e.views
	for i, r := range rows {
		if r.Batch == batch {
			if r.Total != m.BatchTotal || r.Peer != peer || len(r.Items) >= r.Total {
				return
			}
			row = r
			rows = slices.Delete(rows, i, i+1)
			break
		}
	}
	if row == nil {
		row = &receiveBatch{Batch: batch, Peer: peer, Total: m.BatchTotal}
	}
	row.Dismissed = false
	row.Updated = now.UnixMilli()
	row.Items = append(row.Items, receiveItem{filepath.Base(e.path), e.fingerprint})
	e.view = row
	kept := []*receiveBatch{row}
	n := len(row.Items)
	for _, r := range rows {
		if !r.recent(now) || int(r.saved.Load()) == r.Total {
			continue
		}
		n += len(r.Items)
		if len(kept) >= receiveBatchLimit || n > receiveItemLimit {
			break
		}
		kept = append(kept, r)
	}
	e.views = kept
	_ = e.saveReceiveIndex()
}

// Called under gapMu. Only the optional presentation index is replaced.
func (b *receiptBook) saveReceiveIndex() error {
	data, err := json.Marshal(b.views)
	if err != nil || len(data) > receiveIndexBytes {
		return errReceiveIndex
	}
	f, err := os.CreateTemp(b.dir, ".receive-view-*")
	if err != nil {
		return errReceiveIndex
	}
	defer os.Remove(f.Name())
	if syncRecord(f, string(data)) != nil || os.Rename(f.Name(), filepath.Join(b.dir, receiveIndexName)) != nil {
		return errReceiveIndex
	}
	return nil
}

// ReceiveSummaries takes a fresh policy snapshot for every UI read, with no
// filesystem access, lease renewal, task mutation or receipt requests.
func (s *Server) ReceiveSummaries() []ReceiveSummary {
	cards := s.ReceiveCards()
	out := make([]ReceiveSummary, min(len(cards), 20))
	for i := range out {
		out[i] = cards[i].ReceiveSummary
	}
	return out
}

// Revision binds a local click to the exact version shown. The original
// six-field ReceiveSummary used by interop clients remains unchanged.
type ReceiveCard struct {
	ReceiveSummary
	Revision string
}

var errReceiveIndex = errors.New("局域网接收记录未能移除，请检查目录权限和可用空间")
var errReceiveChanged = errors.New("局域网接收记录已变化，请刷新后重试")

func (s *Server) receiveBook() *receiptBook {
	if s != nil {
		if h := s.receipts.Load(); h != nil {
			b, _ := h.source.(*receiptBook)
			return b
		}
	}
	return nil
}

// ReceiveCards includes every eligible batch, even beyond the UI's 20-row page.
func (s *Server) ReceiveCards() []ReceiveCard {
	b := s.receiveBook()
	if b == nil {
		return nil
	}
	b.gapMu.Lock()
	defer b.gapMu.Unlock()
	return b.cardsLocked(nil)
}

func (b *receiptBook) cardsLocked(rows map[string]*receiveBatch) []ReceiveCard {
	out := make([]ReceiveCard, 0, len(b.views))
	if len(b.views) == 0 {
		return out
	}
	c := b.s.getConfig()
	if c.Token == "" || c.DeviceID == "" {
		return out
	}
	allowed := make(map[string]bool)
	for id, route := range c.Routes {
		if id != "" && !c.Hidden(id) && !c.WindowsRemoved(id) && route.Conflict == 0 && c.Allowed(id)&config.Local != 0 {
			allowed[receivePeer(c, id)] = true
		}
	}
	now := time.Now()
	active := make(map[string]bool)
	for _, g := range b.gaps {
		if g.live() && !g.released {
			active[g.item.cancelPath] = true
		}
	}
	for _, r := range b.views {
		saved, stop := int(r.saved.Load()), r.stop.Load()
		path := filepath.Join(b.dir, "cancel-"+r.Batch)
		if r.Dismissed || !allowed[r.Peer] || !r.recent(now) || saved == r.Total || b.active[path].count != 0 || active[path] && stop != 1 {
			continue
		}
		key := sha256.Sum256([]byte("view1:" + r.Batch))
		summary := ReceiveSummary{Key: hex.EncodeToString(key[:6]), Total: r.Total, Saved: saved, Pending: len(r.Items) - saved, Cancelled: stop == 1, Unconfirmed: stop < 0}
		digest := sha256.Sum256([]byte(fmt.Sprintf("card1:%s:%s:%d:%d:%d:%d:%d:%d", r.Batch, r.Peer, c.GroupGeneration, r.Updated, r.Total, len(r.Items), saved, stop)))
		revision := hex.EncodeToString(digest[:16])
		out = append(out, ReceiveCard{summary, revision})
		if rows != nil {
			rows[revision] = r
		}
	}
	return out
}

// A single click may coexist with changes to unrelated rows. Global cleanup
// requires the entire reviewed set to match, including rows beyond the page.
func (s *Server) DismissReceiveCards(reviewed []ReceiveCard, single bool) error {
	b := s.receiveBook()
	if b == nil {
		if !single && len(reviewed) == 0 {
			return nil
		}
		return errReceiveChanged
	}
	b.gapMu.Lock()
	defer b.gapMu.Unlock()
	rows := make(map[string]*receiveBatch)
	current := b.cardsLocked(rows)
	if b.closed || b.s.exiting.Load() || len(current) != len(rows) {
		return errReceiveChanged
	}
	if single {
		if len(reviewed) != 1 || !slices.Contains(current, reviewed[0]) {
			return errReceiveChanged
		}
	} else if !slices.Equal(current, reviewed) {
		return errReceiveChanged
	}
	if len(reviewed) == 0 {
		return nil
	}
	for _, card := range reviewed {
		rows[card.Revision].Dismissed = true
	}
	if err := b.saveReceiveIndex(); err != nil {
		for _, card := range reviewed {
			rows[card.Revision].Dismissed = false
		}
		return err
	}
	return nil
}
