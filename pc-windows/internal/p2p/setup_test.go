package p2p

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"airclip/pc-windows/internal/protocol"
)

func TestCandidateFamilies(t *testing.T) {
	private := []string{"100.64.128.5:6000", "10.0.0.1:1", "192.168.1.1:80", "[fd00::1]:6060"}
	if publicFamilies(private) != 0 {
		t.Fatal("private/CGNAT addresses treated as public")
	}
	mixed := []string{"[2001:db8::1]:54321", "203.0.113.10:1234", "[2001:db8:0::1]:54321", "host.invalid:2", "[::]:1234", "[fe80::1%4]:5", "0.0.0.0:4", "[ff02::1]:7"}
	if got := resolveCandidateAddrs(mixed); len(got) != 2 || publicFamilies(mixed) != 3 {
		t.Fatalf("bad dual-stack candidates: %v", got)
	}
}

func TestBoundSocketSupportsBothFamilies(t *testing.T) {
	conn, err := bindTunedUDP()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, host := range []string{"127.0.0.1", "::1"} {
		t.Run(host, func(t *testing.T) {
			if host == "::1" && conn.LocalAddr().(*net.UDPAddr).IP.To4() != nil {
				t.Skip("IPv4-only host")
			}
			dst := &net.UDPAddr{IP: net.ParseIP(host), Port: conn.LocalAddr().(*net.UDPAddr).Port}
			if _, err := conn.WriteToUDP([]byte("ok"), dst); err != nil {
				t.Fatal(err)
			}
			buf := make([]byte, 8)
			_ = conn.SetReadDeadline(time.Now().Add(time.Second))
			n, from, err := conn.ReadFromUDP(buf)
			if err != nil || !dst.IP.Equal(from.IP) || string(buf[:n]) != "ok" {
				t.Fatalf("UDP round trip got %v %v", from, err)
			}
		})
	}
}

func TestOfferFailures(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
		want   error
	}{
		{409, "TARGET_OFFLINE", ErrTargetOffline}, {409, "BAD_REQUEST", ErrOffer}, {409, "ROUTE_DISABLED", ErrRouteDisabled},
		{504, "P2P_TIMEOUT", ErrOfferTimeout}, {200, "", ErrOffer},
		{403, "TARGET_OFFLINE", ErrOffer}, {500, "P2P_TIMEOUT", ErrOffer},
	} {
		t.Run(fmt.Sprintf("%d/%s", tc.status, tc.code), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_ = json.NewEncoder(w).Encode(protocol.P2POfferResponse{OK: true, SessionID: "different", Candidates: []string{"127.0.0.1:1"}, Code: tc.code, Error: "secret"})
			}))
			defer srv.Close()
			_, err := SendBatch(context.Background(), SendBatchOptions{ServerURL: srv.URL, Token: "test", STUNServers: []string{}, IncludeLoopback: true, Items: []SendItem{{}}})
			if !errors.Is(err, tc.want) || FailureReason(err) != tc.want.Error() {
				t.Fatalf("failure: %v (%s)", err, FailureReason(err))
			}
		})
	}
}

func TestRetryHistoryForSamePeerOnly(t *testing.T) {
	var h retryHistory
	now := time.Now()
	a, b := peerKey{"base", "from", "a"}, peerKey{"base", "from", "b"}
	h.record(a, now, ErrRouteDisabled)
	if h.recent(a, now) {
		t.Fatal("policy rejection must not penalize network")
	}
	h.record(a, now, ErrPunchTimeout)
	if !h.recent(a, now) || h.recent(b, now) {
		t.Fatal("wrong peer")
	}
	h.record(a, now.Add(time.Second), ErrOfferTimeout)
	if h.recent(a, now.Add(30*time.Second)) {
		t.Fatal("retry window did not expire")
	}
	h.record(a, now, nil)
	if h.recent(a, now) {
		t.Fatal("success should restore full budget")
	}
}

func TestSTUNRetryAndSource(t *testing.T) {
	listen := func() *net.UDPConn {
		c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	server, other, client := listen(), listen(), listen()
	go func() {
		for _, source := range []*net.UDPConn{other, server} {
			buf := make([]byte, 32)
			n, from, err := server.ReadFromUDP(buf)
			if err != nil || n != 20 {
				return
			}
			buf[0], buf[3] = 1, 12
			copy(buf[20:], []byte{0, 1, 0, 8, 0, 1, 0, 80, 203, 0, 113, 1})
			if source == other {
				buf[31] = 2
			}
			_, _ = source.WriteToUDP(buf, from)
		}
	}()
	got := querySTUNServers(context.Background(), client, []string{server.LocalAddr().String()}, time.Second)
	if len(got) != 1 || got[0] != "203.0.113.1:80" {
		t.Fatalf("expected mapping from retry, got %v", got)
	}
}
