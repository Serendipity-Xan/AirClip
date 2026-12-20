package config

import (
	"net/netip"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"unicode"
)

// ValidServerURL checks an HTTP base URL without resolving or rewriting it.
// An empty address is a separate, explicit LAN-only setting.
func ValidServerURL(raw string) bool {
	if raw == "" || strings.ContainsAny(raw, "?#\\") || strings.IndexFunc(raw, unicode.IsSpace) >= 0 {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return false
		}
	}
	host := u.Hostname()
	if strings.HasPrefix(u.Host, "[") {
		ip, err := netip.ParseAddr(host)
		return err == nil && ip.Is6()
	}
	host = strings.TrimSuffix(host, ".")
	if len(host) > 253 {
		return false
	}
	if strings.Count(host, ".") == 3 && strings.Trim(host, "0123456789.") == "" {
		ip, err := netip.ParseAddr(host)
		return err == nil && ip.Is4()
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if r != '-' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
				return false
			}
		}
	}
	return true
}

// NetworkConfig masks unusable Windows endpoints in an operational snapshot.
// The original value stays in the store for the settings editor.
func (c Config) NetworkConfig() Config {
	if c.Disconnect || runtime.GOOS == "windows" && !ValidServerURL(c.ServerURL) {
		c.ServerURL = ""
	}
	return c
}
