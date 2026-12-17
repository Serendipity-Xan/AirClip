package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Re-exec this test binary so that the real main, including its pipes and
// shutdown path, runs in a separate process with the same race instrumentation.
func TestMacNetworkHelperProcess(t *testing.T) {
	home := os.Getenv("AIRCLIP_TEST_MAC_HOME")
	if home == "" {
		return
	}
	os.Args = []string{os.Args[0], home}
	main()
	os.Exit(0) // Do not append the Go test runner's PASS line to the JSON pipe.
}

func isolatedEnv(root string) []string {
	return []string{
		"SystemRoot=" + os.Getenv("SystemRoot"),
		"HOME=" + root, "USERPROFILE=" + root,
		"APPDATA=" + root, "LOCALAPPDATA=" + root,
		"TMPDIR=" + root, "TEMP=" + root, "TMP=" + root,
	}
}

type networkEvent struct {
	Event, ID, Op, DeviceID, ServerURL, Message string
	Session, GroupEpoch                         uint64
	Connected, Disconnected, SendLANOnly        bool
	MB, Hours, RelayMaxThreads                  int
	Devices                                     []struct {
		ID                               string
		LANOnline, ServerOnline, Pending bool
		Mask, PolicyMask, Conflict       int
	}
}

type macProcess struct {
	t       *testing.T
	input   io.WriteCloser
	events  chan networkEvent
	done    chan error
	cancel  context.CancelFunc
	state   networkEvent
	devices networkEvent
	seq     int
}

func startMacProcess(t *testing.T, home, token, wrongToken string) *macProcess {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestMacNetworkHelperProcess$")
	cmd.Dir = home
	cmd.Env = append(isolatedEnv(home), "AIRCLIP_TEST_MAC_HOME="+home)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	p := &macProcess{t: t, input: in, events: make(chan networkEvent, 64), done: make(chan error, 1), cancel: cancel}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(p.events)
		lines := bufio.NewScanner(out)
		lines.Buffer(nil, 1<<20)
		for lines.Scan() {
			var e networkEvent
			if json.Unmarshal(lines.Bytes(), &e) != nil || e.Event == "" {
				t.Error("invalid helper event")
				continue
			}
			switch e.Event {
			case "read", "transfer", "secret", "pairQR", "pairURI":
				t.Errorf("unexpected helper action: %s", e.Event)
			}
			// No secret, QR or pairing operation is requested in this test.
			if bytes.Contains(lines.Bytes(), []byte(token)) || bytes.Contains(lines.Bytes(), []byte(wrongToken)) ||
				bytes.Contains(lines.Bytes(), []byte("airclip://")) || bytes.Contains(lines.Bytes(), []byte(`"qr":`)) || bytes.Contains(lines.Bytes(), []byte(`"token":`)) {
				t.Error("unexpected secret in helper output")
			}
			select {
			case p.events <- e:
			case <-ctx.Done():
			}
		}
		if err := lines.Err(); err != nil {
			t.Error(err)
		}
		p.done <- cmd.Wait()
	}()
	t.Cleanup(p.stop)
	p.write(event{"op": "init", "dir": filepath.Join(home, "inbox")})
	return p
}

func (p *macProcess) stop() {
	if p.input == nil {
		return
	}
	p.input.Close()
	p.input = nil
	select {
	case err := <-p.done:
		if err != nil {
			p.t.Errorf("helper exit: %v", err)
		}
	case <-time.After(6 * time.Second):
		p.cancel()
		<-p.done
		p.t.Error("helper did not exit on EOF")
	}
}

func (p *macProcess) write(req event) {
	p.t.Helper()
	if err := json.NewEncoder(p.input).Encode(req); err != nil {
		p.t.Fatal(err)
	}
}

func (p *macProcess) wait(label string, match func(networkEvent) bool) networkEvent {
	p.t.Helper()
	timeout := time.NewTimer(12 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case e, ok := <-p.events:
			if !ok {
				p.t.Fatalf("helper exited waiting for %s", label)
			}
			if e.Event == "network" {
				p.state = e
			} else if e.Event == "devices" {
				p.devices = e
			}
			if match(e) {
				return e
			}
			if e.Event == "error" && e.Op == "" && strings.HasSuffix(e.Message, "仍可主动探测设备") {
				p.t.Log("LAN discovery responder unavailable, continuing with loopback server")
				continue
			}
			if e.Event == "error" {
				p.t.Fatalf("unexpected helper error for %s while waiting for %s", e.Op, label)
			}
		case <-timeout.C:
			p.t.Fatalf("timeout waiting for %s", label)
		}
	}
}

func (p *macProcess) waitConnected(want bool) {
	p.t.Helper()
	if p.state.Event == "network" && p.state.Connected == want {
		return
	}
	p.wait(fmt.Sprintf("connected=%t", want), func(e networkEvent) bool { return e.Event == "network" && e.Connected == want })
}

func (p *macProcess) waitPeer(id string, online bool, policy, conflict int) {
	p.t.Helper()
	match := func(e networkEvent) bool {
		for _, d := range e.Devices {
			if d.ID != id || d.LANOnline || d.ServerOnline != online || d.Conflict != conflict {
				continue
			}
			if policy >= 0 && d.PolicyMask != policy {
				continue
			}
			if p.state.Disconnected {
				return d.Pending && d.Mask == 1
			}
			return true
		}
		return false
	}
	if !match(p.devices) {
		p.wait(fmt.Sprintf("peer online=%t policy=%d conflict=%d", online, policy, conflict), match)
	}
}

func (p *macProcess) request(op, want string, args event) networkEvent {
	p.t.Helper()
	p.seq++
	id := fmt.Sprintf("req-%d", p.seq)
	if args == nil {
		args = event{}
	}
	args["id"], args["op"], args["groupEpoch"], args["session"] = id, op, p.state.GroupEpoch, p.state.Session
	p.write(args)
	return p.wait(op+" → "+want, func(e networkEvent) bool { return e.ID == id && e.Op == op && e.Event == want })
}
