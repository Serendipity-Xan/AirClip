package lan

import (
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
)

var virtualInterfaceKeywords = []string{
	"docker",
	"wsl",
	"hyper-v",
	"vethernet",
	"vmware",
	"virtualbox",
	"vbox",
	"virtual",
	"loopback",
	"teredo",
	"isatap",
	"bluetooth",
	"npcap",
	"tailscale",
	"zerotier",
	"wireguard",
	"wintun",
	"tap-windows",
	"tap0",
	"tun0",
	"utun",
	"clash",
	"mihomo",
	"sing-box",
	"veth",
	"br-",
	"cni",
}

var preferredInterfaceKeywords = []string{
	"wi-fi",
	"wifi",
	"wlan",
	"wireless",
	"无线",
	"ethernet",
	"以太网",
	"本地连接",
	"lan",
}

// Windows supplies a fresh snapshot for each enumeration or discovery pass.
// On other platforms the existing LAN ordering is unchanged.
type usbNetwork struct {
	interfaces map[int]bool
	peers      map[netip.Addr]bool
}

var currentUSBNetwork = func() usbNetwork { return usbNetwork{} }

type scoredIP struct {
	ip    string
	score int
	usb   bool
}

func (c scoredIP) before(other scoredIP) bool {
	if c.usb != other.usb {
		return c.usb
	}
	if c.score != other.score {
		return c.score > other.score
	}
	return c.ip < other.ip
}

// ListLocalIPv4s enumerates real local IPv4 addresses suitable for LAN direct transfer,
// prioritizing USB tethering before the usual Wi-Fi/Ethernet preferences.
func ListLocalIPv4s() []string {
	primaryIP := detectPreferredOutboundIP()

	ifaces, err := net.Interfaces()
	if err != nil {
		if primaryIP != "" {
			return []string{primaryIP}
		}
		return nil
	}

	usb := currentUSBNetwork()
	seen := make(map[string]struct{})
	var candidates []scoredIP

	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		if iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if iface.Flags&net.FlagPointToPoint != 0 {
			continue
		}
		isUSB := usb.interfaces[iface.Index]
		if !isUSB && isVirtualAdapterName(iface.Name) {
			continue
		}

		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ip := extractIPv4(addr)
			if ip == nil {
				continue
			}
			if !isUsableLANIPv4(ip) {
				continue
			}
			ipStr := ip.String()
			if _, dup := seen[ipStr]; dup {
				continue
			}
			seen[ipStr] = struct{}{}

			score := scoreInterfaceAndIP(iface.Name, ip, primaryIP)
			candidates = append(candidates, scoredIP{ip: ipStr, score: score, usb: isUSB})
		}
	}

	// If filtering excluded the primary outbound IP (e.g. uncommon adapter name) and it is a usable LAN IPv4, include it.
	if primaryIP != "" {
		if _, ok := seen[primaryIP]; !ok {
			if ip := net.ParseIP(primaryIP).To4(); ip != nil && isUsableLANIPv4(ip) {
				candidates = append(candidates, scoredIP{ip: primaryIP, score: 100})
			}
		}
	}

	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].before(candidates[j])
	})

	result := make([]string, 0, len(candidates))
	for _, c := range candidates {
		result = append(result, c.ip)
	}
	return result
}

// LocalLANAddrs returns formatted ip:port entries for all candidate LAN IPv4 addresses.
func LocalLANAddrs(port int) []string {
	if port <= 0 {
		return nil
	}
	ips := ListLocalIPv4s()
	out := make([]string, 0, len(ips))
	p := strconv.Itoa(port)
	for _, ip := range ips {
		out = append(out, net.JoinHostPort(ip, p))
	}
	return out
}

func isVirtualAdapterName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, kw := range virtualInterfaceKeywords {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

func extractIPv4(addr net.Addr) net.IP {
	switch v := addr.(type) {
	case *net.IPNet:
		return v.IP.To4()
	case *net.IPAddr:
		return v.IP.To4()
	default:
		return nil
	}
}

func isUsableLANIPv4(ip net.IP) bool {
	ip4 := ip.To4()
	if ip4 == nil {
		return false
	}
	if ip4.IsLoopback() || ip4.IsLinkLocalUnicast() || ip4.IsLinkLocalMulticast() || ip4.IsMulticast() || ip4.IsUnspecified() {
		return false
	}
	// Exclude 127.0.0.0/8 and 169.254.0.0/16 explicitly.
	if ip4[0] == 127 || (ip4[0] == 169 && ip4[1] == 254) {
		return false
	}
	// Exclude Meta/Clash FakeIP / benchmark / CGNAT TUN ranges commonly used by local proxy TUNs (198.18.0.0/15).
	if ip4[0] == 198 && (ip4[1] == 18 || ip4[1] == 19) {
		return false
	}
	return true
}

func isPrivateRFC1918(ip net.IP) bool {
	ip4 := ip.To4()
	if ip4 == nil {
		return false
	}
	if ip4[0] == 10 {
		return true
	}
	if ip4[0] == 172 && ip4[1] >= 16 && ip4[1] <= 31 {
		return true
	}
	if ip4[0] == 192 && ip4[1] == 168 {
		return true
	}
	return false
}

func scoreInterfaceAndIP(ifaceName string, ip net.IP, primaryIP string) int {
	score := 0
	if ip.String() == primaryIP {
		score += 100
	}
	lower := strings.ToLower(ifaceName)
	for _, kw := range preferredInterfaceKeywords {
		if strings.Contains(lower, kw) {
			score += 50
			break
		}
	}
	if isPrivateRFC1918(ip) {
		score += 30
		if ip[0] == 192 && ip[1] == 168 {
			score += 10
		}
	}
	return score
}

func detectPreferredOutboundIP() string {
	conn, err := net.Dial("udp4", "223.5.5.5:53")
	if err != nil {
		return ""
	}
	defer conn.Close()
	udpAddr, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok || udpAddr.IP == nil {
		return ""
	}
	ip4 := udpAddr.IP.To4()
	if ip4 == nil || !isUsableLANIPv4(ip4) {
		return ""
	}
	return ip4.String()
}
