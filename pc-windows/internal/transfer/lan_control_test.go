//go:build windows || darwin

package transfer

import (
	"airclip/pc-windows/internal/protocol"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestExplicitLANReceiver(t *testing.T) {
	tsk := Incoming(protocol.TransferMeta{Mode: protocol.ModeLAN, BatchID: t.Name(), BatchTotal: 1, FromDeviceID: "sender", ToDeviceID: "receiver"})
	defer tsk.Finish(true)
	tsk.EnableLANControl()
	poll := func(state, pause, resume string) lanReply {
		t.Helper()
		r := httptest.NewRequest("POST", "/api/v1/lan/control", nil)
		h := r.Header
		h.Set(controlVersion, "1")
		h.Set(protocol.HeaderFromID, "sender")
		h.Set(protocol.HeaderToID, "receiver")
		h.Set("X-AirClip-Task", tsk.View().ID)
		h.Set("X-AirClip-Side", "send")
		h.Set("X-AirClip-State", state)
		if pause != "" {
			h.Set(pauseHeader, pause)
		}
		if resume != "" {
			h.Set(resumeHeader, resume)
		}
		w := httptest.NewRecorder()
		LANControlV1(w, r)
		var v lanReply
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil || v.Task != tsk.View().ID || v.Version != 1 {
			t.Fatal(w.Code, v)
		}
		return v
	}
	tsk.Control(Paused)
	a := poll(Running, "", "")
	if !validPause(a.Pause) || a.State != Paused {
		t.Fatal(a)
	}
	tsk.Control(Paused)
	b := poll(Running, "", a.Pause)
	if a.Pause == b.Pause || b.State != Paused {
		t.Fatal("old command unpaused newer task")
	}
	if poll(Running, "", b.Pause).State != Running {
		t.Fatal("matching id rejected")
	}
	id := strings.Repeat("a", 32)
	poll(Paused, id, "")
	registry.Lock()
	tsk.lan.seen = time.Now().Add(-2 * time.Second)
	registry.Unlock()
	Apply([]string{tsk.View().ID}, Running, true)
	if poll(Paused, id, "").Resume != "" {
		t.Fatal("offline click queued")
	}
	Apply([]string{tsk.View().ID}, Running, true)
	registry.Lock()
	tsk.lan.click.until = time.Now().Add(-time.Second)
	registry.Unlock()
	if poll(Paused, id, "").Resume != "" {
		t.Fatal("expired click sent")
	}
	Apply([]string{tsk.View().ID}, Running, true)
	if poll(Paused, id, "").Resume != id || poll(Paused, id, "").Resume != "" {
		t.Fatal("expected one echo")
	}
	tsk.Control(Paused)
	c := poll(Running, "", "")
	if poll(Cancelled, "", c.Pause).State != Cancelled || poll(Running, "", c.Pause).State != Cancelled {
		t.Fatal("cancel reversed")
	}
}

func TestExplicitLANLateReply(t *testing.T) {
	job := BeginForPeer(t.Name(), 0, 1, "item", "peer", 1, true, "peer", "local")
	defer job.Finish(true)
	job.EnableLANControl()
	job.Route(protocol.ModeLAN)
	job.Control(Paused)
	first := make(chan string, 1)
	release := make(chan struct{})
	next := make(chan string, 1)
	count := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get(pauseHeader)
		count++
		if count == 1 {
			first <- id
			<-release
		} else {
			select {
			case next <- id:
			default:
			}
			id = ""
		}
		_ = json.NewEncoder(w).Encode(lanReply{Task: job.View().ID, Version: 1, State: Running, Resume: id})
	}))
	defer server.Close()
	stop := job.Sync(t.Context(), server.Client(), server.URL+"/api/v1/lan/control", "synthetic")
	defer stop()
	var old string
	select {
	case old = <-first:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("first poll missing")
	}
	job.Control(Paused)
	close(release)
	select {
	case current := <-next:
		if !validPause(current) || old == current || job.State() != Paused {
			t.Fatal("stale echo released newer pause")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("second poll missing")
	}
}

func TestExplicitLANTLS(t *testing.T) {
	job := BeginForPeer(t.Name(), 0, 1, "sample", "peer", 3, true, "receiver", "sender")
	job.Route(protocol.ModeLAN)
	job.EnableLANControl()
	defer job.Finish(true)
	receiver := Incoming(protocol.TransferMeta{Mode: protocol.ModeLAN, BatchID: t.Name(), BatchTotal: 1, FromDeviceID: "sender", ToDeviceID: "receiver"})
	receiver.EnableLANControl()
	defer receiver.Finish(true)
	server := httptest.NewTLSServer(http.HandlerFunc(LANControlV1))
	defer server.Close()
	receiver.Control(Paused)
	stop := job.Sync(t.Context(), server.Client(), server.URL+"/api/v1/lan/control", "test-group")
	defer stop()
	wait := func(task *Task, check func(View) bool) {
		t.Helper()
		timeout := time.After(4 * time.Second)
		for {
			registry.Lock()
			v, ch := task.view(), task.changed
			registry.Unlock()
			if check(v) {
				return
			}
			select {
			case <-ch:
			case <-timeout:
				t.Fatal("timeout", task.View())
			}
		}
	}
	held := func(v View) bool { return v.RemotePaused }
	free := func(v View) bool { return v.State == Running && !v.RemotePaused }
	wait(job, held)
	job.Control(Running)
	wait(job, free)
	wait(receiver, free)
	job.Control(Paused)
	wait(receiver, held)
	receiver.Control(Running)
	wait(job, free)
	wait(receiver, free)
	job.Control(Paused)
	wait(receiver, held)
	job.Control(Running)
	wait(job, free)
	wait(receiver, free)
	receiver.Control(Paused)
	wait(job, held)
	receiver.Control(Running)
	wait(receiver, free)
	wait(job, free)
}
