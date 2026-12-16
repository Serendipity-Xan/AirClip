package sender

import (
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
	"context"
	"testing"
	"time"
)

func TestUSBInterruptionRequiresExplicitWANConsent(t *testing.T) {
	c := config.DefaultConfig()
	c.ServerURL = "https://relay.invalid"
	peer := protocol.DeviceInfo{DeviceID: "phone", Online: true}
	s := New(func() config.Config { return c })
	task := transfer.Begin("wire", 0, 1, "usb.bin", "phone", 10, true)
	defer task.Finish(true)
	items := []uploadItem{{task: task}}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := s.confirmAfterUSB(ctx, c, peer, items); err == nil {
		t.Fatal("LAN only allowed WAN")
	}
	c.SendLANOnly = false
	for _, answer := range []string{"denyWAN", "allowWAN"} {
		result := make(chan error, 1)
		go func() { result <- s.confirmAfterUSB(ctx, c, peer, items) }()
		for transfer.Resolve("wire:0", answer) != nil {
			select {
			case <-ctx.Done():
				t.Fatal("missing consent prompt")
			case <-time.After(time.Millisecond):
			}
		}
		if err := <-result; (err == nil) != (answer == "allowWAN") {
			t.Fatalf("%s: %v", answer, err)
		}
	}
}
