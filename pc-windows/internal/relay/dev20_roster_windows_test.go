package relay

import (
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

func TestDev20RosterRejectsLateStatus(t *testing.T) {
	c := &Client{}
	auth := config.Config{DeviceID: "self", GroupGeneration: 2, ServerURL: "https://synthetic.invalid"}
	c.publishDeviceList(auth, []protocol.DeviceInfo{{DeviceID: "phone", Online: true}})
	if got := c.Status().ForDeviceGroup(auth); !got.Connected || got.OnlinePeers != 1 {
		t.Fatal("current group lost status")
	}
	for _, stale := range []config.Config{
		{DeviceID: auth.DeviceID, GroupGeneration: 4, ServerURL: auth.ServerURL},
		{DeviceID: auth.DeviceID, GroupGeneration: 2, ServerURL: "https://other.invalid"},
		{DeviceID: auth.DeviceID, GroupGeneration: 2, ServerURL: auth.ServerURL, Disconnect: true},
		{DeviceID: auth.DeviceID, GroupGeneration: 2, ServerURL: auth.ServerURL, Token: "another"},
		{DeviceID: "other", GroupGeneration: 2, ServerURL: auth.ServerURL},
	} {
		if got := c.Status().ForDeviceGroup(stale); got.Connected || len(got.Devices) != 0 {
			t.Fatal("late list reused by another session")
		}
	}
}
