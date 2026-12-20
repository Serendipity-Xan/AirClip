package lan

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

const (
	DefaultDiscoveryPort = 18444
	DiscoverPrefix       = "AIRCLIP_DISCOVER_V1"
)

// ComputeDiscoverHMAC computes hmac_sha256_hex(token, "discover:" + nonceHex).
func ComputeDiscoverHMAC(token, nonceHex string) string {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte("discover:" + nonceHex))
	return hex.EncodeToString(mac.Sum(nil))
}

// ComputeReplySig computes hmac_sha256_hex(token, "reply:" + nonceHex + ":" + deviceID + ":" + certFP).
func ComputeReplySig(token, nonceHex, deviceID, certFP string) string {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte("reply:" + nonceHex + ":" + deviceID + ":" + certFP))
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyReplySig validates a DiscoveryReply signature in constant time.
func VerifyReplySig(token, nonceHex, deviceID, certFP, gotSig string) bool {
	if token == "" || nonceHex == "" || deviceID == "" {
		return false
	}
	gotHex := strings.ToLower(strings.TrimSpace(gotSig))
	if len(gotHex) != 64 {
		return false
	}
	gotMAC, err := hex.DecodeString(gotHex)
	if err != nil {
		return false
	}
	expectedMAC, _ := hex.DecodeString(ComputeReplySig(token, nonceHex, deviceID, certFP))
	return hmac.Equal(gotMAC, expectedMAC)
}

// DiscoverPeers actively probes LAN peers on UDP port (default 18444) by sending
// AIRCLIP_DISCOVER_V1:<nonce>:<hmac> to 255.255.255.255 and all local IPv4 subnet
// broadcast addresses, verifies each reply's nonce and HMAC signature in constant time,
// and returns discovered DeviceInfo entries. Callers should filter out their own DeviceID.
func DiscoverPeers(ctx context.Context, token string, port int, timeout time.Duration) []protocol.DeviceInfo {
	return DiscoverPeersWithHints(ctx, token, port, timeout, nil)
}

// DiscoverPeersWithHints also sends the discovery packet directly to recently
// discovered group members on local private subnets where Wi-Fi may suppress
// broadcasts. Hints are destinations only; every result needs a fresh reply.
func DiscoverPeersWithHints(ctx context.Context, token string, port int, timeout time.Duration, hints []protocol.DeviceInfo) []protocol.DeviceInfo {
	peers, _ := discoverPeers(ctx, token, port, timeout, hints)
	return peers
}

// DiscoverPeersForCache also reports conflicting identities. Callers must
// invalidate their hints for those IDs instead of treating them as UDP loss.
func DiscoverPeersForCache(ctx context.Context, token string, port int, timeout time.Duration) ([]protocol.DeviceInfo, []string) {
	return discoverPeers(ctx, token, port, timeout, nil)
}

func discoverPeers(ctx context.Context, token string, port int, timeout time.Duration, hints []protocol.DeviceInfo) ([]protocol.DeviceInfo, []string) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, nil
	}
	if port <= 0 || port > 65535 {
		port = DefaultDiscoveryPort
	}
	if timeout <= 0 {
		timeout = 500 * time.Millisecond
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return nil, nil
	}

	deadline := time.Now().Add(timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	targets := discoveryTargetAddrs(port, hints)
	return discoveryResults(discoverAt(ctx, token, deadline, targets))
}

func discoveryResults(peersByID map[string]*protocol.DeviceInfo) ([]protocol.DeviceInfo, []string) {
	out := make([]protocol.DeviceInfo, 0, len(peersByID))
	var conflicts []string
	for id, p := range peersByID {
		if p == nil {
			conflicts = append(conflicts, id)
			continue
		}
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].DeviceID < out[j].DeviceID
	})
	return out, conflicts
}

func discoverAt(ctx context.Context, token string, deadline time.Time, targets []*net.UDPAddr) map[string]*protocol.DeviceInfo {
	var nonceBytes [8]byte
	if _, err := rand.Read(nonceBytes[:]); err != nil {
		return nil
	}
	nonceHex := hex.EncodeToString(nonceBytes[:])
	packet := []byte(fmt.Sprintf("%s:%s:%s", DiscoverPrefix, nonceHex, ComputeDiscoverHMAC(token, nonceHex)))

	conn, err := net.ListenPacket("udp4", ":0")
	if err != nil {
		return nil
	}
	defer conn.Close()

	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	// A peer (including this device) replying immediately says nothing about
	// the others. Retry once halfway through the same receive window, keeping
	// the socket and nonce so late replies from the first send still count.
	now := time.Now()
	if !now.Before(deadline) || conn.SetWriteDeadline(deadline) != nil {
		return nil
	}
	send := func(until time.Time) bool {
		if ctx.Err() != nil || conn.SetReadDeadline(until) != nil {
			return false
		}
		for _, target := range targets {
			_, _ = conn.WriteTo(packet, target)
		}
		return true
	}
	if !send(now.Add(deadline.Sub(now) / 2)) {
		return nil
	}
	retried := false

	peersByID := make(map[string]*protocol.DeviceInfo)
	buf := make([]byte, 4096)
	for {
		n, remoteAddr, err := conn.ReadFrom(buf)
		if err != nil {
			if !retried && errors.Is(err, os.ErrDeadlineExceeded) && time.Now().Before(deadline) && send(deadline) {
				retried = true
				continue
			}
			break
		}
		var reply protocol.DiscoveryReply
		if err := json.Unmarshal(buf[:n], &reply); err != nil {
			continue
		}
		reply.DeviceID = strings.TrimSpace(reply.DeviceID)
		if reply.DeviceID == "" || reply.LANPort <= 0 || reply.LANPort > 65535 {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(reply.Nonce), []byte(nonceHex)) != 1 {
			continue
		}
		if !VerifyReplySig(token, nonceHex, reply.DeviceID, reply.LANCertFP, reply.Sig) {
			continue
		}

		remoteIP := extractRemoteIPv4(remoteAddr)
		if remoteIP == "" {
			continue
		}
		lanAddr := net.JoinHostPort(remoteIP, strconv.Itoa(reply.LANPort))
		mergeDiscoveryReply(peersByID, reply, lanAddr, time.Now().Unix())
		// Include retry time, but never the rest of the receive window.
		if peer := peersByID[reply.DeviceID]; peer != nil && peer.LANDiscovery == 0 {
			peer.LANDiscovery = time.Since(now)
		}
	}

	return peersByID
}

// Only merge addresses for the same authenticated identity and certificate.
// A nil entry quarantines the ID until the end of this nonce's receive window.
func mergeDiscoveryReply(peers map[string]*protocol.DeviceInfo, reply protocol.DiscoveryReply, addr string, now int64) {
	id := reply.DeviceID
	pin := strings.ToLower(strings.TrimSpace(reply.LANCertFP))
	name := strings.TrimSpace(reply.Name)
	if existing, ok := peers[id]; ok {
		if existing == nil || existing.LANCertFP != pin {
			peers[id] = nil
			return
		}
		existing.LANAddrs = appendUniqueLANAddr(existing.LANAddrs, addr)
		if (existing.Name == "" || existing.Name == id) && name != "" {
			existing.Name = name
		}
		existing.LastSeen = now
		return
	}
	if name == "" {
		name = id
	}
	peers[id] = &protocol.DeviceInfo{
		DeviceID: id, Name: name, Platform: strings.TrimSpace(reply.Platform), Online: true,
		LANAddrs: []string{addr}, LANCertFP: pin, LastSeen: now,
	}
}

func discoveryTargetAddrs(port int, hints []protocol.DeviceInfo) []*net.UDPAddr {
	seen := make(map[string]struct{})
	var out []*net.UDPAddr
	addIP := func(ip net.IP) {
		ip4 := ip.To4()
		if ip4 == nil {
			return
		}
		key := ip4.String()
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, &net.UDPAddr{IP: append(net.IP(nil), ip4...), Port: port})
	}

	addIP(net.IPv4bcast)
	visitDiscoveryNetworks(func(local *net.IPNet, broadcast net.IP) {
		for _, ip := range localHintIPs(local, broadcast, hints) {
			addIP(ip)
		}
		if !broadcast.Equal(local.IP) {
			addIP(broadcast)
		}
	})
	addIP(net.IPv4(127, 0, 0, 1))
	return out
}

// LocalHintIPs applies the same on-link checks to HTTPS rediscovery as UDP.
// Do not contact a stale endpoint via the default route after a network change.
func LocalHintIPs(hints []protocol.DeviceInfo) map[string]bool {
	allowed := make(map[string]bool)
	visitDiscoveryNetworks(func(local *net.IPNet, broadcast net.IP) {
		for _, ip := range localHintIPs(local, broadcast, hints) {
			allowed[ip.String()] = true
		}
	})
	return allowed
}

func visitDiscoveryNetworks(visit func(*net.IPNet, net.IP)) {
	if ifaces, err := net.Interfaces(); err == nil {
		for _, iface := range ifaces {
			if iface.Flags&net.FlagUp == 0 ||
				iface.Flags&net.FlagLoopback != 0 ||
				iface.Flags&net.FlagPointToPoint != 0 ||
				isVirtualAdapterName(iface.Name) {
				continue
			}
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, addr := range addrs {
				ipNet, ok := addr.(*net.IPNet)
				if !ok {
					continue
				}
				ip4 := ipNet.IP.To4()
				if ip4 == nil || !isUsableLANIPv4(ip4) || len(ipNet.Mask) != net.IPv4len {
					continue
				}
				bcast := make(net.IP, net.IPv4len)
				for i := 0; i < net.IPv4len; i++ {
					bcast[i] = ip4[i] | ^ipNet.Mask[i]
				}
				visit(ipNet, bcast)
			}
		}
	}
}

// Only use literal, on-link private IPv4 addresses. The advertised HTTPS
// port is unrelated to the UDP port and must never be used for discovery.
func localHintIPs(local *net.IPNet, broadcast net.IP, hints []protocol.DeviceInfo) []net.IP {
	var out []net.IP
	network := local.IP.Mask(local.Mask)
	for _, peer := range hints {
		for _, addr := range peer.LANAddrs {
			ap, err := netip.ParseAddrPort(addr)
			if err != nil || ap.Port() == 0 || !ap.Addr().Is4() || !ap.Addr().IsPrivate() {
				continue
			}
			ip := net.IP(ap.Addr().AsSlice())
			if local.Contains(ip) && !ip.Equal(local.IP) && !ip.Equal(network) && !ip.Equal(broadcast) {
				out = append(out, ip)
			}
		}
	}
	return out
}

func extractRemoteIPv4(addr net.Addr) string {
	if addr == nil {
		return ""
	}
	if udpAddr, ok := addr.(*net.UDPAddr); ok && udpAddr.IP != nil {
		if ip4 := udpAddr.IP.To4(); ip4 != nil {
			return ip4.String()
		}
		return udpAddr.IP.String()
	}
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil {
		return ""
	}
	return host
}

func appendUniqueLANAddr(addrs []string, candidate string) []string {
	for _, a := range addrs {
		if a == candidate {
			return addrs
		}
	}
	// Prefer non-loopback LAN addresses before loopback addresses.
	host, _, err := net.SplitHostPort(candidate)
	if err == nil {
		if ip := net.ParseIP(host); ip != nil && !ip.IsLoopback() {
			return append([]string{candidate}, addrs...)
		}
	}
	return append(addrs, candidate)
}

// VerifyDiscoverPacket validates an incoming UDP discovery payload:
// AIRCLIP_DISCOVER_V1:<nonce_hex>:<hmac_sha256_hex(token, "discover:" + nonce_hex)>
func VerifyDiscoverPacket(payload []byte, token string) (string, bool) {
	if token == "" {
		return "", false
	}
	text := strings.TrimSpace(string(payload))
	parts := strings.Split(text, ":")
	if len(parts) != 3 {
		return "", false
	}
	if parts[0] != DiscoverPrefix {
		return "", false
	}
	nonceHex := strings.TrimSpace(parts[1])
	gotHex := strings.ToLower(strings.TrimSpace(parts[2]))
	if nonceHex == "" || len(gotHex) != 64 {
		return "", false
	}
	gotMAC, err := hex.DecodeString(gotHex)
	if err != nil {
		return "", false
	}
	expectedMAC, _ := hex.DecodeString(ComputeDiscoverHMAC(token, nonceHex))
	if !hmac.Equal(gotMAC, expectedMAC) {
		return "", false
	}
	return nonceHex, true
}

// BuildDiscoveryReply builds the signed JSON response per PROTOCOL.md section 5.2.
func BuildDiscoveryReply(cfg config.Config, lanPort int, certFP string, nonceHex string) protocol.DiscoveryReply {
	return protocol.DiscoveryReply{
		DeviceID:  cfg.DeviceID,
		Name:      cfg.DeviceName,
		Platform:  protocol.LocalPlatform(),
		LANPort:   lanPort,
		LANCertFP: certFP,
		Nonce:     nonceHex,
		Sig:       ComputeReplySig(cfg.Token, nonceHex, cfg.DeviceID, certFP),
	}
}

// DiscoveryResponder listens on UDP 18444 and answers authenticated AirClip LAN discovery probes.
type DiscoveryResponder struct {
	conn      net.PacketConn
	getConfig func() config.Config
	getPort   func() int
	certFP    string

	closeOnce sync.Once
	wg        sync.WaitGroup
}

// StartDiscoveryResponder binds udp4 on listenAddr (e.g. ":18444") and begins serving.
func StartDiscoveryResponder(listenAddr string, getConfig func() config.Config, getPort func() int, certFP string) (*DiscoveryResponder, error) {
	conn, err := net.ListenPacket("udp4", listenAddr)
	if err != nil {
		return nil, fmt.Errorf("listen UDP discovery on %s: %w", listenAddr, err)
	}
	d := &DiscoveryResponder{
		conn:      conn,
		getConfig: getConfig,
		getPort:   getPort,
		certFP:    certFP,
	}
	d.wg.Add(1)
	go d.serve()
	return d, nil
}

// Addr returns the local bound UDP address.
func (d *DiscoveryResponder) Addr() net.Addr {
	return d.conn.LocalAddr()
}

func (d *DiscoveryResponder) serve() {
	defer d.wg.Done()
	buf := make([]byte, 2048)
	for {
		n, remoteAddr, err := d.conn.ReadFrom(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		cfg := d.getConfig()
		nonce, ok := VerifyDiscoverPacket(buf[:n], cfg.Token)
		if !ok {
			continue
		}
		reply := BuildDiscoveryReply(cfg, d.getPort(), d.certFP, nonce)
		raw, err := json.Marshal(reply)
		if err != nil {
			continue
		}
		_, _ = d.conn.WriteTo(raw, remoteAddr)
	}
}

// Close stops the UDP discovery responder.
func (d *DiscoveryResponder) Close() error {
	var err error
	d.closeOnce.Do(func() {
		err = d.conn.Close()
		d.wg.Wait()
	})
	return err
}
