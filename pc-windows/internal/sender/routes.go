package sender

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/p2p"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

// SyncLANRoutes exchanges only settings with authenticated discovery results.
func (s *Sender) SyncLANRoutes(ctx context.Context, peers []protocol.DeviceInfo) {
	s.syncLANRoutes(ctx, peers, false)
}

// SyncLANRoutesAndPresence also accepts an exact-ID, certificate-pinned ping for
// presence. A peer need not complete an unrelated route policy exchange.
func (s *Sender) SyncLANRoutesAndPresence(ctx context.Context, peers []protocol.DeviceInfo) []protocol.DeviceInfo {
	return s.syncLANRoutes(ctx, peers, true)
}

func (s *Sender) syncLANRoutes(ctx context.Context, peers []protocol.DeviceInfo, presence bool) []protocol.DeviceInfo {
	if s.store == nil || ctx.Err() != nil {
		return nil
	}
	cfg := s.getConfig()
	var wg sync.WaitGroup
	var mu sync.Mutex
	var confirmed []protocol.DeviceInfo
	for _, peer := range peers {
		if peer.DeviceID == "" || peer.DeviceID == cfg.DeviceID || cfg.Hidden(peer.DeviceID) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			addr := s.probeRouteIdentity(ctx, cfg, &peer, presence)
			if addr == "" && presence { // Legacy peers may omit the ID in ping.
				addr = s.probeRoute(ctx, cfg, &peer)
			} else if addr != "" && presence {
				checked := peer
				checked.LANAddrs = []string{addr}
				mu.Lock()
				confirmed = append(confirmed, checked)
				mu.Unlock()
				s.exchangeRoute(ctx, cfg, peer, addr)
				return
			}
			if addr != "" && s.exchangeRoute(ctx, cfg, peer, addr) {
				peer.LANAddrs = []string{addr}
				mu.Lock()
				confirmed = append(confirmed, peer)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return confirmed
}

// Use a single authentication snapshot for ping and exchange. A manually
// configured endpoint and all alternate addresses must use its saved pin.
func (s *Sender) probeRoute(ctx context.Context, cfg config.Config, peer *protocol.DeviceInfo) string {
	return s.probeRouteIdentity(ctx, cfg, peer, false)
}

func (s *Sender) probeRouteIdentity(ctx context.Context, cfg config.Config, peer *protocol.DeviceInfo, requireID bool) string {
	if ctx.Err() != nil || s.store != nil && !s.store.Get().SameRoutePeer(cfg, peer.DeviceID) {
		return ""
	}
	r := cfg.Routes[peer.DeviceID]
	if r.Address != "" {
		peer.LANCertFP = r.Fingerprint
		peer.LANAddrs = append(append([]string(nil), peer.LANAddrs...), r.Address)
	} else if peer.LANCertFP == "" {
		peer.LANCertFP = r.Fingerprint
	}
	probe := Sender{getConfig: func() config.Config { return cfg }, lanProbeTimeout: s.lanProbeTimeout}
	return probe.probeLANIdentity(ctx, *peer, requireID)
}

func (s *Sender) exchangeRoute(ctx context.Context, cfg config.Config, peer protocol.DeviceInfo, addr string) bool {
	policy, err := s.store.ExchangePolicy(ctx, cfg, peer.DeviceID, config.Policy{})
	if err != nil || policy.Mask == 0 {
		return false
	}
	msg := lan.PeerRoute{Device: cfg.DeviceID, Target: peer.DeviceID, Policy: policy}
	data, err := json.Marshal(msg)
	if err != nil {
		return false
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+addr+lan.PeerRoutePath, bytes.NewReader(data))
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("Content-Type", "application/json")
	client := newPinnedLANClient(peer.LANCertFP, time.Second)
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var reply lan.PeerRoute
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&reply) != nil ||
		reply.Device != peer.DeviceID || reply.Target != cfg.DeviceID || reply.Policy.Mask == 0 {
		return false
	}
	merged, err := s.store.ExchangePolicy(ctx, cfg, peer.DeviceID, reply.Policy)
	return err == nil && merged.Mask != 0
}

// ProbePinnedLAN returns the verified host:port and a client bound to the same
// certificate, including the user's manual pin. Only the ping races addresses.
// The caller must close idle connections after its single live request.
func ProbePinnedLAN(ctx context.Context, cfg config.Config, peer protocol.DeviceInfo) (string, *http.Client) {
	probe := Sender{lanProbeTimeout: time.Second}
	addr := probe.probeRoute(ctx, cfg, &peer)
	if addr == "" {
		return "", nil
	}
	return addr, newPinnedLANClient(peer.LANCertFP, 12*time.Second)
}

// Keep a successful ping even if an older peer doesn't implement route sync.
// Limit the optional server round trip so an unavailable server cannot stall LAN.
func (s *Sender) prepareRoute(ctx context.Context, cfg config.Config, target *protocol.DeviceInfo) string {
	var addr string
	// Control-plane exchange can enable LAN even if a stale local mask forbids file traffic.
	if s.store != nil || cfg.Allowed(target.DeviceID)&config.Local != 0 {
		addr = s.probeRoute(ctx, cfg, target)
	}
	if s.store != nil && (addr == "" || !s.exchangeRoute(ctx, cfg, *target, addr)) && cfg.ServerURL != "" {
		if _, err := s.store.ExchangePolicy(ctx, cfg, target.DeviceID, config.Policy{}); err != nil {
			return ""
		}
		syncCtx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
		defer cancel()
		_ = s.store.SyncRoutesFor(syncCtx, cfg)
	}
	if ctx.Err() != nil || s.store != nil && !s.store.Get().SameRoutePeer(cfg, target.DeviceID) {
		return ""
	}
	return addr
}

func routeRejected(err error) bool {
	var api *APIError
	return errors.Is(err, p2p.ErrRouteDisabled) || errors.As(err, &api) && api.Code == "ROUTE_DISABLED"
}

// A route rejection happens before the corresponding item is admitted. Keep
// the original batch ID and indices and never resend a confirmed sibling.
func (s *Sender) retryRoute(ctx context.Context, target protocol.DeviceInfo, batchID string, items []uploadItem) (PushResult, error) {
	var remaining []uploadItem
	var completedBytes int64
	for _, it := range items {
		switch it.task.State() {
		case transfer.Done:
			completedBytes += it.size
		case transfer.Cancelled, transfer.Failed:
		default:
			remaining = append(remaining, it)
		}
	}
	if len(remaining) == 0 {
		return PushResult{}, transfer.ErrCancelled
	}
	res, err := s.routeBatch(ctx, target, batchID, remaining)
	if err == nil {
		res.Count = len(items)
		res.Bytes += completedBytes
	}
	return res, err
}
