package p2p

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"net"
	"strconv"
	"sync"
	"time"

	"airclip/pc-windows/internal/lan"
)

const (
	stunMagicCookie        = 0x2112A442
	stunBindingRequestType = 0x0001
	stunBindingSuccessType = 0x0101
	stunAttrMappedAddr     = 0x0001
	stunAttrXORMappedAddr  = 0x0020
	stunHeaderSize         = 20

	// DefaultSTUNTimeout is the maximum time spent waiting for STUN Binding Responses.
	DefaultSTUNTimeout = 600 * time.Millisecond
)

// DefaultSTUNServers lists domestic China STUN servers per P2P_PROTOCOL.md section 2.1.
var DefaultSTUNServers = []string{
	"stun.miwifi.com:3478",
	"stun.chat.bilibili.com:3478",
	"stun.hitv.com:3478",
}

// BuildSTUNBindingRequest constructs a 20-byte RFC 5389 STUN Binding Request.
func BuildSTUNBindingRequest(txID [12]byte) [stunHeaderSize]byte {
	var pkt [stunHeaderSize]byte
	binary.BigEndian.PutUint16(pkt[0:2], stunBindingRequestType)
	binary.BigEndian.PutUint16(pkt[2:4], 0)
	binary.BigEndian.PutUint32(pkt[4:8], stunMagicCookie)
	copy(pkt[8:20], txID[:])
	return pkt
}

// ParseSTUNBindingResponse parses an RFC 5389 STUN Binding Success Response and extracts the mapped IPv4 or IPv6 endpoint.
// It prefers XOR-MAPPED-ADDRESS (0x0020) and falls back to MAPPED-ADDRESS (0x0001).
func ParseSTUNBindingResponse(pkt []byte, expectedTxID [12]byte) (string, bool) {
	if len(pkt) < stunHeaderSize {
		return "", false
	}
	if binary.BigEndian.Uint16(pkt[0:2]) != stunBindingSuccessType {
		return "", false
	}
	if binary.BigEndian.Uint32(pkt[4:8]) != stunMagicCookie {
		return "", false
	}
	for i := 0; i < 12; i++ {
		if pkt[8+i] != expectedTxID[i] {
			return "", false
		}
	}
	msgLen := int(binary.BigEndian.Uint16(pkt[2:4]))
	end := stunHeaderSize + msgLen
	if end > len(pkt) {
		return "", false
	}

	var fallback string
	offset := stunHeaderSize
	for offset+4 <= end {
		attrType := binary.BigEndian.Uint16(pkt[offset : offset+2])
		attrLen := int(binary.BigEndian.Uint16(pkt[offset+2 : offset+4]))
		valStart := offset + 4
		valEnd := valStart + attrLen
		if valEnd > end {
			break
		}
		val := pkt[valStart:valEnd]

		if attrLen == 20 && val[1] == 2 && (attrType == stunAttrMappedAddr || attrType == stunAttrXORMappedAddr) {
			port := binary.BigEndian.Uint16(val[2:4])
			ip := append(net.IP(nil), val[4:]...)
			if attrType == stunAttrXORMappedAddr {
				port ^= uint16(stunMagicCookie >> 16)
				// RFC 5389 section 15.2 uses the cookie followed by the transaction ID.
				for i := range ip {
					ip[i] ^= pkt[4+i]
				}
			}
			addr := net.JoinHostPort(ip.String(), strconv.Itoa(int(port)))
			if port != 0 && publicFamilies([]string{addr}) == 2 {
				if attrType == stunAttrXORMappedAddr {
					return addr, true
				}
				fallback = addr
			}
		}
		switch attrType {
		case stunAttrXORMappedAddr:
			if attrLen >= 8 && val[1] == 0x01 { // IPv4
				port := binary.BigEndian.Uint16(val[2:4]) ^ uint16(stunMagicCookie>>16)
				ip := net.IPv4(
					val[4]^0x21,
					val[5]^0x12,
					val[6]^0xA4,
					val[7]^0x42,
				)
				if port > 0 && !ip.IsUnspecified() {
					return net.JoinHostPort(ip.String(), strconv.Itoa(int(port))), true
				}
			}
		case stunAttrMappedAddr:
			if attrLen >= 8 && val[1] == 0x01 { // IPv4
				port := binary.BigEndian.Uint16(val[2:4])
				ip := net.IPv4(val[4], val[5], val[6], val[7])
				if port > 0 && !ip.IsUnspecified() {
					fallback = net.JoinHostPort(ip.String(), strconv.Itoa(int(port)))
				}
			}
		}

		// Attributes are padded to 4-byte boundaries in RFC 5389.
		paddedLen := (attrLen + 3) &^ 3
		offset = valStart + paddedLen
	}

	if fallback != "" {
		return fallback, true
	}
	return "", false
}

// DiscoverCandidates queries stunServers concurrently using the already-bound UDP socket conn
// (so the NAT mapped port matches the exact socket used for punching), then combines
// deduplicated public STUN mappings with LAN IPv4 and native public IPv6 candidates.
// If stunServers is nil, DefaultSTUNServers is used; pass an empty non-nil slice to skip STUN.
func DiscoverCandidates(ctx context.Context, conn *net.UDPConn, stunServers []string, timeout time.Duration, includeLoopback bool) []string {
	if timeout <= 0 {
		timeout = DefaultSTUNTimeout
	}
	if stunServers == nil {
		stunServers = DefaultSTUNServers
	}

	var publicAddrs []string
	if len(stunServers) > 0 && conn != nil {
		publicAddrs = querySTUNServers(ctx, conn, stunServers, timeout)
	}

	seen := make(map[string]struct{}, len(publicAddrs)+8)
	out := make([]string, 0, len(publicAddrs)+8)
	add := func(addr string) {
		if addr == "" {
			return
		}
		if _, dup := seen[addr]; dup {
			return
		}
		seen[addr] = struct{}{}
		out = append(out, addr)
	}

	for _, addr := range publicAddrs {
		add(addr)
	}

	if conn != nil {
		if laddr, ok := conn.LocalAddr().(*net.UDPAddr); ok && laddr.Port > 0 {
			portStr := strconv.Itoa(laddr.Port)
			if includeLoopback {
				add(net.JoinHostPort("127.0.0.1", portStr))
			}
			if laddr.IP.To4() == nil {
				if includeLoopback {
					add(net.JoinHostPort("::1", portStr))
				}
				for _, addr := range localIPv6Candidates(laddr.Port) {
					add(addr)
				}
			}
			for _, ip := range lan.ListLocalIPv4s() {
				add(net.JoinHostPort(ip, portStr))
			}
		}
	}

	return out
}

func querySTUNServers(ctx context.Context, conn *net.UDPConn, servers []string, timeout time.Duration) []string {
	deadline := time.Now().Add(timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	resolveCtx, cancelResolve := context.WithDeadline(ctx, deadline)
	defer cancelResolve()

	var txMu sync.Mutex
	var resolving int
	pending := make(map[[12]byte]*net.UDPAddr, len(servers))
	for _, srv := range servers {
		host, portStr, err := net.SplitHostPort(srv)
		if err != nil {
			continue
		}
		port, err := strconv.Atoi(portStr)
		if err != nil || port <= 0 || port > 65535 {
			continue
		}

		// Resolve the two families independently. A slow AAAA lookup must not
		// hold back the IPv4 query. Cap work per server and family.
		for _, network := range []string{"ip4", "ip6"} {
			if network == "ip6" && conn.LocalAddr().(*net.UDPAddr).IP.To4() != nil {
				continue
			}
			if literal := net.ParseIP(host); literal != nil && (literal.To4() != nil) != (network == "ip4") {
				continue
			}
			txMu.Lock()
			resolving++
			txMu.Unlock()
			go func(network, host string, port int) {
				ips, _ := net.DefaultResolver.LookupIP(resolveCtx, network, host)
				txMu.Lock()
				defer txMu.Unlock()
				resolving--
				for _, ip := range ips[:min(2, len(ips))] {
					if resolveCtx.Err() != nil {
						return
					}
					var tx [12]byte
					if _, err := rand.Read(tx[:]); err != nil {
						return
					}
					req := BuildSTUNBindingRequest(tx)
					target := &net.UDPAddr{IP: ip, Port: port}
					if _, err := conn.WriteToUDP(req[:], target); err == nil {
						pending[tx] = target
					}
				}
			}(network, host, port)
		}
	}

	// Bound reads also check context cancellation every 80ms.
	defer conn.SetReadDeadline(time.Time{})
	retryAt := time.Now().Add(180 * time.Millisecond)

	var results []string
	seen := make(map[string]struct{}, len(servers))
	buf := make([]byte, 1500)
	var firstReplyAt time.Time

	for {
		if ctx.Err() != nil {
			break
		}
		now := time.Now()
		effectiveDeadline := deadline
		if !firstReplyAt.IsZero() {
			grace := firstReplyAt.Add(150 * time.Millisecond)
			if grace.Before(effectiveDeadline) {
				effectiveDeadline = grace
			}
		}
		if !now.Before(effectiveDeadline) {
			break
		}

		// Retry pending requests even if another server returned a private mapping.
		txMu.Lock()
		remaining := len(pending) + resolving
		if !retryAt.IsZero() && !now.Before(retryAt) {
			for tx, addr := range pending {
				if addr != nil {
					req := BuildSTUNBindingRequest(tx)
					_, _ = conn.WriteToUDP(req[:], addr)
				}
			}
			retryAt = time.Time{}
		}
		txMu.Unlock()
		if remaining == 0 {
			break
		}

		readCap := effectiveDeadline
		if capTime := now.Add(80 * time.Millisecond); capTime.Before(readCap) {
			readCap = capTime
		}
		_ = conn.SetReadDeadline(readCap)
		n, source, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			break
		}
		if n < stunHeaderSize {
			continue
		}

		var gotTx [12]byte
		copy(gotTx[:], buf[8:20])

		txMu.Lock()
		target := pending[gotTx]
		txMu.Unlock()
		if target == nil || target.Port != source.Port || !target.IP.Equal(source.IP) {
			continue
		}

		if mapped, ok := ParseSTUNBindingResponse(buf[:n], gotTx); ok {
			txMu.Lock()
			delete(pending, gotTx)
			remaining := len(pending) + resolving
			txMu.Unlock()

			if _, dup := seen[mapped]; !dup {
				seen[mapped] = struct{}{}
				results = append(results, mapped)
			}
			if firstReplyAt.IsZero() && publicFamilies([]string{mapped}) == 1 {
				firstReplyAt = time.Now()
			}
			if remaining == 0 {
				return results
			}
		}
	}

	return results
}
