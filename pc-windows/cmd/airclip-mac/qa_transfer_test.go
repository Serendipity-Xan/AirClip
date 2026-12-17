package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
)

type qaPeer struct {
	a            *engine
	out          events
	p            protocol.DeviceInfo
	bodies       chan []byte
	unavailable  atomic.Bool
	brokenUpload atomic.Bool
	holdRoute    atomic.Bool
	routeGate    chan struct{}
}

func qaSetup(t *testing.T) *qaPeer {
	t.Helper()
	a, out := testEngine(t)
	if _, err := a.store.Update(func(c *config.Config) { c.DeviceName = "qa-source"; c.ServerURL = ""; c.SendLANOnly = true }); err != nil {
		t.Fatal(err)
	}
	a.stage = filepath.Join(t.TempDir(), "staging", "run-qa")
	if err := os.MkdirAll(a.stage, 0700); err != nil {
		t.Fatal(err)
	}
	q := &qaPeer{a: a, out: out, bodies: make(chan []byte, 16), routeGate: make(chan struct{})}
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/lan/ping":
			if q.unavailable.Load() {
				panic(http.ErrAbortHandler)
			}
			json.NewEncoder(w).Encode(protocol.LANPingResponse{OK: true, DeviceID: "and-qa"})
		case lan.PeerRoutePath:
			if q.holdRoute.Load() {
				select {
				case <-q.routeGate:
				case <-r.Context().Done():
					return
				}
			}
			http.NotFound(w, r)
		case "/api/v1/lan/push":
			b, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, "read", 400)
				return
			}
			q.bodies <- b
			if q.brokenUpload.Load() {
				panic(http.ErrAbortHandler)
			}
			json.NewEncoder(w).Encode(protocol.RelayPushResponse{OK: true, Bytes: int64(len(b)), TransferID: "qa"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	t.Cleanup(func() { a.peerMu.Lock(); a.cancelWaitLocked(""); a.peerMu.Unlock(); a.workers.Wait() })
	q.p = protocol.DeviceInfo{DeviceID: "and-qa", Name: "qa", LANCertFP: lan.CertFingerprintDER(s.Certificate().Raw), LANAddrs: []string{s.Listener.Addr().String()}}
	return q
}
func (q *qaPeer) online() {
	q.a.peerMu.Lock()
	defer q.a.peerMu.Unlock()
	q.a.updatePeers([]protocol.DeviceInfo{q.p})
}
func (q *qaPeer) drop(paths ...string) {
	q.a.send(command{Op: "send", Kind: "files", Target: q.p.DeviceID, Paths: paths, StartedAtMs: time.Now().UnixMilli()})
}
func (q *qaPeer) phases() map[string]int {
	q.a.workers.Wait()
	m := map[string]int{}
	for len(q.out) > 0 {
		e := <-q.out
		if e["event"] == "transfer" {
			m[e["phase"].(string)]++
		}
	}
	return m
}
func qaFile(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}
func qaZip(t *testing.T, b []byte, name string) string {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	f, err := z.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
func TestQADropMergeAndRepeat(t *testing.T) {
	q := qaSetup(t)
	base := t.TempDir()
	folder := filepath.Join(base, "文档")
	nested := qaFile(t, filepath.Join(folder, "子目录", "数据.txt"), "v1")
	plain := qaFile(t, filepath.Join(base, "文档.zip"), "plain")
	q.drop(plain)
	first := q.out.next(t, "waiting")
	q.drop(plain, folder)
	merged := q.out.next(t, "waiting")
	if first["id"] != merged["id"] || merged["total"] != float64(2) {
		t.Fatal(merged)
	}
	q.online()
	if m := q.phases(); m["success"] != 2 || len(q.bodies) != 2 {
		t.Fatalf("%v pushes=%d", m, len(q.bodies))
	}
	x, y := <-q.bodies, <-q.bodies
	if string(y) == "plain" {
		x, y = y, x
	}
	if string(x) != "plain" || qaZip(t, y, "文档/子目录/数据.txt") != "v1" {
		t.Fatal("mixed payload")
	}
	for _, v := range []string{"v2", "v3", "v4"} {
		qaFile(t, nested, v)
		q.drop(folder)
		if m := q.phases(); m["success"] != 1 || len(q.bodies) != 1 || qaZip(t, <-q.bodies, "文档/子目录/数据.txt") != v {
			t.Fatalf("repeat %s %v", v, m)
		}
	}
	if files, err := os.ReadDir(q.a.stage); err != nil || len(files) != 0 {
		t.Fatal("staging leak", err)
	}
}
func TestQAWaitCancelAndRecover(t *testing.T) {
	q := qaSetup(t)
	p := qaFile(t, filepath.Join(t.TempDir(), "send.txt"), "only-once")
	q.drop(p)
	id := q.out.next(t, "waiting")["id"].(string)
	q.a.cancelWait(id)
	q.unavailable.Store(true)
	q.online()
	q.phases()
	q.drop(p)
	q.a.cancelWait(id)
	q.phases()
	if len(q.bodies) != 0 || q.a.waiting == nil {
		t.Fatal("unexpected delivery or stale cancel")
	}
	q.unavailable.Store(false)
	q.online()
	if m := q.phases(); m["success"] != 1 || len(q.bodies) != 1 || string(<-q.bodies) != "only-once" {
		t.Fatal(m)
	}
}
func TestQAInterruptedAckThenNextDrop(t *testing.T) {
	q := qaSetup(t)
	q.online()
	p := qaFile(t, filepath.Join(t.TempDir(), "send.txt"), "first")
	q.brokenUpload.Store(true)
	q.drop(p)
	if m := q.phases(); m["failed"] != 1 || m["success"] != 0 || len(q.bodies) != 1 || string(<-q.bodies) != "first" {
		t.Fatal(m)
	}
	q.brokenUpload.Store(false)
	q.drop(qaFile(t, p, "second"))
	if m := q.phases(); m["success"] != 1 || len(q.bodies) != 1 || string(<-q.bodies) != "second" {
		t.Fatal(m)
	}
}
func TestQACancelRunningThenResend(t *testing.T) {
	q := qaSetup(t)
	q.online()
	q.holdRoute.Store(true)
	p := qaFile(t, filepath.Join(t.TempDir(), "task.txt"), "resend")
	q.drop(p)
	for {
		select {
		case e := <-q.out:
			if e["phase"] != "running" {
				continue
			}
			q.a.control(command{Op: "cancel", ID: e["id"].(string)})
		case <-time.After(2 * time.Second):
			t.Fatal("no active task")
		}
		break
	}
	close(q.routeGate)
	if m := q.phases(); m["cancelled"] != 1 || m["success"] != 0 || len(q.bodies) > 0 {
		t.Fatalf("cancel %v uploads=%d", m, len(q.bodies))
	}
	q.drop(p)
	if m := q.phases(); m["success"] != 1 || len(q.bodies) != 1 {
		t.Fatal(m)
	}
}

func TestQADeadlineNoLateSend(t *testing.T) {
	q := qaSetup(t)
	p := qaFile(t, filepath.Join(t.TempDir(), "late.txt"), "late")
	q.a.send(command{Op: "send", Kind: "files", Target: q.p.DeviceID, Paths: []string{p}, StartedAtMs: time.Now().Add(-14800 * time.Millisecond).UnixMilli()})
	q.out.next(t, "waiting")
	if q.out.next(t, "waiting")["id"] != "" || q.out.next(t, "transfer")["phase"] != "failed" {
		t.Fatal("timeout missing")
	}
	q.online()
	if m := q.phases(); len(q.bodies) != 0 || m["success"] != 0 {
		t.Fatal("late upload")
	}
}

func TestQAWaitSourceChanged(t *testing.T) {
	for _, change := range []string{"file-to-folder", "same-size-file", "folder", "missing", "link", "picker"} {
		t.Run(change, func(t *testing.T) {
			q := qaSetup(t)
			base := t.TempDir()
			p := filepath.Join(base, "report")
			if change == "folder" {
				qaFile(t, filepath.Join(p, "old.txt"), "original")
			} else {
				qaFile(t, p, "original")
			}
			total := 1
			if change == "picker" {
				q.a.send(command{Op: "send", Kind: "files", Target: q.p.DeviceID, Paths: []string{p}})
			} else {
				q.drop(qaFile(t, filepath.Join(base, "first"), "unchanged"))
				q.out.next(t, "waiting")
				q.drop(p)
				total = 2
			}
			q.out.next(t, "waiting")
			if err := os.Rename(p, p+".old"); err != nil {
				t.Fatal(err)
			}
			switch change {
			case "file-to-folder", "folder", "picker":
				qaFile(t, filepath.Join(p, "other.txt"), "unselected")
			case "same-size-file":
				old, err := os.Stat(p + ".old")
				if err != nil {
					t.Fatal(err)
				}
				qaFile(t, p, "replaced")
				if err := os.Chtimes(p, old.ModTime(), old.ModTime()); err != nil {
					t.Fatal(err)
				}
				q.drop(p) // A duplicate must not refresh the first identity.
			case "link":
				if err := os.Symlink(p+".old", p); err != nil {
					t.Skipf("cannot create symlink: %v", err)
				}
			}
			q.online()
			if m := q.phases(); m["failed"] != total || m["success"] != 0 || len(q.bodies) != 0 {
				t.Fatalf("phases=%v uploads=%d", m, len(q.bodies))
			}
		})
	}
}
