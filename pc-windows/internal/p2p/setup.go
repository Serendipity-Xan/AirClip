package p2p

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"time"
)

// Never surface raw HTTP or transfer errors containing URLs or filenames.
var (
	ErrNoCandidates     = errors.New("未获取到本机 UDP 候选地址")
	ErrNoPeerCandidates = errors.New("对端未返回可用的 UDP 候选地址")
	ErrTargetOffline    = errors.New("目标设备离线")
	ErrOfferTimeout     = errors.New("P2P 信令应答超时")
	ErrOffer            = errors.New("P2P 信令协商失败")
	ErrPunchTimeout     = errors.New("UDP 打洞超时")
	ErrNoPunchAck       = errors.New("已收到 UDP 探测，等待双向确认超时")
	ErrNoPublicPath     = errors.New("UDP 打洞超时，双方缺少可配对的公网地址")
	ErrSocket           = errors.New("P2P UDP 套接字不可用")
	ErrTransfer         = errors.New("P2P 直连后传输中断")
	ErrStartAck         = errors.New("P2P 文件开始确认超时")
	ErrFirstAck         = errors.New("P2P 首个数据确认超时")
	ErrRejected         = errors.New("对方未能接收 P2P 文件，未转中转")
	ErrAnswer           = errors.New("P2P 信令应答发送失败")
)

func FailureReason(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, ErrDeliveryUnconfirmed) {
		return "P2P 最终回执未确认，请先核对收件"
	}
	for _, reason := range []error{ErrRouteDisabled, ErrTargetOffline, ErrNoCandidates, ErrNoPeerCandidates, ErrNoPublicPath, ErrNoPunchAck, ErrPunchTimeout, ErrOfferTimeout, ErrOffer, ErrAnswer, ErrSocket, ErrStartAck, ErrFirstAck, ErrRejected, ErrTransfer} {
		if errors.Is(err, reason) {
			return reason.Error()
		}
	}
	return "P2P 直连失败"
}

func offerFailure(err error) error {
	var networkError net.Error
	switch {
	case errors.Is(err, ErrRouteDisabled), errors.Is(err, ErrTargetOffline), errors.Is(err, ErrOfferTimeout), errors.Is(err, context.Canceled):
		return err
	case errors.As(err, &networkError) && networkError.Timeout():
		return errors.Join(ErrOfferTimeout, err)
	default:
		return errors.Join(ErrOffer, err)
	}
}

// Never cache mapped addresses (each transfer binds a fresh UDP socket) or skip a route.
type peerKey struct{ server, from, to string }
type retryHistory struct {
	sync.Mutex
	failed map[peerKey]time.Time
}

var recentFailures retryHistory

func (h *retryHistory) recent(peer peerKey, now time.Time) bool {
	h.Lock()
	defer h.Unlock()
	return now.Before(h.failed[peer])
}

func (h *retryHistory) record(peer peerKey, now time.Time, err error) {
	h.Lock()
	defer h.Unlock()
	if err == nil {
		delete(h.failed, peer)
	} else if errors.Is(err, ErrPunchTimeout) || errors.Is(err, ErrOfferTimeout) {
		if h.failed == nil || len(h.failed) >= 64 {
			h.failed = make(map[peerKey]time.Time)
		}
		// Keep the original expiry even on continuous retries.
		if !now.Before(h.failed[peer]) {
			h.failed[peer] = now.Add(30 * time.Second)
		}
	}
}

func publicFamilies(candidates []string) int {
	var families int
	for _, addr := range resolveCandidateAddrs(candidates) {
		ip := addr.AddrPort().Addr().Unmap()
		if ip.Is4() && ip.IsGlobalUnicast() && !ip.IsPrivate() && !carrierNAT.Contains(ip) {
			families |= 1
		} else if globalV6.Contains(ip) {
			families |= 2
		}
	}
	return families
}

var (
	globalV6   = netip.MustParsePrefix("2000::/3")
	carrierNAT = netip.MustParsePrefix("100.64.0.0/10")
)

// Never advertise link-local addresses or interface zone names.
func localIPv6Candidates(port int) []string {
	var candidates []string
	addrs, _ := net.InterfaceAddrs()
	for _, addr := range addrs {
		n, ok := addr.(*net.IPNet)
		if !ok {
			continue
		}
		ip, ok := netip.AddrFromSlice(n.IP)
		if ok && globalV6.Contains(ip) {
			candidates = append(candidates, netip.AddrPortFrom(ip, uint16(port)).String())
		}
	}
	return candidates
}
