package lan

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	saved       atomic.Int32
	stop        atomic.Int32 // 0 none, 1 durable, -1 unconfirmed
}

func (r *receiveBatch) recent(now time.Time) bool {
	at := time.UnixMilli(r.Updated)
	return !at.After(now) && now.Sub(at) < receiveRetention
}

func receivePeer(c config.Config, id string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("receive-view1:%x:%d:%q:%q:%d", sha256.Sum256([]byte(c.Token)), c.ReceiptEpoch, c.DeviceID, id, c.WindowsPeerVersion(id)))))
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
	data, err := json.Marshal(kept)
	if err != nil || len(data) > receiveIndexBytes {
		return
	}
	f, err := os.CreateTemp(e.dir, ".receive-view-*")
	if err != nil {
		return
	}
	defer os.Remove(f.Name())
	if syncRecord(f, string(data)) == nil {
		_ = os.Rename(f.Name(), filepath.Join(e.dir, receiveIndexName))
	}
}

// ReceiveSummaries takes a fresh policy snapshot for every UI read, with no
// filesystem access, lease renewal, task mutation or receipt requests.
func (s *Server) ReceiveSummaries() []ReceiveSummary {
	if s != nil {
		if h := s.receipts.Load(); h != nil {
			if b, ok := h.source.(*receiptBook); ok {
				return b.summaries()
			}
		}
	}
	return []ReceiveSummary{}
}

func (b *receiptBook) summaries() []ReceiveSummary {
	out := make([]ReceiveSummary, 0, 20)
	b.gapMu.Lock()
	defer b.gapMu.Unlock()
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
		if !allowed[r.Peer] || !r.recent(now) || saved == r.Total || b.active[path].count != 0 || active[path] && stop != 1 {
			continue
		}
		key := sha256.Sum256([]byte("view1:" + r.Batch))
		out = append(out, ReceiveSummary{Key: hex.EncodeToString(key[:6]), Total: r.Total, Saved: saved, Pending: len(r.Items) - saved, Cancelled: stop == 1, Unconfirmed: stop < 0})
		if len(out) == 20 {
			break
		}
	}
	return out
}
