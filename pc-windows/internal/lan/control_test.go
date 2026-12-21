//go:build windows || darwin

package lan

import (
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
	"net/http/httptest"
	"testing"
)

func TestLANExplicitPermission(t *testing.T) {
	c := config.Config{Token: "synthetic", DeviceID: "desk"}
	s := &Server{getConfig: func() config.Config { return c }}
	if err := s.EnableLANReceipts(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	task := s.incomingLAN(protocol.TransferMeta{FromDeviceID: "phone-full", ToDeviceID: "desk", Mode: protocol.ModeLAN, BatchID: t.Name(), BatchTotal: 1}, c)
	defer task.Finish(true)
	task.Control(transfer.Paused)
	poll := func(from, to, token string, code int) {
		t.Helper()
		r := httptest.NewRequest("POST", "/api/v1/lan/control", nil)
		h := r.Header
		h.Set("Authorization", "Bearer "+token)
		h.Set("X-AirClip-Control-Version", "1")
		h.Set(protocol.HeaderFromID, from)
		h.Set(protocol.HeaderToID, to)
		h.Set("X-AirClip-Task", task.View().ID)
		h.Set("X-AirClip-State", "running")
		h.Set("X-AirClip-Side", "send")
		w := httptest.NewRecorder()
		s.handleLANControl(w, r)
		if w.Code != code || task.State() != transfer.Paused {
			t.Fatal(w.Code, task.State())
		}
	}
	poll("phone-full", "desk", "invalid", 401)
	poll("phone", "desk", c.Token, 404)
	poll("phone-full", "des", c.Token, 400)
	poll("phone-full", "desk", c.Token, 200)
	c.HiddenDeviceIDs = []string{"phone-full"}
	poll("phone-full", "desk", c.Token, 409)
	c.HiddenDeviceIDs = nil
	c.SetRoute("phone-full", config.Direct, "")
	poll("phone-full", "desk", c.Token, 409)
	c.Routes = nil
	c.ReceiptEpoch++
	poll("phone-full", "desk", c.Token, 409)
}
