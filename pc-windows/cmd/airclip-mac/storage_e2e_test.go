package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

// Separate process for the actual service. Record only the Mac sender's
// request bodies. Test peer registration and verification use the origin.
func TestStoragePermitEndToEnd(t *testing.T) {
	s := newMacRelayServer(t)
	for _, peer := range []string{"phone-A", "phone-B"} {
		body, _ := json.Marshal(protocol.DeviceInfo{DeviceID: peer, Name: "same", Platform: "android"})
		req, err := http.NewRequestWithContext(t.Context(), "POST", s.base+"/api/v1/devices/register", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+s.token)
		res, err := s.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatal(res.StatusCode)
		}
	}
	origin, _ := url.Parse(s.base)
	origin.Path = ""
	reverse := httputil.NewSingleHostReverseProxy(origin)
	reverse.Transport = s.client.Transport
	var permits, pushes, inits, puts, total atomic.Int64
	recorder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, testPrefix+"/api/v1/relay/")
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		r.Body.Close()
		r.Body = io.NopCloser(bytes.NewReader(b))
		total.Add(int64(len(b)))
		if (path == "authorize" || path == "push" || path == "multipart/init") && r.Header.Get(protocol.HeaderToID) != "phone-A" {
			t.Error("wrong target")
		}
		switch {
		case path == "authorize":
			permits.Add(1)
			if len(b) != 0 {
				t.Error("preflight carried content")
			}
		case path == "push":
			pushes.Add(1)
		case path == "multipart/init":
			inits.Add(1)
		case strings.HasPrefix(path, "multipart/") && r.Method == "PUT":
			puts.Add(1)
		case strings.HasSuffix(path, "/complete"), path == "control":
		default:
			t.Error("unexpected route", path)
			http.NotFound(w, r)
			return
		}
		reverse.ServeHTTP(w, r)
	}))
	defer recorder.Close()
	a, out := storageTestEngine(t, recorder.URL+testPrefix)
	if _, err := a.store.Update(func(c *config.Config) { c.Token = s.token; c.RelayMaxThreads = 6 }); err != nil {
		t.Fatal(err)
	}
	// Changing the token restores the new group's routes on Windows. Install
	// the same-name peers only after the group switch has completed.
	if _, err := a.store.Update(configureStoragePeers); err != nil {
		t.Fatal(err)
	}
	pending := func(id string) []protocol.TransferMeta {
		var list struct{ Items []protocol.TransferMeta }
		s.api("relay/pending?device_id="+id, &list)
		return list.Items
	}
	files := map[string]string{"one.bin": "single", "large.bin": strings.Repeat("test", 800001)}
	var paths []string
	for name, data := range files {
		paths = append(paths, qaFile(t, filepath.Join(t.TempDir(), name), data))
	}
	req := command{Op: "send", Target: "phone-A", Kind: "files", Paths: paths}
	cfg := a.store.Get()
	if cfg.DefaultTargetID != "phone-B" || req.Target != "phone-A" {
		t.Fatal("explicit recipient must differ from default")
	}
	for _, id := range []string{req.Target, cfg.DefaultTargetID} {
		r := cfg.Routes[id]
		if r.Name != "same" || r.Mask != config.Local|config.Relay || cfg.Allowed(id) != r.Mask {
			t.Fatal("missing same-name LAN + relay route", id)
		}
	}
	a.send(req)
	old := storageChoice(t, out)
	a.cancelWait(old.ID)
	out.next(t, "waiting")
	out.next(t, "status")
	a.send(req)
	choice := storageChoice(t, out)
	a.storeWait(old)
	a.workers.Wait()
	if permits.Load() != 0 || total.Load() != 0 || len(pending("phone-A")) != 0 || len(pending("phone-B")) != 0 {
		t.Fatal("stale selection reached server")
	}
	a.storeWait(choice)
	a.storeWait(choice)
	a.workers.Wait()
	stored := map[string]bool{}
	for len(out) > 0 {
		e := <-out
		if e["event"] == "error" || e["phase"] == "success" || e["phase"] == "failed" {
			t.Fatal("unexpected result", e["message"])
		}
		if e["phase"] == "stored" && e["target"] == "phone-A" && e["route"] == "offline" {
			stored[e["id"].(string)] = true
		}
	}
	list := pending("phone-A")
	if len(list) != 2 || len(stored) != 2 || len(pending("phone-B")) != 0 || permits.Load() != 2 || pushes.Load() != 1 || inits.Load() != 1 || puts.Load() < 2 || total.Load() != int64(len(files["one.bin"])+len(files["large.bin"])) {
		t.Fatalf("pending=%d stored=%d grants=%d pushes=%d inits=%d puts=%d bytes=%d", len(list), len(stored), permits.Load(), pushes.Load(), inits.Load(), puts.Load(), total.Load())
	}
	t.Logf("stale grants/bytes=0/0; current grants=%d push=%d init=%d PUT=%d pending A/B=2/0", permits.Load(), pushes.Load(), inits.Load(), puts.Load())
	for _, m := range list {
		get, err := http.NewRequestWithContext(t.Context(), "GET", s.base+"/api/v1/relay/pull/"+url.PathEscape(m.TransferID), nil)
		if err != nil {
			t.Fatal(err)
		}
		get.Header.Set("Authorization", "Bearer "+s.token)
		resp, err := s.client.Do(get)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		want, ok := files[m.Filename]
		if !ok || err != nil || resp.StatusCode != 200 || m.BatchID != list[0].BatchID || m.ToDeviceID != "phone-A" || m.Size != int64(len(data)) || sha256.Sum256(data) != sha256.Sum256([]byte(want)) {
			t.Fatal("wrong spool contents", err)
		}
		t.Logf("spool peer=%s kind=%s bytes=%d SHA256=%x", m.ToDeviceID, m.Kind, len(data), sha256.Sum256(data))
		delete(files, m.Filename)
	}
}
