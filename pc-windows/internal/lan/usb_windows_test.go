package lan

import (
	"net/netip"
	"slices"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestUSBPeerAddressesAndUnplug(t *testing.T) {
	original := currentUSBNetwork
	t.Cleanup(func() { currentUSBNetwork = original })
	phone := netip.MustParseAddr("192.168.42.129")
	live := usbNetwork{peers: map[netip.Addr]bool{phone: true}}
	currentUSBNetwork = func() usbNetwork { return live }
	for _, s := range []string{"192.168.42.129:18443", "https://192.168.42.129:18443", " HTTPS://192.168.42.129:443/ "} {
		if !IsUSBPeer(s) {
			t.Errorf("expected USB peer for %q", s)
		}
	}
	for _, s := range []string{
		"", "192.168.42.129", "192.168.42.129:0", "192.168.42.129:65536", "192.168.42.129:abc",
		"http://192.168.42.129:443", "https://user@192.168.42.129:443", "https://192.168.42.129:443/path",
		"phone.local:443", "[::1]:443", "127.0.0.1:443", "169.254.1.1:443", "255.255.255.255:443",
	} {
		if _, ok := usbPeerIP(s); ok {
			t.Errorf("accepted invalid peer %q", s)
		}
	}
	if IsUSBPeer("192.168.42.130:18443") {
		t.Error("an unrelated host on the same subnet was classified as USB")
	}
	ready, matches := USBStatus()
	if !ready || !matches("192.168.42.129:18443") || matches("192.168.42.130:18443") {
		t.Fatal("wrong USB discovery status")
	}
	live = usbNetwork{}
	if ready, _ := USBStatus(); ready {
		t.Fatal("unplugged USB still marked available")
	}
	if IsUSBPeer("192.168.42.129:18443") {
		t.Fatal("USB status survived unplug")
	}
}

func TestUSBTetherDriver(t *testing.T) {
	for _, service := range []string{"usbrndis6", "UsbNcm"} {
		if !tetherDriver(service, nil) {
			t.Errorf("missing driver %s", service)
		}
	}
	for _, id := range []string{`USB\Class_E0&SubClass_01&Prot_03`, `USB\MS_COMP_RNDIS&MS_SUBCOMP_5162001`, `USB\Class_02&SubClass_0d&Prot_00`} {
		if !tetherDriver("", []string{id}) {
			t.Errorf("missing compatible ID %s", id)
		}
	}
	if tetherDriver("USB Ethernet RNDIS", []string{`USB\Class_FF`}) || tetherDriver("", nil) {
		t.Error("accepted a name or missing evidence")
	}
}

func usbTestSocket(s string) windows.SocketAddress {
	raw := new(syscall.RawSockaddrAny)
	v4 := (*syscall.RawSockaddrInet4)(unsafe.Pointer(raw))
	v4.Family = syscall.AF_INET
	v4.Addr = netip.MustParseAddr(s).As4()
	return windows.SocketAddress{Sockaddr: raw, SockaddrLength: int32(unsafe.Sizeof(*v4))}
}

func TestUSBRequiresAdapterAndPeerRoute(t *testing.T) {
	phone := netip.MustParseAddr("10.11.12.1")
	guid, err := windows.BytePtrFromString("{test-adapter}")
	if err != nil {
		t.Fatal(err)
	}
	adapter := windows.IpAdapterAddresses{
		IfIndex: 7, OperStatus: windows.IfOperStatusUp, IfType: windows.IF_TYPE_ETHERNET_CSMACD,
		AdapterName: guid,
		FirstUnicastAddress: &windows.IpAdapterUnicastAddress{
			Address: usbTestSocket("10.11.12.2"), OnLinkPrefixLength: 24,
		},
		FirstGatewayAddress: &windows.IpAdapterGatewayAddress{Address: usbTestSocket(phone.String())},
	}
	tether := func(name string) bool { return name == "{test-adapter}" }
	route := func(ip netip.Addr) uint32 {
		if ip != phone {
			t.Errorf("unexpected route query for %s", ip)
		}
		return 7
	}
	check := func(want bool) {
		t.Helper()
		got := collectUSBNetwork(&adapter, tether, route)
		if got.peers[phone] != want || got.interfaces[7] != want || len(got.peers) > 1 {
			t.Fatalf("USB network = %+v, want phone and interface present = %v", got, want)
		}
	}
	check(true)
	adapter.FirstGatewayAddress = nil
	adapter.Dhcpv4Server = usbTestSocket(phone.String())
	check(true)
	adapter.Dhcpv4Server = usbTestSocket("10.9.8.1") // off-link even if USB is the default route
	check(false)
	adapter.Dhcpv4Server = usbTestSocket("10.11.12.2") // local address
	check(false)
	adapter.Dhcpv4Server = usbTestSocket(phone.String())
	adapter.OperStatus = windows.IfOperStatusDown
	check(false)
	adapter.OperStatus = windows.IfOperStatusUp
	adapter.IfType = windows.IF_TYPE_IEEE80211
	check(false)
	adapter.IfType = windows.IF_TYPE_ETHERNET_CSMACD
	route = func(netip.Addr) uint32 { return 8 } // overlapping Wi-Fi network wins
	check(false)
	route = func(netip.Addr) uint32 { return 0 }
	check(false)
	route = func(netip.Addr) uint32 { return 7 }
	tether = func(string) bool { return false }
	check(false)
}

func TestUSBDiscoveryOrder(t *testing.T) {
	const phone, wifi, loop = "10.11.12.1:443", "192.168.1.22:443", "127.0.0.1:443"
	usb := usbNetwork{peers: map[netip.Addr]bool{netip.MustParseAddrPort(phone).Addr(): true}}
	for _, replies := range [][]string{{phone, wifi, phone, loop}, {wifi, loop, phone, wifi}} {
		var addrs []string
		for _, reply := range replies {
			addrs = appendUniqueLANAddr(addrs, reply)
		}
		addrs = usb.preferPeers(addrs, usb)
		if !slices.Equal(addrs, []string{phone, wifi, loop}) {
			t.Fatalf("replies %v yielded %v", replies, addrs)
		}
		addrs = usbNetwork{}.preferPeers(addrs, usb)
		if !slices.Equal(addrs, []string{wifi, loop}) {
			t.Fatalf("after unplug got %v", addrs)
		}
	}
	if got := (usbNetwork{}).preferPeers([]string{phone}, usb); len(got) != 0 {
		t.Fatalf("only stale USB reply remained after unplug: %v", got)
	}
	localUSB := scoredIP{ip: "10.11.12.2", usb: true}
	primary := scoredIP{ip: "192.168.1.2", score: 190}
	if !localUSB.before(primary) || primary.before(localUSB) {
		t.Fatal("default Wi-Fi address outranked a verified USB link")
	}
}

func TestUSBLocalWindowsAPIs(t *testing.T) {
	// Local IP Helper and read-only PnP queries only. No sockets or packets.
	if bestIPv4Interface(netip.MustParseAddr("127.0.0.1")) == 0 {
		t.Fatal("GetBestInterfaceEx failed for loopback")
	}
	usb := windowsUSBNetwork()
	if usb.peers[netip.MustParseAddr("127.0.0.1")] {
		t.Fatal("loopback classified as USB")
	}
}
