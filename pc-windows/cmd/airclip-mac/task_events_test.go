package main

import (
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
	"airclip/pc-windows/internal/transfer"
)

// Isolated sender only: the app's LAN-only configuration is never replaced.
func TestItemReceiptIsNotDelivery(t *testing.T) {
	for _, mode := range []string{"offline", "stream", "ambiguous"} {
		t.Run(mode, func(t *testing.T) {
			a, out := testEngine(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v1/relay/push" {
					http.NotFound(w, r)
					return
				}
				b, err := io.ReadAll(r.Body)
				if err != nil || string(b) != "synthetic" || r.Header.Get(protocol.HeaderToID) != "peer-A" {
					t.Error("wrong content or target")
				}
				if mode == "offline" {
					w.WriteHeader(202)
				}
				_ = json.NewEncoder(w).Encode(protocol.RelayPushResponse{OK: true, TransferID: "wire-only", Mode: mode, Bytes: int64(len(b))})
			}))
			defer srv.Close()
			c := a.store.Get()
			c.SendLANOnly = false
			c.ServerURL = srv.URL
			s := sender.New(func() config.Config { return c })
			id := transferID()
			s.OnTask = func(task *transfer.Task, kind, path string) { a.track(id, task, "peer-A", kind, path) }
			res, err := s.SendText(t.Context(), protocol.DeviceInfo{DeviceID: "peer-A", Name: "Phone"}, "synthetic", protocol.SyncSourceClipboard)
			a.report(false)
			out.phase(t, "running")
			if mode == "ambiguous" {
				if err != sender.ErrDeliveryUnconfirmed || out.phase(t, "failed")["unconfirmed"] != true {
					t.Fatal("ambiguous receipt offered as ordinary failure", err)
				}
				return
			}
			if err != nil || res.Mode != mode {
				t.Fatal(res, err)
			}
			phase := "stored"
			if mode == "stream" {
				phase = "failed"
			}
			end := out.phase(t, phase)
			if end["id"] != id || end["route"] != mode || end["done"] != float64(9) || end["cancellable"] != false || end["pausable"] != false || (mode == "stream" && end["unconfirmed"] != true) {
				t.Fatal(end)
			}
			a.report(true)
			a.control(command{ID: id, Op: "cancel"})
			if len(out) != 0 {
				t.Fatal("terminal upload is still being polled")
			}
			if mode == "offline" {
				g := c.GroupGeneration
				if a.confirmStored(id, "peer-B", res.TransferID, g, 9) || a.confirmStored(id, "peer-A", "wrong", g, 9) || a.confirmStored(id, "peer-A", res.TransferID, g+1, 9) || a.confirmStored(id, "peer-A", res.TransferID, g, 8) {
					t.Fatal("unrelated confirmation")
				}
				if !a.confirmStored(id, "peer-A", res.TransferID, g, 9) || a.confirmStored(id, "peer-A", res.TransferID, g, 9) {
					t.Fatal("receipt not consumed exactly once")
				}
				if ev := out.phase(t, "success"); ev["id"] != id || ev["route"] != "offline" || ev["done"] != float64(9) || len(out) != 0 {
					t.Fatal(ev)
				}
			}
		})
	}
}

func TestReceiveInstanceBinding(t *testing.T) {
	a, out := testEngine(t)
	c := a.store.Get()
	m := protocol.TransferMeta{Mode: protocol.ModeLAN, Kind: protocol.KindFile, FromDeviceID: "A", FromDeviceName: "Phone", ToDeviceID: c.DeviceID, GroupGeneration: &c.GroupGeneration, TransferID: transferID(), BatchID: transferID(), BatchTotal: 2, Filename: "example", Size: 3}
	task := a.OnIncoming(m, c.Token)
	if task == nil {
		t.Fatal("valid task refused")
	}
	out.phase(t, "running")
	other := m
	other.FromDeviceID = "B"
	if a.OnIncoming(other, c.Token) != nil {
		t.Fatal("active instance overwritten")
	}
	a.duplicate(other)
	a.published(m, "correct", "")
	a.published(other, "wrong", "")
	a.published(m, "replayed", "")
	task.Finish(true)
	a.report(false)
	if end := out.phase(t, "success"); end["target"] != "A" || end["path"] != "correct" {
		t.Fatal(end)
	}
}

func TestReceiptGroupABA(t *testing.T) {
	a, out := testEngine(t)
	old := a.store.Get()
	item := transfer.Begin(transferID(), 0, 1, "test", "Phone", 9, true)
	id := transferID()
	a.track(id, item, "peer", "file", "original")
	out.phase(t, "running")
	item.Route(protocol.ModeStream)
	item.FinishUpload(transfer.Receipt{Mode: protocol.ModeOffline, TransferID: "server"})
	a.report(false)
	out.phase(t, "stored")
	for i, token := range []string{config.GenerateToken(), old.Token} {
		if err := a.configure(command{Op: "pair", URI: "airclip://pair?target_id=win&token=" + token}); err != nil {
			t.Fatal(err)
		}
		if i == 0 && out.phase(t, "failed")["unconfirmed"] != true {
			t.Fatal("lost pending receipt")
		}
		out.next(t, "paired")
		out.next(t, "devices")
		out.next(t, "status")
	}
	current := a.store.Get()
	if current.GroupGeneration == old.GroupGeneration || a.confirmStored(id, "peer", "server", old.GroupGeneration, 9) {
		t.Fatal("old receipt accepted")
	}
	m := protocol.TransferMeta{Mode: protocol.ModeP2P, FromDeviceID: "peer", ToDeviceID: current.DeviceID, BatchID: transferID(), BatchTotal: 1, Kind: protocol.KindFile}
	for _, gen := range []*uint64{nil, &old.GroupGeneration} {
		m.GroupGeneration = gen
		if _, task := a.beginIncoming(m, old.Token); task != nil {
			t.Fatal("stale generation")
		}
	}
	m.GroupGeneration = &current.GroupGeneration
	local, task := a.beginIncoming(m, current.Token)
	if task == nil {
		t.Fatal("new task refused")
	}
	out.phase(t, "running")
	stale := local
	stale.GroupGeneration = &old.GroupGeneration
	if _, rejected := a.beginIncoming(stale, old.Token); rejected != nil {
		t.Fatal("stale task admitted over active task")
	}
	if state, _ := pausePoll(t, m.BatchID, transfer.Paused); state != transfer.Running || !task.View().RemotePaused {
		t.Fatal("stale task evicted the current control binding")
	}
	pausePoll(t, m.BatchID, transfer.Running)
	a.published(stale, "old", "")
	a.duplicate(stale)
	a.published(local, "new", "")
	task.Finish(true)
	a.report(false)
	if end := out.phase(t, "success"); end["path"] != "new" || len(out) != 0 {
		t.Fatal(end)
	}
}

func TestQueuedCancellationAndPeerReceipt(t *testing.T) {
	a, out := testEngine(t)
	for _, confirmed := range []bool{false, true} {
		id := transferID()
		task := transfer.Begin(transferID(), 0, 1, "test", "Phone", 9, true)
		a.register(id, &tracking{task: task, target: "original", kind: "file", path: "source", queued: true})
		if ev := out.phase(t, "queued"); ev["pausable"] != false || ev["cancellable"] != true || ev["done"] != float64(0) {
			t.Fatal(ev)
		}
		a.control(command{Op: "pause", ID: id})
		if task.State() != transfer.Running {
			t.Fatal("queue paused")
		}
		if !confirmed {
			a.control(command{Op: "cancel", ID: id})
			if ev := out.phase(t, "cancelled"); ev["target"] != "original" || ev["path"] != "source" {
				t.Fatal(ev)
			}
		} else {
			task.Route(protocol.ModeStream)
			a.report(false)
			out.phase(t, "running")
		}
		task.FinishUpload(transfer.Receipt{Mode: protocol.ModeStream, PeerConfirmed: true})
		a.report(true)
		if confirmed && out.phase(t, "success")["id"] != id {
			t.Fatal("wrong instance")
		}
		if len(out) != 0 {
			t.Fatal("late receipt")
		}
	}
}

func TestSyntheticReceiveRoute(t *testing.T) {
	a, out := testEngine(t)
	r := clipboardReceiver(t, a)
	defer r.Close()
	c := a.store.Get()
	m := protocol.TransferMeta{Mode: protocol.ModeP2P, Kind: protocol.KindFile, FromDeviceID: "A", FromDeviceName: "Phone", ToDeviceID: c.DeviceID, GroupGeneration: &c.GroupGeneration, TransferID: "wire-only", BatchID: transferID(), BatchTotal: 1, Filename: "example", Size: 9}
	for step, peer := range []string{"A", "B", "A"} {
		m.FromDeviceID = peer
		local, task := a.beginIncoming(m, c.Token)
		if task == nil {
			t.Fatal("refused")
		}
		start := out.phase(t, "running")
		id := start["id"].(string)
		if id == m.TransferID || start["route"] != "p2p" || start["target"] != peer {
			t.Fatal(start)
		}
		a.control(command{ID: id, Op: "pause"})
		out.phase(t, "paused")
		a.control(command{ID: id, Op: "resume"})
		out.phase(t, "running")
		data := "payload-" + peer
		reader := task.Reader(t.Context(), strings.NewReader(data))
		prefix := make([]byte, 3)
		if _, err := io.ReadFull(reader, prefix); err != nil {
			t.Fatal(err)
		}
		a.report(true)
		if progress := out.phase(t, "running"); progress["done"] != float64(3) || progress["id"] != id {
			t.Fatal(progress)
		}
		n, err := r.Ingest(local, io.MultiReader(strings.NewReader(string(prefix)), reader))
		if err != nil || n != 9 {
			t.Fatal(n, err)
		}
		// B loses the final transport ACK after committing the file.
		task.Finish(peer != "B")
		a.report(false)
		if step == 2 {
			out.phase(t, "duplicate")
			continue
		}
		checkDeliveryIDs(t, out.next(t, "publish"), []string{id})
		out.next(t, "status")
		end := out.phase(t, "success")
		b, err := os.ReadFile(end["path"].(string))
		if err != nil || sha256.Sum256(b) != sha256.Sum256([]byte(data)) || end["done"] != float64(9) || end["route"] != "p2p" || end["id"] != id {
			t.Fatal(end, err)
		}
		a.duplicate(local)
		a.report(true)
		if len(out) != 0 {
			t.Fatal("replayed completion")
		}
	}
	if files, err := os.ReadDir(c.ReceiveDir); err != nil || len(files) != 2 {
		t.Fatal(files, err)
	}
}
