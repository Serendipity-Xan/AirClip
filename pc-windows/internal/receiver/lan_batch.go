//go:build windows || darwin

package receiver

import (
	"sort"

	"airclip/pc-windows/internal/protocol"
)

// IngestLANReceiptFile distinguishes v1 from legacy multipart, which also
// supplies a local digest but has no receipt-backed recovery window.
func (a *Aggregator) IngestLANReceiptFile(meta protocol.TransferMeta, path string, size int64, digest [32]byte, check func() error) error {
	file := meta.Kind == protocol.KindFile || meta.Kind == protocol.KindImage || meta.Kind == protocol.KindVideo
	return a.ingestVerifiedFile(meta, path, size, digest, check, file && meta.Mode == protocol.ModeLAN)
}

func (a *Aggregator) HoldLANReceiptBatch(meta protocol.TransferMeta) {
	if meta.GroupGeneration == nil {
		return
	}
	k := keyFor(meta)
	a.mu.Lock()
	defer a.mu.Unlock()
	b := a.batches[k]
	if a.closed || a.lanBatchGap <= 0 || b == nil || !b.lanOnly || len(b.items) == 0 || b.total != meta.BatchTotal || b.items[len(b.items)-1].meta.TransferID != meta.TransferID {
		return
	}
	if b.timer != nil {
		b.timer.Stop()
	}
	a.arm(k, b, a.lanBatchGap)
}

// Files have already been published. An interrupted batch should enter history
// once, without a delayed partial paste overwriting the user's current clipboard.
func (a *Aggregator) EndLANReceiptBatch(meta protocol.TransferMeta) {
	if meta.GroupGeneration == nil {
		return
	}
	k := keyFor(meta)
	a.mu.Lock()
	b := a.batches[k]
	if a.closed || b == nil || !b.lanOnly || len(b.items) == 0 || b.total != meta.BatchTotal || b.items[len(b.items)-1].meta.TransferID != meta.TransferID {
		a.mu.Unlock()
		return
	}
	if b.timer != nil {
		b.timer.Stop()
	}
	items := b.items
	b.items, b.timer = nil, nil
	a.wg.Add(1)
	a.mu.Unlock()
	// Never run history / notification callbacks under a transport lock.
	go func() {
		defer a.wg.Done()
		if a.groupLock != nil {
			a.groupLock.Lock()
			defer a.groupLock.Unlock()
		}
		if a.onDelivered == nil || a.getConfig().GroupGeneration != k.generation {
			return
		}
		sort.Slice(items, func(i, j int) bool { return items[i].meta.BatchIndex < items[j].meta.BatchIndex })
		ev := DeliveryEvent{BatchID: k.batch, FromDeviceID: k.peer, FromDeviceName: meta.FromDeviceName, Mode: protocol.ModeLAN, SyncSource: meta.SyncSource, Count: len(items), Kind: summarizeKinds(items), WrittenAs: "saved", Partial: true}
		for _, item := range items {
			ev.Paths = append(ev.Paths, item.path)
			ev.TransferIDs = append(ev.TransferIDs, item.meta.TransferID)
		}
		a.onDelivered(ev)
	}()
}
