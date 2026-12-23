package main

import (
	"bytes"
	"image"
	"image/png"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
)

// Inspect the JSON stream in order, not just the final set of IDs. Swift needs
// every start before publish, even if some batch members already succeeded.
func checkReceiveOrder(t *testing.T, in events, route, kind string, count int) []string {
	t.Helper()
	ids := make([]string, count)
	finished := make(map[string]bool)
	published, delivered := false, false
	for len(in) > 0 {
		e := <-in
		switch e["event"] {
		case "transfer":
			id, _ := e["id"].(string)
			i := int(e["index"].(float64))
			if e["direction"] != "receive" || e["route"] != route || id == "" || finished[id] || i < 0 || i >= count {
				t.Fatalf("unexpected receive: %v", e)
			}
			if ids[i] == "" {
				if e["phase"] != "running" || e["done"] != float64(0) || slices.Contains(ids, id) {
					t.Fatalf("missing or reused receive start: %v", e)
				}
				ids[i] = id
			} else if ids[i] != id {
				t.Fatalf("receive ID changed: %v", e)
			}
			switch e["phase"] {
			case "running": // Progress must not be mistaken for a new start.
			case "success":
				if e["awaitDelivery"] != true {
					t.Fatalf("success lost delivery association: %v", e)
				}
				finished[id] = true
			default:
				t.Fatalf("unexpected phase: %v", e)
			}
		case "publish":
			if published || slices.Contains(ids, "") || e["kind"] != kind {
				t.Fatalf("early or unexpected publish: starts=%v event=%v", ids, e)
			}
			checkDeliveryIDs(t, e, ids)
			published = true
		case "status":
			if !published || delivered || e["auto"] != true {
				t.Fatalf("unexpected delivery status: %v", e)
			}
			checkDeliveryIDs(t, e, ids)
			delivered = true
		default:
			t.Fatalf("unexpected event: %v", e)
		}
	}
	if !delivered || len(finished) != count {
		t.Fatalf("incomplete receive: starts=%v finished=%v delivered=%t", ids, finished, delivered)
	}
	return ids
}

func TestLANReceiveStartBeforePublish(t *testing.T) {
	for _, kind := range []string{"text", "image", "files"} {
		t.Run(kind, func(t *testing.T) {
			left, right, out, in, _, peer := pairedEngines(t)
			req := command{Op: "send", Target: peer.DeviceID, Kind: kind}
			switch kind {
			case "text":
				req.Text = "quick"
			case "image":
				var buf bytes.Buffer
				if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
					t.Fatal(err)
				}
				req.PNG = buf.Bytes()
			case "files":
				// Exercise both single push and multipart admission in one atomic batch.
				dir := t.TempDir()
				req.Paths = []string{
					qaFile(t, filepath.Join(dir, "small.bin"), "small"),
					qaFile(t, filepath.Join(dir, "large.bin"), strings.Repeat("x", sender.LANMultipartThreshold+1)),
				}
			}
			count := max(1, len(req.Paths))
			left.send(req)
			out.completed(t, "send", count)
			right.report(false) // Flush terminal events after the HTTPS acknowledgements.
			checkReceiveOrder(t, in, protocol.ModeLAN, kind, count)
		})
	}
}

// Exercise the Mac session adapter used by P2P and relay, without a live server.
func TestSessionReceiveStartBeforePublish(t *testing.T) {
	for _, mode := range []string{protocol.ModeP2P, protocol.ModeStream, protocol.ModeOffline} {
		t.Run(mode, func(t *testing.T) {
			a, in := testEngine(t)
			const peer = "phone"
			c, err := a.store.Update(func(c *config.Config) {
				c.SendLANOnly = false
				c.ServerURL = "https://relay.invalid"
				c.SetRoute(peer, config.Direct|config.Relay, "")
			})
			if err != nil {
				t.Fatal(err)
			}
			a.netState.ctx, a.netState.connected = a.ctx, true
			a.netState.devices = map[string]protocol.DeviceInfo{peer: {DeviceID: peer, Online: true}}
			r := &sessionReceiver{macReceiver: clipboardReceiver(t, a), ctx: a.ctx}
			defer r.Close()
			const text = "remote"
			wire := protocol.TransferMeta{
				Mode: mode, TransferID: "wire-only", BatchID: transferID(), BatchTotal: 1,
				FromDeviceID: peer, ToDeviceID: c.DeviceID, GroupGeneration: &c.GroupGeneration,
				Kind: protocol.KindText, Filename: "clipboard.txt", Size: int64(len(text)),
			}
			local, task := r.BeginIncoming(wire, c.Token)
			if task == nil || local.TransferID == wire.TransferID {
				t.Fatal("missing local receive instance")
			}
			_, err = r.Ingest(local, task.Reader(a.ctx, strings.NewReader(text)))
			task.Finish(err == nil)
			if err != nil {
				t.Fatal(err)
			}
			a.report(false)
			if ids := checkReceiveOrder(t, in, mode, "text", 1); ids[0] != local.TransferID {
				t.Fatal("publication not bound to local receive instance")
			}
		})
	}
}
