//go:build windows || darwin

package sender

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"airclip/pc-windows/internal/protocol"
)

// LANPartial reports staged bytes, not delivery. Only the sender may use the
// transient session identity, and never without a fresh GET and rotation.
type LANPartial struct {
	ReceivedBytes int64
	transferID    string
	removalPause  string // volatile; only the fresh manual rotation may echo this value
	chunkSize     int64
	count         int
	bitmap        []byte
}

var handoffID = regexp.MustCompile(`^[a-f0-9]{32}$`)
var lanSessionID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func (p *LANPartial) has(i int) bool { return p.bitmap[i/8]&(1<<(i%8)) != 0 }

func parseLANPartial(fields map[string]json.RawMessage, size int64, old *LANPartial) (*LANPartial, error) {
	var p LANPartial
	var bits string
	if raw, ok := fields["removal_pause_id"]; ok {
		if old != nil || json.Unmarshal(raw, &p.removalPause) != nil || !handoffID.MatchString(p.removalPause) {
			return nil, ErrDeliveryUnconfirmed
		}
	}
	if size <= 0 || json.Unmarshal(fields["transfer_id"], &p.transferID) != nil || !lanSessionID.MatchString(p.transferID) ||
		json.Unmarshal(fields["chunk_size"], &p.chunkSize) != nil || p.chunkSize < 256<<10 || p.chunkSize > 16<<20 ||
		json.Unmarshal(fields["chunk_count"], &p.count) != nil || p.count < 1 || p.count > 65536 || int64(p.count) != 1+(size-1)/p.chunkSize ||
		json.Unmarshal(fields["received"], &bits) != nil || len(bits) != 2*((p.count+7)/8) || bits != strings.ToLower(bits) {
		return nil, ErrDeliveryUnconfirmed
	}
	bitmap, err := hex.DecodeString(bits)
	if err != nil || (p.count%8 != 0 && bitmap[len(bitmap)-1]>>(p.count%8) != 0) {
		return nil, ErrDeliveryUnconfirmed
	}
	p.bitmap = bitmap
	if old != nil {
		if old.transferID == p.transferID || old.chunkSize != p.chunkSize || old.count != p.count {
			return nil, ErrDeliveryUnconfirmed
		}
		// Old PUTs may have finished between GET and rotation. No previously
		// confirmed block may disappear in a continuation of the same session.
		for i, b := range old.bitmap {
			if b&^bitmap[i] != 0 {
				return nil, ErrDeliveryUnconfirmed
			}
		}
	}
	for i := range p.count {
		if p.has(i) {
			p.ReceivedBytes += min(p.chunkSize, size-int64(i)*p.chunkSize)
		}
	}
	return &p, nil
}

func (ep receiptEndpoint) resumeItem(ctx context.Context, client *http.Client, it uploadItem, digest string) (PushResult, error) {
	// No control heartbeat before rotation. Running heartbeats must never
	// unpause a previous session just to make it appear resumable.
	return it.controlled(ctx, client, "", ep.cfg.Token, protocol.ModeLAN, func(ctx context.Context) (PushResult, error) {
		ctx = context.WithValue(ctx, lanTaskKey{}, it.task)
		probe, cancel := context.WithTimeout(ctx, 5*time.Second)
		delivered, old, err := ep.inspect(probe, client, it, digest, nil)
		cancel()
		if err != nil {
			return PushResult{}, err
		}
		if delivered {
			return PushResult{Mode: protocol.ModeLAN, Bytes: it.size}, nil
		}
		if old == nil {
			return PushResult{}, ErrDeliveryUnconfirmed
		}
		if err := it.task.Wait(ctx); err != nil {
			return PushResult{}, err
		}
		rotate, stop := context.WithTimeout(ctx, 5*time.Second)
		_, latest, err := ep.inspect(rotate, client, it, digest, old)
		stop()
		if err != nil || latest == nil {
			return PushResult{}, ErrDeliveryUnconfirmed
		}
		if tr, ok := client.Transport.(trackedTransport); ok {
			if err := tr.trackLANSession(latest.transferID, latest.chunkSize, latest.count); err != nil {
				return PushResult{}, err
			}
		}
		base := "https://" + ep.addr + "/api/v1/lan/"
		stopControl := it.task.Sync(ctx, client, base+"control", ep.cfg.Token)
		defer stopControl()
		it.task.SetBytes(latest.ReceivedBytes)
		endpoint := base + "multipart/" + latest.transferID + "/"
		session := &recoverySession{s: ep.s, cfg: ep.cfg, peer: ep.peer.DeviceID, item: it}
		if err := latest.putMissing(ctx, session, client, endpoint); err != nil {
			return PushResult{}, err
		}
		if err := it.task.Wait(ctx); err != nil {
			return PushResult{}, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+"complete", nil)
		if err != nil {
			return PushResult{}, err
		}
		req.Header.Set("Authorization", "Bearer "+ep.cfg.Token)
		return doDelivery(client, req, it.size, true, latest.transferID)
	})
}

// PUTs retain Windows' bounded same-offset retries. No POST is retried and
// the leased source stays open until even the cancelled workers have exited.
func (p *LANPartial) putMissing(ctx context.Context, u *recoverySession, client *http.Client, endpoint string) error {
	if p.ReceivedBytes == u.item.size {
		return nil
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	jobs := make(chan int, p.count)
	for i := range p.count {
		if !p.has(i) {
			jobs <- i
		}
	}
	close(jobs)
	workers := min(len(jobs), EffectiveLANMultipartWorkers(u.item.size, u.item.kind))
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				offset := int64(i) * p.chunkSize
				length := min(p.chunkSize, u.item.size-offset)
				if err := u.put(ctx, client, endpoint+strconv.Itoa(i), i, offset, length); err != nil {
					cancel(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	return context.Cause(ctx)
}
