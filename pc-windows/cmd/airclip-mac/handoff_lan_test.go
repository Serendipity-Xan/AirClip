// AirClip PR #9 (b2b32e5). Use as an extra test file in cmd/airclip-mac.
// All traffic is local. No production services, real profiles or Finder needed.
package main

import (
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
)

// Real receiver. Withhold just the HTTP reply, then cancel the local task.
func TestHandoffSmallLANCancelAfterSave(t *testing.T) {
	a, out := testEngine(t)
	b, _ := testEngine(t)
	if _, err := a.store.Update(func(c *config.Config) { c.SendLANOnly = true; c.ServerURL = "" }); err != nil {
		t.Fatal(err)
	}
	if _, err := b.store.Update(func(c *config.Config) { c.Token = a.store.Get().Token; c.DisableClipboardWrite = true }); err != nil {
		t.Fatal(err)
	}
	peer, client := listen(t, b)
	if err := b.server.EnableLANReceipts(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "https", Host: peer.LANAddrs[0]})
	proxy.Transport = client.Transport
	reached, release := make(chan struct{}, 1), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	var pushes atomic.Int32
	proxy.ModifyResponse = func(r *http.Response) error {
		if r.Request.URL.Path == "/api/v1/lan/push" && r.StatusCode == 200 {
			if pushes.Add(1) != 1 {
				t.Error("duplicate commit")
				return nil
			}
			reached <- struct{}{}
			select {
			case <-release:
			case <-time.After(8 * time.Second):
				t.Error("release timeout")
			}
		}
		return nil
	}
	srv := httptest.NewTLSServer(proxy)
	t.Cleanup(srv.Close)
	defer unblock()
	peer.LANCertFP = lan.CertFingerprintDER(srv.Certificate().Raw)
	peer.LANAddrs = []string{srv.Listener.Addr().String()}
	a.updatePeers([]protocol.DeviceInfo{peer})
	out.next(t, "devices")
	path := qaFile(t, filepath.Join(t.TempDir(), "sample.bin"), "sample")
	a.send(command{Op: "send", Kind: "files", Target: peer.DeviceID, Paths: []string{path}})
	run := waitForEvent(t, out, func(e event) bool { return e["phase"] == "running" })
	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		t.Fatal("no HTTP 200")
	}
	body, err := os.ReadFile(filepath.Join(b.store.Get().ReceiveDir, "sample.bin"))
	if err != nil || string(body) != "sample" {
		t.Fatal("receiver did not save expected bytes", err)
	}
	a.control(command{Op: "cancel", ID: run["id"].(string)})
	unblock()
	a.workers.Wait()
	terminals := 0
	for len(out) > 0 {
		e := <-out
		if e["event"] == "status" && e["message"] == "已取消发送" {
			t.Error("unqualified cancellation notice after receiver commit")
		}
		if e["event"] != "transfer" || e["id"] != run["id"] || e["phase"] == "running" || e["phase"] == "paused" {
			continue
		}
		terminals++
		if e["unconfirmed"] != true {
			t.Errorf("receiver saved file but phase=%v unconfirmed=%v", e["phase"], e["unconfirmed"])
		}
	}
	if terminals != 1 || pushes.Load() != 1 {
		t.Errorf("terminals=%d committed=%d", terminals, pushes.Load())
	}
}
