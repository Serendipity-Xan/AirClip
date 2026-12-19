package main

import (
	"context"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/transfer"
)

func TestTaskbarSettingsBridge(t *testing.T) {
	store, handle := newDesktopTestHost(t)
	before := store.Get()
	for _, bad := range []command{{Action: "taskbarSettings", Value: "both", State: "#123456"}, {Action: "taskbarSettings", Value: "receive", State: "#abc"}} {
		if _, err := handle(bad); err == nil {
			t.Fatal("malformed preferences accepted")
		}
	}
	if _, err := handle(command{Action: "taskbarSettings", Value: "receive", State: "#aabbcc"}); err != nil {
		t.Fatal(err)
	}
	after, err := config.LoadFromPath(store.Path(), "")
	if err != nil {
		t.Fatal(err)
	}
	if after.TaskbarScope != "receive" || after.TaskbarColor != "#AABBCC" || before.Token != after.Token || before.Theme != after.Theme || before.Accent != after.Accent || before.FilesKey != after.FilesKey {
		t.Fatal("wrong persisted options")
	}
	v, err := handle(command{Action: "snapshot"})
	if err != nil || v.(objectMap)["taskbarColor"] != "#AABBCC" || v.(objectMap)["taskbarScope"] != "receive" {
		t.Fatal("missing live settings")
	}
}

func TestTaskbarWaitingLifecycle(t *testing.T) {
	f := newSendFixture(t, false)
	q := f.queue()
	check := func(state string, percent int) {
		t.Helper()
		got, ok := q.taskbarFrame()
		if !ok || got.State != state || got.Percent != percent {
			t.Fatalf("got %+v valid=%t, want %s %d", got, ok, state, percent)
		}
	}
	check("", 0)
	done := beginSend(t, q, nil, time.Minute)
	key := offerForTest(t, q, "")
	check("waiting", 0)
	if _, err := q.store.Update(func(c *config.Config) { c.TaskbarScope = "receive" }); err != nil {
		t.Fatal(err)
	}
	check("", 0)
	rx := transfer.BeginForPeer(t.Name(), 0, 1, "x", "peer", 100, false, "a", "local")
	defer rx.Finish(true)
	rx.Add(30)
	check("running", 30)
	rx.Control(transfer.Paused)
	check("paused", 30)
	rx.Control(transfer.Running)
	rx.Note("等待网络或发送端，正在自动重试")
	check("reconnecting", 30)
	rx.Finish(true)
	check("", 0)
	if _, err := q.store.Update(func(c *config.Config) { c.TaskbarScope = "all" }); err != nil {
		t.Fatal(err)
	}
	check("waiting", 0)
	if err := q.decide(key, false); err != nil {
		t.Fatal(err)
	}
	awaitOutcome(t, done, context.Canceled)
	check("", 0)
	q.pending = &sendSelection{deadline: time.Now().Add(-time.Second)}
	check("", 0)
	if f.auth.Load()+f.pushes.Load()+f.offers.Load() != 0 {
		t.Fatal("display initiated network activity")
	}
	q.mu.Lock()
	_, ok := q.taskbarFrame()
	q.mu.Unlock()
	if ok {
		t.Fatal("busy queue reported idle")
	}
}
