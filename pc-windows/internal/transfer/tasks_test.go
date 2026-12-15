package transfer

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestPauseResumeCancel(t *testing.T) {
	a := Begin("round", 0, 2, "first", "peer", 100, true)
	b := Begin("round", 1, 2, "second", "peer", 900, true)
	a.Add(100)
	a.Finish(true)
	b.Add(450)
	Control([]string{"round:1"}, Paused)
	v := Snapshot()
	if len(v) != 2 || v[0].Bytes+v[1].Bytes != 550 {
		t.Fatal(v)
	}
	registry.Lock()
	b.change(Paused, true)
	registry.Unlock()
	Control([]string{"round:1"}, Running)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if b.Wait(ctx) == nil {
		t.Fatal("overrode remote pause")
	}
	registry.Lock()
	b.change(Running, true)
	registry.Unlock()
	if b.Wait(context.Background()) != nil {
		t.Fatal("resume")
	}
	Control([]string{"round:1"}, Cancelled)
	if !errors.Is(b.Wait(ctx), ErrCancelled) || len(Snapshot()) != 0 {
		t.Fatal("cancelled item still live")
	}
}
