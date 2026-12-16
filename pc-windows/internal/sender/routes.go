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
// LAN file permissions do not apply to this endpoint.
func (s *Sender) SyncLANRoutes(ctx context.Context, peers []protocol.DeviceInfo) {
	if s.store == nil {
		return
	}
	cfg := s.getConfig()
	var wg sync.WaitGroup
	for _, peer := range peers {
		if peer.DeviceID == "" || peer.DeviceID == cfg.DeviceID || cfg.Hidden(peer.DeviceID) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if addr := s.probeLAN(ctx, peer); addr != "" {
				s.exchangeRoute(ctx, cfg, peer, addr)
			}
		}()
	}
	wg.Wait()
}

func (s *Sender) exchangeRoute(ctx context.Context, cfg config.Config, peer protocol.DeviceInfo, addr string) bool {
	msg := lan.PeerRoute{Device: cfg.DeviceID, Target: peer.DeviceID, Policy: s.store.PeerPolicy(peer.DeviceID)}
	data, err := json.Marshal(msg)
	if err != nil || msg.Policy.Mask == 0 {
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
	current := s.getConfig()
	return current.DeviceID == cfg.DeviceID && current.Token == cfg.Token && s.store.MergePolicy(peer.DeviceID, reply.Policy) == nil
}

// Keep a successful ping even if an older peer doesn't implement route sync.
// Limit the optional server round trip so an unavailable server cannot stall LAN.
func (s *Sender) prepareRoute(ctx context.Context, cfg config.Config, target *protocol.DeviceInfo) (string, bool) {
	policy := cfg.Routes[target.DeviceID]
	if target.LANCertFP == "" {
		target.LANCertFP = policy.Fingerprint
	}
	var addr string
	var usb bool
	// Control-plane exchange can enable LAN even if a stale local mask forbids file traffic.
	if s.store != nil || cfg.Allowed(target.DeviceID)&config.Local != 0 {
		if policy.Address != "" {
			// Probe saved and discovered addresses in the same timeout window.
			target.LANAddrs = append(append([]string(nil), target.LANAddrs...), policy.Address)
		}
		addr, usb = s.probeLANRoute(ctx, *target)
	}
	if s.store != nil && (addr == "" || !s.exchangeRoute(ctx, cfg, *target, addr)) && cfg.ServerURL != "" {
		s.store.PeerPolicy(target.DeviceID)
		syncCtx, cancel := context.WithTimeout(ctx, 800*time.Millisecond)
		defer cancel()
		_ = s.store.SyncRoutes(syncCtx)
	}
	return addr, usb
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
