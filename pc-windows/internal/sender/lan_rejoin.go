//go:build windows || darwin

package sender

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

// SetLANRediscovery opts a Windows sender into in-session LAN reconnection.
// Set before first use. The callback must honor ctx and return only trusted
// local candidates (e.g. authenticated discovery for the current group).
func (s *Sender) SetLANRediscovery(find func(context.Context) []protocol.DeviceInfo) {
	s.lanRediscovery = find
}

var errRejoinOffline = errors.New("等待原局域网分片会话恢复")

// One instance per file, never reused for a new init or manual rotation.
// The control transport can read address without waiting for discovery.
type lanRejoin struct {
	ep        receiptEndpoint
	item      uploadItem
	digest    string
	id        string
	chunkSize int64
	count     int
	address   atomic.Pointer[string]

	gate     chan struct{}
	started  time.Time
	finished time.Time
	proof    *LANPartial
	failure  error
}

// Called once after init (or rotation), before any PUT workers are started.
func (tr trackedTransport) trackLANSession(id string, chunk int64, count int) error {
	r := tr.rejoin
	if r == nil {
		return nil
	}
	if !lanSessionID.MatchString(id) || chunk < 256<<10 || chunk > 16<<20 || count < 1 || count > 65536 || r.item.size <= 0 || int64(count) != 1+(r.item.size-1)/chunk {
		return ErrDeliveryUnconfirmed
	}
	r.id, r.chunkSize, r.count = id, chunk, count
	return nil
}

func (r *lanRejoin) active(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.ep.check(); err != nil {
		return err
	}
	if r.item.task.State() != transfer.Running || r.item.task.Held() {
		return errRejoinOffline
	}
	return nil
}

// Serialize re-probes. Concurrent losses can share a bitmap only if its
// lookup began AFTER the respective failed PUT, never before a later retry.
func (r *lanRejoin) verify(ctx context.Context, failed time.Time, idx int) (bool, error) {
	select {
	case r.gate <- struct{}{}:
		defer func() { <-r.gate }()
	case <-ctx.Done():
		return false, ctx.Err()
	}
	if err := r.active(ctx); err != nil {
		return false, err
	}
	if r.id == "" || idx < 0 || idx >= r.count {
		return false, ErrDeliveryUnconfirmed
	}
	if r.failure != nil && !errors.Is(r.failure, errRejoinOffline) {
		return false, r.failure
	}
	if !r.started.After(failed) || time.Since(r.finished) > time.Second {
		if wait := 250*time.Millisecond - time.Since(r.finished); wait > 0 {
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return false, ctx.Err()
			}
		}
		r.started = time.Now()
		r.proof, r.failure = r.locate(ctx)
		r.finished = time.Now()
	}
	if r.failure != nil {
		return false, r.failure
	}
	if err := r.active(ctx); err != nil {
		return false, err
	}
	return r.proof.has(idx), nil
}

func (r *lanRejoin) locate(ctx context.Context) (*LANPartial, error) {
	current := r.ep.addr
	if addr := r.address.Load(); addr != nil {
		current = *addr
	}
	client := newPinnedLANClient(r.ep.peer.LANCertFP, 1500*time.Millisecond)
	defer client.CloseIdleConnections()
	if proof, err := r.probe(ctx, client, current); !errors.Is(err, errRejoinOffline) {
		return proof, err
	}
	if err := r.active(ctx); err != nil {
		return nil, err
	}
	for _, addr := range r.ep.alternates(ctx, current) {
		if proof, err := r.probe(ctx, client, addr); !errors.Is(err, errRejoinOffline) {
			return proof, err
		}
	}
	return nil, errRejoinOffline
}

// Both active PUTs and gaps between files accept only the original identity.
func (ep receiptEndpoint) alternates(ctx context.Context, current string) []string {
	find, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	candidates := ep.s.lanRediscovery(find)
	addresses := append([]string{ep.addr, ep.cfg.Routes[ep.peer.DeviceID].Address}, ep.peer.LANAddrs...)
	for _, p := range candidates {
		if p.DeviceID == ep.peer.DeviceID && strings.EqualFold(p.LANCertFP, ep.peer.LANCertFP) {
			addresses = append(addresses, p.LANAddrs...)
		}
	}
	seen := map[string]bool{current: true}
	var out []string
	for _, raw := range addresses {
		if addr := receiptAddress(raw); addr != "" && !seen[addr] {
			seen[addr] = true
			out = append(out, addr)
		}
	}
	return out
}

func (r *lanRejoin) probe(ctx context.Context, client *http.Client, addr string) (*LANPartial, error) {
	if err := r.active(ctx); err != nil {
		return nil, err
	}
	ep := r.ep
	ep.addr = addr
	if !ep.ping(ctx, client) {
		return nil, errRejoinOffline
	}
	if !ep.resumable || (r.ep.gapCapable && r.item.batchTotal > 1 && !ep.gapCapable) {
		return nil, ErrDeliveryUnconfirmed
	}
	if err := r.active(ctx); err != nil {
		return nil, err
	}
	_, proof, err := ep.inspect(ctx, client, r.item, r.digest, nil)
	if errors.Is(err, ErrLANProbe) || temporaryLANFailure(err) {
		return nil, errRejoinOffline
	}
	if err != nil {
		return nil, err
	}
	if proof == nil || proof.removalPause != "" || proof.transferID != r.id || proof.chunkSize != r.chunkSize || proof.count != r.count {
		return nil, ErrDeliveryUnconfirmed
	}
	if err := r.active(ctx); err != nil {
		return nil, err
	}
	r.address.Store(&addr)
	return proof, nil
}
