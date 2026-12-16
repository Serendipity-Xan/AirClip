package lan

import (
	"net"
	"net/netip"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func init() {
	currentUSBNetwork = windowsUSBNetwork
}

// IsUSBPeer reports whether Windows currently routes this IPv4 endpoint to
// the tethering host itself. A USB default route alone says nothing about the
// destination. Call again before dialing, since discovery results may be stale.
func IsUSBPeer(address string) bool {
	ip, ok := usbPeerIP(address)
	return ok && currentUSBNetwork().peers[ip]
}

// USBStatus takes one snapshot for the devices page. Discovery is only a
// candidate. The sender still verifies the route, identity and TLS pin.
func USBStatus() (bool, func(string) bool) {
	peers := currentUSBNetwork().peers
	return len(peers) > 0, func(addr string) bool {
		ip, ok := usbPeerIP(addr)
		return ok && peers[ip]
	}
}

func usbPeerIP(address string) (netip.Addr, bool) {
	address = strings.TrimSpace(address)
	if scheme, rest, found := strings.Cut(address, "://"); found && strings.EqualFold(scheme, "https") {
		address = strings.TrimSuffix(rest, "/")
	}
	ap, err := netip.ParseAddrPort(address)
	ip := ap.Addr()
	return ip, err == nil && ap.Port() != 0 && ip.Is4() && ip.IsGlobalUnicast() && isUsableLANIPv4(ip.AsSlice())
}

func windowsUSBNetwork() usbNetwork {
	// GetAdaptersAddresses writes a linked list into the caller's buffer.
	size := uint32(15000)
	for attempts := 0; attempts < 3; attempts++ {
		buf := make([]byte, size)
		first := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
		const flags = windows.GAA_FLAG_INCLUDE_GATEWAYS | windows.GAA_FLAG_SKIP_ANYCAST |
			windows.GAA_FLAG_SKIP_MULTICAST | windows.GAA_FLAG_SKIP_DNS_SERVER
		err := windows.GetAdaptersAddresses(windows.AF_INET, flags, 0, first, &size)
		if err == windows.ERROR_BUFFER_OVERFLOW && size > uint32(len(buf)) {
			continue
		}
		if err != nil || size == 0 {
			break
		}
		return collectUSBNetwork(first, isTetherAdapter, bestIPv4Interface)
	}
	return usbNetwork{}
}

func bestIPv4Interface(ip netip.Addr) uint32 {
	var index uint32
	if windows.GetBestInterfaceEx(&windows.SockaddrInet4{Addr: ip.As4()}, &index) != nil {
		return 0
	}
	return index
}

func collectUSBNetwork(first *windows.IpAdapterAddresses, tether func(string) bool, route func(netip.Addr) uint32) usbNetwork {
	usb := usbNetwork{interfaces: make(map[int]bool), peers: make(map[netip.Addr]bool)}
	for a := first; a != nil; a = a.Next {
		if a.IfIndex == 0 || a.OperStatus != windows.IfOperStatusUp || a.IfType != windows.IF_TYPE_ETHERNET_CSMACD ||
			a.AdapterName == nil || !tether(windows.BytePtrToString(a.AdapterName)) {
			continue
		}
		// Only consider the on-link gateway/DHCP server, never arbitrary
		// addresses routed through the phone or a different adapter.
		addHost := func(host net.IP) {
			ip, ok := netip.AddrFromSlice(host.To4())
			if !ok || !ip.IsGlobalUnicast() || !isUsableLANIPv4(host) || usb.peers[ip] {
				return
			}
			for u := a.FirstUnicastAddress; u != nil; u = u.Next {
				local, ok := netip.AddrFromSlice(u.Address.IP().To4())
				if !ok || local == ip || u.OnLinkPrefixLength == 0 || !isUsableLANIPv4(local.AsSlice()) {
					continue
				}
				if netip.PrefixFrom(local, int(u.OnLinkPrefixLength)).Contains(ip) && route(ip) == a.IfIndex {
					usb.interfaces[int(a.IfIndex)] = true
					usb.peers[ip] = true
					return
				}
			}
		}
		for g := a.FirstGatewayAddress; g != nil; g = g.Next {
			addHost(g.Address.IP())
		}
		addHost(a.Dhcpv4Server.IP())
	}
	return usb
}

// Resolve the adapter GUID to its PnP instance. Friendly names and driver
// descriptions are localized and can also be supplied by virtual adapters.
func isTetherAdapter(guid string) bool {
	const networkClass = `SYSTEM\CurrentControlSet\Control\Network\{4D36E972-E325-11CE-BFC1-08002BE10318}\`
	conn, err := registry.OpenKey(registry.LOCAL_MACHINE, networkClass+guid+`\Connection`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer conn.Close()
	id, _, err := conn.GetStringValue("PnpInstanceID")
	if err != nil || !strings.HasPrefix(strings.ToUpper(id), `USB\VID_`) {
		return false
	}
	device, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Enum\`+id, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer device.Close()
	service, _, _ := device.GetStringValue("Service")
	ids, _, _ := device.GetStringsValue("CompatibleIDs")
	return tetherDriver(service, ids)
}

func tetherDriver(service string, ids []string) bool {
	switch strings.ToLower(service) {
	case "usbrndis6", "usb_rndis", "usb_rndisx", "rndismp6", "usbncm", "netaapl", "netaapl64":
		return true
	}
	for _, id := range ids {
		switch strings.ToUpper(id) {
		case `USB\MS_COMP_RNDIS`, `USB\MS_COMP_RNDIS&MS_SUBCOMP_5162001`, `USB\CLASS_EF&SUBCLASS_04&PROT_01`,
			`USB\CLASS_E0&SUBCLASS_01&PROT_03`, `USB\MS_COMP_WINNCM`, `USB\CLASS_02&SUBCLASS_0D&PROT_00`:
			return true
		}
	}
	return false
}
