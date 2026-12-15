package sender

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
)

// Opt in on a paired PC. Read only: no configuration migration, clipboard or upload.
func TestPairedDevicePresence(t *testing.T) {
	if os.Getenv("AIRCLIP_CHECK_PRESENCE") != "1" {
		t.Skip("requires a paired PC")
	}
	path, err := config.DefaultConfigPath()
	if err != nil {
		t.Fatal("config unavailable")
	}
	data, err := os.ReadFile(path)
	var cfg config.Config
	if err != nil || json.Unmarshal(data, &cfg) != nil || cfg.Token == "" {
		t.Fatal("missing pairing")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s := New(func() config.Config { return cfg })
	found := lan.DiscoverPeers(ctx, cfg.Token, lan.DefaultDiscoveryPort, time.Second)
	local := RemoteDevices(found, cfg.DeviceID)
	for _, d := range found {
		if d.DeviceID == cfg.DeviceID {
			d.LANOnly = true
			t.Logf("PC UDP reply, pinned ping=%t", s.probeLAN(ctx, d) != "")
		}
	}
	var registered []protocol.DeviceInfo
	if cfg.ServerURL != "" {
		registered, err = s.FetchDevices(ctx)
		if err != nil {
			t.Error("relay list unavailable")
		}
	}
	for _, d := range registered {
		if d.DeviceID == cfg.DeviceID {
			t.Logf("PC relay online=%t", d.Online)
		}
	}
	for _, d := range RemoteDevices(registered, cfg.DeviceID) {
		t.Logf("relay %s %s online=%t default=%t seen=%s", protocol.IDHint(d.DeviceID), d.Platform, d.Online, d.DeviceID == cfg.DefaultTargetID, time.Unix(d.LastSeen, 0).Format(time.DateTime))
	}
	t.Logf("LAN replies from %d other devices", len(local))
	for _, d := range local {
		d.LANOnly = true
		t.Logf("LAN %s %s default=%t pinned ping=%t", protocol.IDHint(d.DeviceID), d.Platform, d.DeviceID == cfg.DefaultTargetID, s.probeLAN(ctx, d) != "")
	}
}
