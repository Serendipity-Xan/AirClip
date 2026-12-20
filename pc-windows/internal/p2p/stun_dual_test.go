package p2p

import (
	"context"
	"encoding/binary"
	"net"
	"testing"
	"time"
)

func TestDev24STUNDual(t *testing.T) {
	client, err := bindTunedUDP()
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if client.LocalAddr().(*net.UDPAddr).IP.To4() != nil {
		t.Skip("IPv4-only host")
	}
	var servers []string
	for _, host := range []string{"::1", "127.0.0.1"} {
		s, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.ParseIP(host)})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		servers = append(servers, s.LocalAddr().String())
		go func(s *net.UDPConn, v4 bool) {
			b := make([]byte, 44)
			// IPv6 responds immediately. The second family only answers a retry.
			for i := 0; i < 2; i++ {
				n, from, err := s.ReadFromUDP(b)
				if err != nil || n != 20 {
					return
				}
				if v4 && i == 0 {
					continue
				}
				ip := net.ParseIP("2001:db8::7")
				b[25] = 2
				if v4 {
					ip = net.ParseIP("203.0.113.17").To4()
					b[25] = 1
				}
				b[0], b[3], b[21], b[23] = 1, byte(len(ip)+8), 32, byte(len(ip)+4)
				binary.BigEndian.PutUint16(b[26:], 54321^uint16(stunMagicCookie>>16))
				for j := range ip {
					b[28+j] = ip[j] ^ b[4+j]
				}
				_, _ = s.WriteToUDP(b[:28+len(ip)], from)
				return
			}
		}(s, host == "127.0.0.1")
	}
	got := querySTUNServers(context.Background(), client, servers, time.Second)
	if len(got) != 2 || got[0] != "[2001:db8::7]:54321" || got[1] != "203.0.113.17:54321" {
		t.Fatalf("missing dual-stack results: %v", got)
	}
}
