package main

import (
	"testing"
	"testing/synctest"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

func TestInviteExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, out := testEngine(t)
		c, err := a.store.Update(func(c *config.Config) { c.ServerURL = "http://127.0.0.1:1"; c.SendLANOnly = false })
		if err != nil {
			t.Fatal(err)
		}
		a.netState.ctx = t.Context()
		a.netState.connected = true
		for i, key := range []string{"pending", "v1", "v2"} {
			m := protocol.TransferMeta{TransferID: key, BatchID: key, BatchTotal: 1, Mode: "stream", Kind: "file", Filename: "a", Size: 1, FromDeviceID: "phone", ToDeviceID: c.DeviceID, RelayV: i}
			if i == 0 {
				m.Mode = "offline"
			}
			a.inviteRelay(t.Context(), m)
			out.next(t, "relayInvites")
		}
		for i, d := range []time.Duration{20 * time.Second, 70 * time.Second} {
			time.Sleep(d)
			synctest.Wait()
			rows := out.next(t, "relayInvites")["items"].([]any)
			a.peerMu.Lock()
			valid := a.netState.invitations["pending"] != nil && a.netState.invitations["v1"] == nil
			a.peerMu.Unlock()
			if len(rows) != 2-i || !valid {
				t.Fatal(rows)
			}
		}
	})
}
func TestEarlyOfflineCommit(t *testing.T) {
	for _, mode := range []string{"early", "wrong", "switched"} {
		t.Run(mode, func(t *testing.T) {
			a, out := testEngine(t)
			c, err := a.store.Update(func(c *config.Config) { c.ServerURL = "http://127.0.0.1:1"; c.SendLANOnly = false })
			if err != nil {
				t.Fatal(err)
			}
			a.netState.ctx = t.Context()
			id := transferID()
			batch := transferID()
			task := transfer.Begin(batch, 0, 1, "a", "Phone", 3, true)
			task.Route("stream")
			a.register(id, &tracking{task: task, kind: "file", target: "phone", endpoint: c.ServerURL})
			out.phase(t, "running")
			m := protocol.TransferMeta{Mode: "offline", Kind: "file", FromDeviceID: c.DeviceID, ToDeviceID: "phone", BatchID: batch, BatchTotal: 1, Size: 3, TransferID: "wire"}
			if mode == "wrong" {
				m.TransferID = "other"
			}
			a.acceptReceipt(t.Context(), m)
			if mode == "switched" {
				a.endStoredWaits()
			}
			task.FinishUpload(transfer.Receipt{Mode: "offline", TransferID: "wire"})
			a.report(false)
			phase := map[string]string{"early": "success", "wrong": "stored", "switched": "failed"}[mode]
			if out.phase(t, phase)["id"] != id {
				t.Fatal("changed ID")
			}
			a.acceptReceipt(t.Context(), m)
			if len(out) != 0 {
				t.Fatal("duplicate receipt")
			}
		})
	}
}
