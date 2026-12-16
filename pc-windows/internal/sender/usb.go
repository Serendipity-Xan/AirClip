package sender

import (
	"context"
	"errors"
	"strings"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

// When Windows loses a tethered interface, outstanding TCP writes can take
// much longer to time out than the change in the local routing table.
func (s *Sender) watchUSB(parent context.Context, addr string) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	go func() {
		tick := time.NewTicker(750 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if !s.isUSBPeer(addr) {
					cancel()
					return
				}
			}
		}
	}()
	return ctx, cancel
}

func (s *Sender) alternateLAN(ctx context.Context, cfg config.Config, target protocol.DeviceInfo, failed string) string {
	current := s.getConfig()
	if current.Token != cfg.Token || current.DeviceID != cfg.DeviceID || current.Hidden(target.DeviceID) || current.Allowed(target.DeviceID)&config.Local == 0 {
		return ""
	}
	probe := func(addrs []string) string {
		peer := target
		peer.LANAddrs = nil
		for _, addr := range addrs {
			addr = strings.TrimSpace(addr)
			if addr != failed && !s.isUSBPeer(addr) {
				peer.LANAddrs = append(peer.LANAddrs, addr)
			}
		}
		return s.probeLAN(ctx, peer)
	}
	if addr := probe(target.LANAddrs); addr != "" {
		return addr
	}
	// Wi-Fi may have come up only after tethering stopped. Keep the same pin.
	for _, peer := range s.discoverLAN(ctx, cfg.Token, 0, 400*time.Millisecond) {
		if peer.DeviceID == target.DeviceID && strings.EqualFold(peer.LANCertFP, target.LANCertFP) {
			return probe(peer.LANAddrs)
		}
	}
	return ""
}

func (s *Sender) confirmAfterUSB(ctx context.Context, cfg config.Config, target protocol.DeviceInfo, remaining []uploadItem) error {
	allowed := cfg.Allowed(target.DeviceID)
	if target.LANOnly || allowed&config.Relay == 0 && (allowed&config.Direct == 0 || !target.Online || s.disableP2P) {
		return errors.New("USB 连接中断，其他允许的通道均不可用")
	}
	for _, it := range remaining {
		if it.task.State() == transfer.Cancelled {
			continue
		}
		if it.task.ConfirmWAN(ctx) {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("USB 连接中断，未同意切换至公网，请恢复连接后重试")
	}
	return transfer.ErrCancelled
}
