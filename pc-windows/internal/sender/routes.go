package sender

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/p2p"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

// SyncLANRoutes exchanges only settings with authenticated discovery results.
// LAN file permissions do not apply to this endpoint. Return only peers that
// completed a pinned, identity-checked exchange (not just a successful ping).
func (s *Sender) SyncLANRoutes(ctx context.Context, peers []protocol.DeviceInfo) []protocol.DeviceInfo {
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
			if addr := s.probeRoute(ctx, cfg, &peer); addr != "" && s.exchangeRoute(ctx, cfg, peer, addr) {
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
	if ctx.Err() != nil || s.store != nil && !s.store.Get().SameRoutePeer(cfg, peer.DeviceID) {
		return ""
	}
	applyLANPin(cfg, peer)
	probe := Sender{getConfig: func() config.Config { return cfg }, lanProbeTimeout: s.lanProbeTimeout}
	return probe.probeLAN(ctx, *peer)
}

func applyLANPin(cfg config.Config, peer *protocol.DeviceInfo) {
	r := cfg.Routes[peer.DeviceID]
	if r.Address != "" {
		peer.LANCertFP = r.Fingerprint
		peer.LANAddrs = append(append([]string(nil), peer.LANAddrs...), r.Address)
	} else if peer.LANCertFP == "" {
		peer.LANCertFP = r.Fingerprint
	}
}

// ProbeLiveLAN requires an exact identity before a read. An omitted capability
// is unknown. The caller owns the start deadline and the idle read timeout.
func ProbeLiveLAN(ctx context.Context, cfg config.Config, peer protocol.DeviceInfo) (string, *http.Client, *bool) {
	applyLANPin(cfg, &peer)
	// Discovered endpoints must be literal local addresses. A user-configured
	// virtual LAN endpoint is still bound to the manual certificate pin.
	var addresses []string
	for _, raw := range peer.LANAddrs {
		if liveLANAddress(raw, cfg.Routes[peer.DeviceID].Address) {
			addresses = append(addresses, raw)
		}
	}
	peer.LANAddrs = addresses
	probe := Sender{getConfig: func() config.Config { return cfg }, lanProbeTimeout: time.Second}
	result := probe.probeLANDetails(ctx, peer, true)
	if result.addr == "" {
		return "", nil, nil
	}
	client := newPinnedLANClient(peer.LANCertFP, 15*time.Second)
	client.Timeout = 0
	return result.addr, client, result.pull
}

func liveLANAddress(raw, manual string) bool {
	ap, err := netip.ParseAddrPort(raw)
	if err != nil || ap.Port() == 0 || ap.Addr().Zone() != "" {
		return false
	}
	ip := ap.Addr().Unmap()
	return ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || raw == manual && ip.IsGlobalUnicast()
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
