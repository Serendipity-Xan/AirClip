package main

import (
	"net/netip"
	"os"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/phoneclip"
	"airclip/pc-windows/internal/protocol"
)

// The JVM peer drives the real consent queue to its deadline, then tries a late click.
func TestWindowsLiveInteropExpired(t *testing.T) {
	endpoint, err := netip.ParseAddrPort(os.Getenv("AIRCLIP_CONSENT_TEST"))
	if err != nil || !endpoint.Addr().IsLoopback() || endpoint.Port() == 0 {
		t.Skip("requires loopback JVM peer")
	}
	c := config.Config{DeviceID: "pc", Token: os.Getenv("AIRCLIP_CONSENT_GROUP"), ServerURL: "http://" + endpoint.String(), Routes: map[string]config.Route{"receiver": {Mask: config.Relay}}}
	if c.Token == "" {
		t.Fatal("missing synthetic group")
	}
	p := protocol.DeviceInfo{DeviceID: "receiver", Platform: "android", Online: true}
	result, err := phoneclip.PullLive(t.Context(), func() config.Config { return c }, c, p, phoneclip.LiveOptions{RelayOnly: true})
	want := "当前中转服务的短时授权已过期，请打开手机 AirClip 后重试"
	if os.Getenv("AIRCLIP_CONSENT_EXTENDED") == "true" {
		want = "拉取请求已过期，请重新拉取"
	}
	if err == nil || err.Error() != want || len(result.Body) != 0 {
		t.Fatal("unexpected expiry outcome", err, len(result.Body))
	}
}
