package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

func TestNetworkAndRemovalRejectLateReplies(t *testing.T) {
	a, out := testEngine(t)
	peers := []protocol.DeviceInfo{{DeviceID: "and-phone", LANCertFP: "fp", Name: "same"}}
	token := a.store.Get().Token
	a.acceptDiscoveryLocked(0, token, peers)
	out.next(t, "devices")
	a.networkChanged()
	out.next(t, "devices")
	a.acceptDiscoveryLocked(0, token, peers)
	if len(a.peers) != 0 || len(a.recent) != 0 || len(out) > 0 {
		t.Fatal("old network restored")
	}
	if err := a.deviceCommand(command{Op: "remove", ID: "and-phone"}); err != nil {
		t.Fatal(err)
	}
	out.next(t, "devices")
	a.acceptDiscoveryLocked(1, token, peers)
	a.acceptDiscoveryLocked(2, "old-group", peers)
	if len(a.peers) != 0 || len(a.store.Get().Routes) != 0 || len(out) > 0 {
		t.Fatal("late discovery undid removal")
	}
	a.acceptDiscoveryLocked(2, token, peers)
	if len(a.peers) != 1 {
		t.Fatal("fresh reply lost")
	}
}

func TestOfflineFileDeliveredExactlyOnce(t *testing.T) {
	a, receiver, out, in, _, phone := pairedEngines(t)
	other, otherEvents := testEngine(t)
	if _, err := other.store.Update(func(c *config.Config) { c.Token = a.store.Get().Token }); err != nil {
		t.Fatal(err)
	}
	b, _ := listen(t, other)
	otherEvents.next(t, "state")
	b.Name = phone.Name
	a.updatePeers([]protocol.DeviceInfo{b})
	out.next(t, "devices")
	path := filepath.Join(t.TempDir(), "只给A.txt")
	if err := os.WriteFile(path, []byte("hello A"), 0600); err != nil {
		t.Fatal(err)
	}
	a.send(command{Op: "send", Target: phone.DeviceID, Kind: "files", Paths: []string{path}})
	out.next(t, "waiting")
	a.peerMu.Lock()
	a.updatePeers([]protocol.DeviceInfo{b, phone})
	a.updatePeers([]protocol.DeviceInfo{phone, b})
	a.peerMu.Unlock()
	a.workers.Wait()
	_, done := in.completed(t, "receive", 1)
	got, err := os.ReadFile(done[0]["path"].(string))
	if err != nil || string(got) != "hello A" {
		t.Fatal("bad payload")
	}
	for dst, want := range map[*engine]int{receiver: 1, other: 0} {
		files, err := os.ReadDir(dst.store.Get().ReceiveDir)
		if err != nil || len(files) != want {
			t.Fatalf("unexpected delivery count %d, want %d", len(files), want)
		}
	}
	if len(otherEvents) != 0 {
		t.Fatal("contacted wrong phone")
	}
}

func TestWaitForOnlyRequestedPhone(t *testing.T) {
	a, _, out, in, _, phone := pairedEngines(t)
	other := phone
	other.DeviceID = "unrelated"
	a.updatePeers([]protocol.DeviceInfo{other})
	out.next(t, "devices")
	a.send(command{Target: phone.DeviceID, Kind: "text", Text: "only A"})
	if out.next(t, "waiting")["id"] == "" {
		t.Fatal("no cancellation handle")
	}
	a.peerMu.Lock()
	a.updatePeers([]protocol.DeviceInfo{other, phone})
	a.updatePeers([]protocol.DeviceInfo{phone})
	a.peerMu.Unlock()
	received, _ := in.completed(t, "receive", 1)
	if received["text"] != "only A" {
		t.Fatal("wrong payload")
	}
}

func TestPresenceAndWaitAtTenSeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, out := testEngine(t)
		p := protocol.DeviceInfo{DeviceID: "A", Name: "same", LANCertFP: "one"}
		b := p
		b.DeviceID = "B"
		a.updatePeers(a.recentPeers([]protocol.DeviceInfo{p, p, b}))
		out.next(t, "devices")
		time.Sleep(10 * time.Second)
		a.updatePeers(a.recentPeers([]protocol.DeviceInfo{b}))
		out.next(t, "devices")
		if len(a.peers) != 2 {
			t.Fatal("lost peer after two misses")
		}
		time.Sleep(5 * time.Second)
		a.send(command{Kind: "files", Target: "A", Paths: []string{"missing"}})
		id := out.next(t, "waiting")["id"].(string)
		a.cancelWait("stale")
		if a.waiting == nil || a.waiting.id != id {
			t.Fatal("cancelled wrong generation")
		}
		time.Sleep(10 * time.Second)
		a.peerMu.Lock()
		a.updatePeers(a.recentPeers([]protocol.DeviceInfo{p, b}))
		if a.waiting != nil || !a.sending {
			t.Fatal("did not resume at +10s")
		}
		a.updatePeers(a.recentPeers([]protocol.DeviceInfo{p, b}))
		a.peerMu.Unlock()
		synctest.Wait()
		starts := 0
		for len(out) > 0 {
			ev := <-out
			if ev["event"] == "status" {
				starts++
			}
		}
		if starts != 1 {
			t.Fatalf("%d starts", starts)
		}
	})
}
func TestWaitCancelledBeforeRediscovery(t *testing.T) {
	for _, op := range []string{"cancel", "pair", "exit"} {
		t.Run(op, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a, out := testEngine(t)
				ctx, stop := context.WithCancel(a.ctx)
				defer stop()
				a.ctx = ctx
				a.send(command{Kind: "text", Target: "A", Text: "do not send"})
				id := out.next(t, "waiting")["id"].(string)
				switch op {
				case "cancel":
					a.cancelWait(id)
				case "pair":
					if err := a.configure(command{Op: "pair", URI: "airclip://pair?target_id=PC&token=other"}); err != nil {
						t.Fatal(err)
					}
				case "exit":
					stop()
				}
				a.updatePeers([]protocol.DeviceInfo{{DeviceID: "A", LANCertFP: "fp"}})
				time.Sleep(16 * time.Second)
				synctest.Wait()
				if a.sending || a.waiting != nil {
					t.Fatal("unexpected resend")
				}
				for len(out) > 0 {
					e := <-out
					if e["event"] == "transfer" || e["event"] == "error" || strings.Contains(fmt.Sprint(e["message"]), "正在发送") {
						t.Fatalf("unexpected %v", e["event"])
					}
				}
			})
		})
	}
}
func TestRetryCannotExpandSelection(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if !retryTypeMatches(command{Paths: []string{file}}) || !retryTypeMatches(command{Paths: []string{dir}, RetryFolder: true}) || retryTypeMatches(command{Paths: []string{dir}}) || retryTypeMatches(command{Paths: []string{file}, RetryFolder: true}) {
		t.Fatal("file type changed")
	}
}
func TestWaitDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, out := testEngine(t)
		a.send(command{Target: "A", Kind: "text", Text: "test"})
		out.next(t, "waiting")
		time.Sleep(15 * time.Second)
		synctest.Wait()
		if out.next(t, "waiting")["id"] != "" || !strings.Contains(out.next(t, "error")["message"].(string), "超时") {
			t.Fatal("missing deadline")
		}
	})
}
