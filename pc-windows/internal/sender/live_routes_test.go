package sender

import "testing"

func TestLivePullAddresses(t *testing.T) {
	for _, raw := range []string{"127.0.0.1:1234", "192.168.1.7:18443", "[fd00::2]:99", "169.254.2.2:123"} {
		if !liveLANAddress(raw, "") {
			t.Error("local address rejected")
		}
	}
	for _, raw := range []string{"", "192.168.1.7:1234/path", "192.168.1.7:0", "127.0.0.1:44@host:443", "example.invalid:443", "203.0.113.1:443", "[::]:22"} {
		if liveLANAddress(raw, "") {
			t.Error("invalid discovered address")
		}
	}
	if !liveLANAddress("100.64.1.1:8080", "100.64.1.1:8080") {
		t.Error("manual virtual LAN")
	}
}
