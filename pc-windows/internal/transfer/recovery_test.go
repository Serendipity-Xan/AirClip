package transfer

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestFailureSurvivesAnotherBatch(t *testing.T) {
	task := Begin("retained", 0, 1, "photo", "phone", 200, true)
	task.SetBytes(100)
	task.Fallback("P2P 无应答")
	started := make(chan struct{})
	cleaned := make(chan struct{})
	task.RetryCleanup(func() { close(cleaned) })
	task.Fail("离线", func() { Begin("retained", 0, 1, "photo", "phone", 200, true).Finish(true); close(started) })
	task.Finish(false)
	Begin("other", 0, 1, "other", "peer", 5, true).Finish(true)
	rows := Snapshot()
	// Two consecutive batches can share the same clock tick on Windows.
	i := slices.IndexFunc(rows, func(v View) bool { return v.ID == task.v.ID })
	if i < 0 || rows[i].Note != "离线" || rows[i].Fallback == "" || !rows[i].Retryable || rows[i].Bytes != 100 {
		t.Fatal(rows)
	}
	if err := Resolve(task.v.ID, "retry"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("retry did not run")
	}
	select {
	case <-cleaned:
		t.Fatal("retry removed the checkpoint")
	default:
	}
	if err := Resolve(task.v.ID, "retry"); err == nil {
		t.Fatal("duplicate retry")
	}
}

func TestWANDecisionAndDismiss(t *testing.T) {
	task := Begin("wired", 0, 1, "video", "phone", 100, true)
	answer := make(chan bool, 1)
	go func() { answer <- task.ConfirmWAN(context.Background()) }()
	deadline := time.Now().Add(time.Second)
	for !Snapshot()[0].ConfirmWAN {
		if time.Now().After(deadline) {
			t.Fatal("no decision requested")
		}
		time.Sleep(time.Millisecond)
	}
	if err := Resolve(task.v.ID, "denyWAN"); err != nil {
		t.Fatal(err)
	}
	if <-answer {
		t.Fatal("sent without approval")
	}
	cleaned := make(chan struct{})
	task.RetryCleanup(func() { close(cleaned) })
	task.Fail("已停止", nil)
	if err := Resolve(task.v.ID, "dismiss"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-cleaned:
	case <-time.After(time.Second):
		t.Fatal("no cleanup")
	}
}
