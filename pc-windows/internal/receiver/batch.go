package receiver

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

// Keep only per-index receipts after delivery, for the same lifetime as
// config.Accept's batch admission. Never keep clipboard text in a receipt.
const receiptLifetime = 24 * time.Hour

type batchKey struct {
	generation  uint64
	peer, batch string
}

type receipt struct {
	digest [sha256.Size]byte
	kind   string
}

type pendingBatch struct {
	total   int
	seen    map[int]receipt
	items   []receivedItem // not yet delivered
	lanOnly bool           // all items in the batch used Windows LAN receipt validation
	timer   *time.Timer
	expires time.Time
}

var errGroupChanged = errors.New("接收期间设备组已变更")

// Network adapters stamp the local generation at authentication. Direct
// callers without a transport snapshot it here, before the first payload read.
func (a *Aggregator) admit(m protocol.TransferMeta) (protocol.TransferMeta, error) {
	generation := a.getConfig().GroupGeneration
	if m.GroupGeneration != nil && *m.GroupGeneration != generation {
		return m, errGroupChanged
	}
	m.GroupGeneration = &generation
	if m.BatchTotal == 0 {
		m.BatchTotal = 1
	}
	if m.BatchIndex < 0 || m.BatchIndex >= m.BatchTotal {
		return m, errors.New("批次序号无效")
	}
	if m.BatchID == "" {
		m.BatchID = fmt.Sprintf("b_%d", time.Now().UnixNano())
	}
	return m, nil
}

func keyFor(m protocol.TransferMeta) batchKey {
	return batchKey{*m.GroupGeneration, m.FromDeviceID, m.BatchID}
}

// BeginReceive also covers preallocated uploads that have not yet reached
// IngestCachedFile. The caller releases its activity on every terminal path.
func (a *Aggregator) BeginReceive(m protocol.TransferMeta) func() {
	if m.GroupGeneration == nil {
		return func() {}
	}
	k := keyFor(m)
	a.mu.Lock()
	a.active[k]++
	a.mu.Unlock()
	return func() {
		a.mu.Lock()
		a.active[k]--
		if a.active[k] == 0 {
			delete(a.active, k)
		}
		a.mu.Unlock()
	}
}

// GroupChanged is a Store.OnChange listener. Notifications may arrive out
// of order. Ignore older ones, never dropping a newer generation's buckets.
func (a *Aggregator) GroupChanged(c config.Config) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if c.GroupGeneration <= a.generation {
		return
	}
	a.generation = c.GroupGeneration
	for k, b := range a.batches {
		if k.generation < c.GroupGeneration {
			if b.timer != nil {
				b.timer.Stop()
			}
			delete(a.batches, k)
		}
	}
}

func (a *Aggregator) hasReceipt(m protocol.TransferMeta) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if b := a.batches[keyFor(m)]; b != nil {
		_, ok := b.seen[m.BatchIndex]
		return ok
	}
	return false
}

func (a *Aggregator) expireReceipts(now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for k, b := range a.batches {
		if len(b.items) == 0 && a.active[k] == 0 && !now.Before(b.expires) {
			delete(a.batches, k)
		}
	}
}

// Never take the group lock during network I/O or hashing. Hold it through
// the clipboard write so an import cannot race the final generation check.
func (a *Aggregator) commit(item receivedItem) error {
	if a.groupLock != nil {
		a.groupLock.Lock()
		defer a.groupLock.Unlock()
	}
	cfg := a.getConfig()
	k := keyFor(item.meta)
	if k.generation != cfg.GroupGeneration {
		return errGroupChanged
	}
	ready, duplicate, err := a.record(k, cfg, &item)
	if err != nil {
		return err
	}
	if duplicate {
		// Only the disposable staging copy belongs to this retry.
		if item.path != "" {
			_ = os.Remove(item.path)
		}
		if a.onDuplicate != nil {
			a.onDuplicate(item.meta)
		}
		return nil
	}
	if a.onPublished != nil {
		a.onPublished(item.meta, item.path, item.text)
	}
	if len(ready) > 0 {
		a.deliverItems(k.batch, ready, false)
	}
	return nil
}

func (a *Aggregator) record(k batchKey, cfg config.Config, item *receivedItem) (ready []receivedItem, duplicate bool, err error) {
	m := item.meta
	r := receipt{item.digest, m.Kind}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return nil, false, errors.New("接收器已关闭")
	}
	if item.check != nil {
		if err := item.check(); err != nil {
			return nil, false, err
		}
	}
	b := a.batches[k]
	if b != nil {
		if b.total != m.BatchTotal {
			return nil, false, errors.New("批次总数不一致")
		}
		if prev, ok := b.seen[m.BatchIndex]; ok {
			if prev != r {
				return nil, false, errors.New("批次同一序号的内容不一致")
			}
			return nil, true, nil
		}
	}
	if item.path != "" {
		dir := cfg.ReceiveDir
		if a.cache != nil && a.cache.PrepareReceiveDir != nil {
			dir, err = a.cache.PrepareReceiveDir(dir)
			if err != nil {
				return nil, false, err
			}
		} else if dir == "" {
			dir = filepath.Join(a.cache.Root(), SanitizeBatchID(k.batch))
		}
		if err := publishInDir(item, dir); err != nil {
			return nil, false, err
		}
	}
	item.check = nil // do not retain a request or task until clipboard delivery
	if b == nil {
		b = &pendingBatch{total: m.BatchTotal, seen: make(map[int]receipt), lanOnly: true}
		a.batches[k] = b
	}
	b.lanOnly = b.lanOnly && item.lanReceipt
	b.seen[m.BatchIndex] = r
	b.expires = time.Now().Add(receiptLifetime)
	if cfg.BatchMode == config.BatchModeImmediate || b.total == 1 {
		return []receivedItem{*item}, false, nil
	}
	b.items = append(b.items, *item)
	if b.timer != nil {
		b.timer.Stop()
	}
	if len(b.items) == b.total {
		ready := b.items
		b.items, b.timer = nil, nil
		return ready, false, nil
	}
	// After a partial delivery, late unique items retain the normal partial
	// timeout. Old items remain in seen, never in the next clipboard write.
	gap := a.inactivityTimeout
	if b.lanOnly && len(b.seen) == len(b.items) {
		gap = max(gap, a.lanBatchGap)
	}
	a.arm(k, b, gap)
	return nil, false, nil
}

func (a *Aggregator) arm(k batchKey, b *pendingBatch, gap time.Duration) {
	// Stop may lose to a callback already in flight. Match the exact timer
	// under mu, so no older callback can flush a newly armed bucket.
	var timer *time.Timer
	timer = time.AfterFunc(gap, func() {
		if a.groupLock != nil {
			a.groupLock.Lock()
			defer a.groupLock.Unlock()
		}
		generation := a.getConfig().GroupGeneration
		active := k.generation == generation && a.batchActive != nil && a.batchActive(k.peer, k.batch)
		a.mu.Lock()
		if a.closed || a.batches[k] != b || b.timer != timer {
			a.mu.Unlock()
			return
		}
		if k.generation != generation {
			delete(a.batches, k)
			a.mu.Unlock()
			return
		}
		if a.active[k] > 0 || active {
			a.arm(k, b, gap)
			a.mu.Unlock()
			return
		}
		a.wg.Add(1)
		defer a.wg.Done()
		items := b.items
		b.items, b.timer = nil, nil
		a.mu.Unlock()
		a.deliverItems(k.batch, items, true)
	})
	b.timer = timer
}
