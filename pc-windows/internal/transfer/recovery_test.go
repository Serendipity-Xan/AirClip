package transfer

import (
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

func TestDismissFailedTaskCleansCheckpoint(t *testing.T) {
	task := Begin("dismiss", 0, 1, "video", "phone", 100, true)
	if err := Resolve(task.v.ID, "dismiss"); err == nil {
		t.Fatal("dismissed a running transfer")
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
