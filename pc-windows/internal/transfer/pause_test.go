package transfer

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"airclip/pc-windows/internal/protocol"
)

func TestPauseGroupIsolation(t *testing.T) {
	batch := t.Name()
	receive := func(i int, from string) *Task {
		task := Incoming(protocol.TransferMeta{BatchID: batch, BatchIndex: i, BatchTotal: 5, FromDeviceID: from, FromDeviceName: "phone"})
		t.Cleanup(func() { task.Finish(true) })
		return task
	}
	first, second, single, unrelated := receive(0, "a"), receive(1, "a"), receive(2, "a"), receive(3, "b")
	single.Control(Paused)
	both := map[string]*Task{"first": first, "second": second}
	ApplyInstances(both, Paused, true)
	ApplyInstances(map[string]*Task{"other": unrelated}, Paused, true)
	stamp := second.lastGroup
	ApplyInstances(map[string]*Task{"first": first}, Running, false)
	if !first.View().WholePaused || first.State() != Running || second.State() != Paused {
		t.Fatal("detail resume unexpectedly released another receiver")
	}
	ApplyInstances(map[string]*Task{"second": second}, Running, false)
	if first.View().WholePaused || first.groupCommand != second.groupCommand || second.lastGroup <= stamp || !strings.HasSuffix(first.groupCommand, "/running") {
		t.Fatal("missing newer resume on all control streams")
	}
	if single.State() != Paused || single.groupCommand != "" || !unrelated.View().WholePaused {
		t.Fatal("overrode separate item or device")
	}
	ApplyInstances(both, Paused, true)
	first.Control(Running)
	ApplyInstances(both, Running, true)
	if first.View().WholePaused || second.View().WholePaused || first.groupCommand != second.groupCommand {
		t.Fatal("running receiver did not forward list resume")
	}
	ApplyInstances(both, Paused, true)
	first.Control(Running)
	second.Control(Cancelled)
	if first.View().WholePaused || second.State() != Cancelled || !strings.HasSuffix(second.groupCommand, "/running") {
		t.Fatal("detail cancel stranded queue or was undone")
	}
	ApplyInstances(map[string]*Task{"first": first}, Paused, true)
	ApplyInstances(map[string]*Task{"first": first}, Cancelled, true)
	if !strings.HasSuffix(first.groupCommand, "/cancelled") {
		t.Fatal("whole cancel replaced by resume")
	}
}

func TestPausePeerAndLegacyControl(t *testing.T) {
	meta := protocol.TransferMeta{BatchID: t.Name(), BatchTotal: 2, FromDeviceID: "first", FromDeviceName: "phone"}
	old := Incoming(meta)
	defer old.Finish(true)
	poll := func(from, state string) int {
		r := httptest.NewRequest(http.MethodPost, "/api/v1/lan/control", nil)
		r.Header.Set("X-AirClip-Task", old.View().ID)
		r.Header.Set("X-AirClip-State", state)
		r.Header.Set(protocol.HeaderFromID, from)
		w := httptest.NewRecorder()
		LANControl(w, r)
		return w.Code
	}
	if poll("", Paused) != 200 || !old.View().RemotePaused {
		t.Fatal("legacy control rejected for unambiguous key")
	}
	meta.FromDeviceID = "second"
	current := Incoming(meta)
	defer current.Finish(true)
	if poll("", Cancelled) != 404 || poll("other", Cancelled) != 404 || poll("first", Running) != 200 || old.View().RemotePaused || current.State() != Running {
		t.Fatal("cancel crossed device boundary")
	}
	if poll("second", Paused) != 200 || !current.View().RemotePaused {
		t.Fatal("control rejected for matching device")
	}
	if poll("first", Cancelled) != 200 || old.State() != Cancelled || current.State() != Running || !current.View().RemotePaused {
		t.Fatal("same wire key replaced another device's control stream")
	}
	retry := Incoming(meta)
	defer retry.Finish(true)
	current.Finish(true)
	current.Release()
	if poll("second", Paused) != 200 || !retry.View().RemotePaused || current.State() != Done {
		t.Fatal("old instance released new receiver")
	}
}

func TestPauseQueuedSender(t *testing.T) {
	send := func(index int, peer string) *Task {
		task := BeginForPeer(t.Name(), index, 5, "sample", "phone", 9<<20, true, peer, "local")
		t.Cleanup(func() { task.Finish(true) })
		return task
	}
	first, queued, separate, other, local := send(0, "a"), send(1, "a"), send(2, "a"), send(3, "b"), send(4, "a")
	reply := func(job *Task, group, state string) {
		registry.Lock()
		defer registry.Unlock()
		job.remoteGroup(group)
		job.change(state, true)
	}
	local.Control(Paused)
	reply(separate, "", Paused)
	reply(first, "10/paused", Paused)
	if !queued.View().RemotePaused || other.View().RemotePaused {
		t.Fatal("missing or cross-device batch pause")
	}
	reply(first, "11/running", Running)
	reply(first, "10/paused", Running)
	if queued.View().RemotePaused || !separate.View().RemotePaused || local.State() != Paused {
		t.Fatal("stale group command or individually paused file released")
	}
	reply(first, "12/paused", Paused)
	reply(first, "12/paused", Running) // old peer resumes one item and never replaces its group command
	if !queued.View().RemotePaused || first.View().RemotePaused {
		t.Fatal("legacy reply overwrote detail or queue hold")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- queued.Wait(ctx) }()
	first.Finish(true)
	if err := <-result; err != nil || !separate.View().RemotePaused || local.State() != Paused {
		t.Fatal("last control stream ended without releasing only the queue", err)
	}
	reply(queued, "13/paused", Paused)
	reply(queued, "14/cancelled", Cancelled)
	if queued.State() != Cancelled || separate.State() != Cancelled || local.State() != Cancelled || other.State() != Running {
		t.Fatal("batch cancellation scope")
	}
}

// A relay has no receiver for the next queued file and answers its first
// polls with running and no group. A different stream still owns the pause.
func TestPauseRelayEmptyPoll(t *testing.T) {
	first := Begin(t.Name(), 0, 3, "first", "peer", 1, true)
	second := Begin(t.Name(), 1, 3, "second", "peer", 1, true)
	queued := Begin(t.Name(), 2, 3, "queued", "peer", 1, true)
	defer second.Finish(true)
	defer queued.Finish(true)
	registry.Lock()
	first.remoteGroup("10/paused")
	first.change(Running, true)
	second.remoteGroup("10/paused")
	second.change(Paused, true)
	registry.Unlock()
	first.Finish(true)
	queued.Route(protocol.ModeStream)
	polls := make(chan struct{}, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-AirClip-Task") != queued.View().ID || r.Header.Get("X-AirClip-Side") != "send" {
			t.Error("wrong control stream")
		}
		_, _ = io.WriteString(w, `{"state":"running","group":""}`)
		polls <- struct{}{}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	stop := queued.Sync(ctx, server.Client(), server.URL, "fixture")
	defer stop()
	// Sync is sequential, so a second request proves the first response was applied.
	for range 2 {
		select {
		case <-polls:
		case <-ctx.Done():
			t.Fatal("relay control was not polled")
		}
	}
	if !queued.View().RemotePaused {
		t.Fatal("relay placeholder unblocked queue")
	}
	registry.Lock()
	second.remoteGroup("11/running")
	second.change(Running, true)
	registry.Unlock()
	if err := queued.Wait(ctx); err != nil {
		t.Fatal("group resume did not release queue", err)
	}
}

func TestPauseConcurrentRelease(t *testing.T) {
	first := Begin(t.Name(), 0, 2, "one", "peer", 1, false)
	second := Begin(t.Name(), 1, 2, "two", "peer", 1, false)
	defer first.Finish(true)
	defer second.Finish(true)
	jobs := map[string]*Task{"first": first, "second": second}
	for range 50 {
		ApplyInstances(jobs, Paused, true)
		var wg sync.WaitGroup
		for _, task := range jobs {
			wg.Go(func() {
				_ = task.View()
				ApplyInstances(map[string]*Task{"selected": task}, Running, false)
			})
		}
		wg.Wait()
		if first.View().WholePaused || second.View().WholePaused || first.groupCommand != second.groupCommand {
			t.Fatal("concurrent detail resumes left inconsistent commands")
		}
	}
	ApplyInstances(jobs, Paused, true)
	ApplyInstances(jobs, Cancelled, true)
	if !errors.Is(first.Wait(t.Context()), ErrCancelled) || !errors.Is(second.Wait(t.Context()), ErrCancelled) {
		t.Fatal("cancellation did not unblock paused jobs")
	}
}
