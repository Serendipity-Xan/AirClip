package transfer

import (
	"testing"
	"time"
)

func TestIdleTimeUsesLastByteChange(t *testing.T) {
	task := Begin(t.Name(), 0, 1, "video", "phone", 1024, true)
	defer task.Finish(true)
	task.Route("stream")
	task.SetBytes(512)
	registry.Lock()
	task.lastChange = time.Now().Add(-4 * time.Second)
	task.v.Speed = 200
	registry.Unlock()
	view := func() View {
		for _, v := range Snapshot() {
			if v.Batch == t.Name() {
				return v
			}
		}
		t.Fatal("missing task")
		return View{}
	}
	task.SetBytes(512)
	if v := view(); v.IdleSeconds < 4 || v.Speed != 0 || v.Bytes != 512 {
		t.Fatalf("unchanged checkpoint hid idle time: %+v", v)
	}
	task.SetBytes(768)
	if v := view(); v.IdleSeconds != 0 || v.Bytes != 768 {
		t.Fatalf("progress did not reset idle time: %+v", v)
	}
}
