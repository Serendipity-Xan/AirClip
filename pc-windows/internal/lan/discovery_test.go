package lan

import (
	"context"
	"encoding/json"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

func TestLocalHintIPs(t *testing.T) {
	hints := []protocol.DeviceInfo{
		{LANAddrs: []string{"192.168.4.15:18443", "192.168.4.35:18443", "192.168.4.1:18443", "192.168.4.31:18443", "192.168.4.0:18443"}},
		{LANAddrs: []string{"router.local:18443", "192.168.4.6:0", "192.168.4.7:65536", "192.168.4.8", "[::1]:18443", "[::ffff:192.168.4.9]:18443"}},
		{LANAddrs: []string{"203.0.113.4:18443", "192.168.4.16:29200"}},
	}
	local := &net.IPNet{IP: net.IPv4(192, 168, 4, 1), Mask: net.CIDRMask(27, 32)}
	ips := localHintIPs(local, net.IPv4(192, 168, 4, 31), hints)
	if len(ips) != 2 || ips[0].String() != "192.168.4.15" || ips[1].String() != "192.168.4.16" {
		t.Fatalf("unexpected addresses on /27: %v", ips)
	}
	local.IP = net.IPv4(203, 0, 113, 1)
	if got := localHintIPs(local, net.IPv4(203, 0, 113, 31), hints); len(got) != 0 {
		t.Fatalf("non-private addresses used for hints: %v", got)
	}
}

func TestLiveDiscoveryCertificateConflict(t *testing.T) {
	pin := strings.Repeat("a", 64)
	for _, pins := range [][]string{{pin, strings.Repeat("b", 64), pin}, {pin, ""}, {"", pin}} {
		peers := make(map[string]*protocol.DeviceInfo)
		for _, p := range pins {
			mergeDiscoveryReply(peers, protocol.DiscoveryReply{DeviceID: "ambiguous", LANCertFP: p}, "127.0.0.1:1", 100)
		}
		for _, addr := range []string{"127.0.0.1:2", "127.0.0.1:2", "127.0.0.1:3"} {
			mergeDiscoveryReply(peers, protocol.DiscoveryReply{DeviceID: "stable", LANCertFP: strings.ToUpper(pin)}, addr, 100)
		}
		mergeDiscoveryReply(peers, protocol.DiscoveryReply{DeviceID: "stable", LANCertFP: pin, Name: "peer"}, "127.0.0.1:2", 101)
		got, conflicts := discoveryResults(peers)
		if !slices.Equal(conflicts, []string{"ambiguous"}) || len(got) != 1 || got[0].DeviceID != "stable" || got[0].Name != "peer" || got[0].LastSeen != 101 || got[0].LANCertFP != pin || !slices.Equal(got[0].LANAddrs, []string{"127.0.0.1:2", "127.0.0.1:3"}) {
			t.Fatal("conflicting pin survived or ordinary duplicate was lost")
		}
	}
}

const testDiscoveryToken = "discovery-test-group"

// Exercise real UDP and deadlines without sending any traffic off loopback.
func startLoopbackDiscovery(t *testing.T, ctx context.Context, window time.Duration) (*net.UDPConn, <-chan map[string]*protocol.DeviceInfo) {
	t.Helper()
	sock, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sock.Close() })
	if err := sock.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	targets := []*net.UDPAddr{sock.LocalAddr().(*net.UDPAddr)}
	done := make(chan map[string]*protocol.DeviceInfo, 1)
	go func() {
		done <- discoverAt(ctx, testDiscoveryToken, time.Now().Add(window), targets)
	}()
	return sock, done
}

func readDiscoveryRequest(t *testing.T, sock *net.UDPConn) (string, *net.UDPAddr) {
	t.Helper()
	buf := make([]byte, 2048)
	n, remote, err := sock.ReadFromUDP(buf)
	if err != nil {
		t.Fatal(err)
	}
	nonce, ok := VerifyDiscoverPacket(buf[:n], testDiscoveryToken)
	if !ok {
		t.Fatal("invalid discovery request")
	}
	return nonce, remote
}

func TestDiscoveryRetryRecoversMissedPhone(t *testing.T) {
	sock, done := startLoopbackDiscovery(t, t.Context(), 500*time.Millisecond)
	nonce, dst := readDiscoveryRequest(t, sock)
	fp := strings.Repeat("a", 64)
	send := func(id, platform, key, replyNonce string, port int) {
		t.Helper()
		cfg := config.Config{Token: key, DeviceID: id, DeviceName: id}
		reply := BuildDiscoveryReply(cfg, port, fp, replyNonce)
		reply.Platform = platform
		raw, err := json.Marshal(reply)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sock.WriteToUDP(raw, dst); err != nil {
			t.Fatal(err)
		}
	}
	// Only the PC replies to the first probe. An early reply must not suppress
	// another attempt to discover the phone, or disappear after the retry.
	send("pc", "windows", testDiscoveryToken, nonce, 18443)
	if next, remote := readDiscoveryRequest(t, sock); next != nonce || remote.String() != dst.String() {
		t.Fatal("retry must share the same socket and nonce")
	}
	send("wrong-group", "android", "other", nonce, 18443)
	send("stale", "android", testDiscoveryToken, "old", 18443)
	send("bad-port", "android", testDiscoveryToken, nonce, 65536)
	send("phone", "android", testDiscoveryToken, nonce, 19876)
	send("phone", "android", testDiscoveryToken, nonce, 19876)
	peers := <-done
	phone := peers["phone"]
	if len(peers) != 2 || peers["pc"] == nil || phone == nil || phone.Platform != "android" || phone.LANCertFP != fp || !phone.Online || phone.LastSeen <= 0 || !slices.Equal(phone.LANAddrs, []string{"127.0.0.1:19876"}) {
		t.Fatalf("unexpected discovery result: %v, phone=%+v", peers, phone)
	}
}

func TestDiscoveryCancellationStopsWaiting(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sock, done := startLoopbackDiscovery(t, ctx, 10*time.Second)
	readDiscoveryRequest(t, sock)
	cancel()
	select {
	case peers := <-done:
		if len(peers) != 0 {
			t.Fatalf("silent peer reported online: %v", peers)
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation did not interrupt the receive window")
	}
}
