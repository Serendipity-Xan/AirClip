package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
	"airclip/pc-windows/internal/transfer"
)

func pausePoll(t *testing.T, id, state string) (string, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/lan/control", nil)
	req.Header.Set("X-AirClip-Task", transfer.Key(id, 0))
	req.Header.Set("X-AirClip-State", state)
	w := httptest.NewRecorder()
	transfer.LANControl(w, req)
	var reply struct{ State, Group string }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &reply) != nil {
		t.Fatalf("bad control response %d", w.Code)
	}
	return reply.State, reply.Group
}

func TestAuditSimultaneousPause(t *testing.T) {
	a, ch := testEngine(t)
	id := transferID()
	job := transfer.Begin(id, 0, 1, "sample.bin", "phone", 6, false)
	a.track(id, job, "phone", "file", "")
	a.control(command{Op: "pause", ID: id})
	ch.phase(t, "paused")
	pausePoll(t, id, transfer.Paused)
	a.report(false)
	if e := ch.phase(t, "paused"); e["remotePaused"] != true || e["localPaused"] != true || e["pausable"] != true {
		t.Fatal("missing local release while both sides paused", e)
	}
	a.control(command{Op: "resume", ID: id})
	if e := ch.phase(t, "paused"); e["localPaused"] != false || e["pausable"] != false || e["remotePaused"] != true || job.State() != transfer.Running {
		t.Fatal("local resume cleared the peer hold or left the local hold", e)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancel()
	if err := job.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("transfer moved before remote resume", err)
	}
	if state, _ := pausePoll(t, id, transfer.Running); state != transfer.Running || job.View().RemotePaused {
		t.Fatal("second resume did not release transfer")
	}
	a.report(false)
	ch.phase(t, "running")
}

func TestAuditWholeThenOne(t *testing.T) {
	a, ch := testEngine(t)
	id := transferID()
	job := transfer.Begin(id, 0, 2, "one.bin", "phone", 6, false)
	a.track(id, job, "phone", "file", "")
	a.control(command{Op: "pause", IDs: []string{id}, Whole: true})
	if e := ch.phase(t, "paused"); e["wholePaused"] != true {
		t.Fatal("batch hold missing from event", e)
	}
	if state, group := pausePoll(t, id, transfer.Running); state != transfer.Paused || !strings.HasSuffix(group, "/paused") {
		t.Fatal("missing initial batch pause", state, group)
	}
	a.control(command{Op: "resume", ID: id})
	if state, group := pausePoll(t, id, transfer.Running); state != transfer.Running || !strings.HasSuffix(group, "/running") || job.View().WholePaused {
		t.Fatal("queued item has no receiver to release it", state, group)
	}
}

// Pause before the first multipart init returns. The second file has no
// receiver yet, so only the first file can deliver the group commands.
type pauseAtInit struct{ *macReceiver }

func (r pauseAtInit) OnIncoming(m protocol.TransferMeta, task *transfer.Task, token string) bool {
	if !r.macReceiver.OnIncoming(m, task, token) {
		return false
	}
	if m.BatchIndex == 0 {
		r.control(command{Op: "pause", IDs: []string{m.TransferID}, Whole: true})
	}
	return true
}

type pauseEndpoint struct {
	Peer  protocol.DeviceInfo
	Token string
}

// Keep the two process-wide registries independent. The only way the sender
// can observe the pause and resume is through the real TLS control channel.
func TestSerialPauseLoopback(t *testing.T) {
	if os.Getenv("AIRCLIP_TEST_PAUSE_SENDER") == "1" {
		runPauseSender(t)
		return
	}
	a, in := testEngine(t)
	cert, err := lan.LoadOrCreateCert(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := pauseAtInit{clipboardReceiver(t, a)}
	defer r.Close()
	srv, err := lan.StartServer(0, cert, a.store.Get, r, a.store)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { a.stopTransfers(); _ = srv.Close(context.Background()) }()
	a.server = srv
	cfg := a.store.Get()
	peer := protocol.DeviceInfo{DeviceID: cfg.DeviceID, LANCertFP: cert.Fingerprint, LANAddrs: []string{fmt.Sprintf("127.0.0.1:%d", srv.Port())}}
	input, err := json.Marshal(pauseEndpoint{peer, cfg.Token})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSerialPauseLoopback$")
	cmd.Env = append(os.Environ(), "AIRCLIP_TEST_PAUSE_SENDER=1")
	cmd.Stdin = bytes.NewReader(input)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var logs strings.Builder
	queued := false
	scanner := bufio.NewScanner(out)
	for scanner.Scan() {
		var e event
		if json.Unmarshal(scanner.Bytes(), &e) != nil {
			logs.WriteString(scanner.Text() + "\n")
			continue
		}
		if !queued && e["index"] == float64(1) && e["remotePaused"] == true && e["done"] == float64(0) && e["route"] == "" {
			queued = true
			first := in.phase(t, "paused")["id"].(string)
			a.control(command{Op: "resume", ID: first})
			a.control(command{Op: "resume", IDs: []string{first}, Whole: true})
		}
	}
	if err := cmd.Wait(); err != nil || scanner.Err() != nil || !queued {
		t.Fatalf("queued=%t child=%v stream=%v %s %s", queued, err, scanner.Err(), logs.String(), stderr.String())
	}
	seen := map[int]bool{}
	for len(seen) < 2 {
		select {
		case e := <-in:
			if e["event"] != "transfer" || e["phase"] != "success" {
				continue
			}
			index := int(e["index"].(float64))
			data, err := os.ReadFile(e["path"].(string))
			if err != nil || e["route"] != protocol.ModeLAN || sha256.Sum256(data) != sha256.Sum256(pauseData(index)) {
				t.Fatal("wrong file or route", index, err)
			}
			seen[index] = true
		case <-ctx.Done():
			t.Fatal("missing received files", seen)
		}
	}
}

func pauseData(index int) []byte {
	return bytes.Repeat([]byte{byte(index + 1)}, sender.LANMultipartThreshold+1)
}

func runPauseSender(t *testing.T) {
	var target pauseEndpoint
	if json.NewDecoder(os.Stdin).Decode(&target) != nil || len(target.Peer.LANAddrs) != 1 || !strings.HasPrefix(target.Peer.LANAddrs[0], "127.0.0.1:") {
		t.Fatal("invalid loopback receiver")
	}
	target.Peer.LANOnly = true
	a, _ := testEngine(t)
	a.bridge.out = json.NewEncoder(os.Stdout)
	if _, err := a.store.Update(func(c *config.Config) { c.Token = target.Token; c.SendLANOnly = true }); err != nil {
		t.Fatal(err)
	}
	s := sender.New(a.store.Network, a.store)
	s.OnTask = func(job *transfer.Task, kind, path string) {
		a.track(transferID(), job, target.Peer.DeviceID, kind, path)
	}
	dir := t.TempDir()
	var paths []string
	for index := range 2 {
		path := filepath.Join(dir, fmt.Sprintf("sample%d.bin", index))
		if err := os.WriteFile(path, pauseData(index), 0600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	res, err := s.SendFiles(t.Context(), target.Peer, paths, protocol.SyncSourceShare)
	if err != nil || res.Count != 2 || res.Mode != protocol.ModeLAN {
		t.Fatal("loopback transfer failed", err)
	}
}
