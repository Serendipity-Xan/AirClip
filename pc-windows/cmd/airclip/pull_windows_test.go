package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
	"airclip/pc-windows/internal/transfer"
)

func switchPullGroup(t *testing.T, store *config.Store, aba bool) {
	t.Helper()
	tokens := []string{config.GenerateToken()}
	if aba {
		tokens = append(tokens, store.Get().Token)
	}
	for _, token := range tokens {
		if _, err := store.Update(func(c *config.Config) { c.Token = token }); err != nil {
			t.Fatal(err)
		}
	}
}

func TestWindowsPullAuthenticatedSnapshot(t *testing.T) {
	store, err := config.NewStore(filepath.Join(t.TempDir(), "config.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	old := store.Get()
	switchPullGroup(t, store, true)
	reads := 0
	p := &windowsPull{store: store, read: func() (clipboard.Content, error) {
		reads++
		return clipboard.Content{Kind: clipboard.ContentText, Text: "sample"}, nil
	}}
	if got := p.authenticatedSnapshot("phone", true, old); got.Kind != "error" || reads != 0 {
		t.Fatal("stale authentication initiated a clipboard read")
	}
	if got := p.authenticatedSnapshot("phone", true, store.Get()); got.Kind != "text" || string(got.Body) != "sample" || reads != 1 {
		t.Fatal("fresh authentication could not read text")
	}
}

type pullDelivery struct {
	meta protocol.TransferMeta
	data []byte
}

type pullSink chan pullDelivery

func (s pullSink) Ingest(meta protocol.TransferMeta, body io.Reader) (int64, error) {
	data, err := io.ReadAll(body)
	s <- pullDelivery{meta, data}
	return int64(len(data)), err
}

func TestWindowsPullDispatch(t *testing.T) {
	for _, stage := range []string{"normal", "wrong-target", "changed", "ABA", "hidden", "blocked", "replaced-file", "changed-after-routing-start"} {
		t.Run(stage, func(t *testing.T) {
			store, err := config.NewStore(filepath.Join(t.TempDir(), "config.json"), "")
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := store.Update(func(c *config.Config) { c.DefaultTargetID = "phone-b"; c.SendLANOnly = true; c.ServerURL = "" })
			if err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(t.TempDir(), "sample.bin")
			if err := os.WriteFile(file, []byte("sample"), 0600); err != nil {
				t.Fatal(err)
			}
			type queued struct {
				r        pullRequest
				paths    []string
				approved []os.FileInfo
			}
			ch := make(chan queued, 1)
			p := &windowsPull{store: store, read: func() (clipboard.Content, error) {
				return clipboard.Content{Kind: clipboard.ContentFiles, Files: []string{file}}, nil
			}, dispatch: func(r pullRequest, paths []string, approved []os.FileInfo) { ch <- queued{r, paths, approved} }}
			if got := p.authenticatedSnapshot("phone-a", true, cfg); got.Kind != "queued" || len(got.Body) != 0 {
				t.Fatal("request not queued")
			}
			var q queued
			select {
			case q = <-ch:
			case <-time.After(time.Second):
				t.Fatal("dispatch never ran")
			}
			if q.r.peer != "phone-a" || q.r.network().Token == "" {
				t.Fatal("wrong requester or group")
			}
			cert, err := lan.LoadOrCreateCert(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			sink := make(pullSink, 4)
			phone := config.DefaultConfig()
			phone.Token = cfg.Token
			phone.DeviceID = "phone-a"
			phone.ServerURL = ""
			srv, err := lan.StartServer(0, cert, func() config.Config { return phone }, sink)
			if err != nil {
				t.Fatal(err)
			}
			defer srv.Close(context.Background())
			target := protocol.DeviceInfo{DeviceID: phone.DeviceID, LANOnly: true, LANCertFP: cert.Fingerprint, LANAddrs: []string{fmt.Sprintf("127.0.0.1:%d", srv.Port())}}
			client := sender.New(q.r.network, store)
			started := false
			client.OnTask = func(task *transfer.Task, kind, path string) {
				started = true
				if stage == "changed-after-routing-start" {
					switchPullGroup(t, store, true)
				}
			}
			switch stage {
			case "wrong-target":
				target.DeviceID = cfg.DefaultTargetID
			case "changed", "ABA":
				switchPullGroup(t, store, stage == "ABA")
			case "hidden", "blocked":
				if _, err := store.Update(func(c *config.Config) {
					if stage == "hidden" {
						c.HiddenDeviceIDs = []string{q.r.peer}
					} else {
						c.Routes = map[string]config.Route{q.r.peer: {Mask: config.Relay}}
					}
				}); err != nil {
					t.Fatal(err)
				}
			case "replaced-file":
				if err := os.Rename(file, file+".old"); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte("new"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			res, err := q.r.sendFiles(t.Context(), client, target, q.paths, q.approved)
			if stage == "normal" {
				if err != nil || res.Count != 1 || res.Mode != protocol.ModeLAN || res.Bytes != 6 || len(sink) != 1 {
					t.Fatalf("wrong LAN delivery %v", err)
				}
				got := <-sink
				if got.meta.FromDeviceID != cfg.DeviceID || got.meta.ToDeviceID != phone.DeviceID || string(got.data) != "sample" {
					t.Fatal("wrong source, destination or bytes")
				}
				t.Logf("requester=A default=B copies=1 size=%d route=%s SHA256=%x", len(got.data), res.Mode, sha256.Sum256(got.data))
			} else if err == nil || len(sink) != 0 || started != (stage == "changed-after-routing-start") {
				t.Fatalf("unsafe dispatch started=%v received=%d err=%v", started, len(sink), err)
			}
		})
	}
}

func TestWindowsPullChangedWhileReading(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sample.bin")
	if err := os.WriteFile(path, []byte("sample"), 0600); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]clipboard.Content{
		"text":  {Kind: clipboard.ContentText, Text: "text"},
		"image": {Kind: clipboard.ContentImage, PNGBytes: []byte("image")},
		"files": {Kind: clipboard.ContentFiles, Files: []string{path}},
	} {
		for _, aba := range []bool{false, true} {
			t.Run(name+map[bool]string{false: "-change", true: "-ABA"}[aba], func(t *testing.T) {
				store, err := config.NewStore(filepath.Join(t.TempDir(), "config.json"), "")
				if err != nil {
					t.Fatal(err)
				}
				p := &windowsPull{store: store, read: func() (clipboard.Content, error) {
					switchPullGroup(t, store, aba)
					return content, nil
				}, dispatch: func(pullRequest, []string, []os.FileInfo) {}}
				got := p.snapshot("phone", true)
				if got.Kind != "error" || len(got.Body) != 0 || got.Filename != "" {
					t.Fatalf("stale pull returned %s", got.Kind)
				}
			})
		}
	}
}
