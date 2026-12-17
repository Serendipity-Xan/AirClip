package transfer

import (
	"strings"
	"testing"
)

func TestApplyInstances(t *testing.T) {
	old := Begin(t.Name(), 0, 2, "a", "peer", 1, false)
	retry := Begin(t.Name(), 0, 2, "a", "peer", 1, false)
	other := Begin(t.Name(), 1, 2, "b", "peer", 1, false)
	defer retry.Finish(true)
	defer other.Finish(true)
	ApplyInstances(map[string]*Task{"old": old}, Cancelled, true)
	if retry.State() != Running || old.groupCommand != "" {
		t.Fatal("stale instance changed a new wire task")
	}
	both := map[string]*Task{"retry": retry, "other": other}
	ApplyInstances(both, Paused, false)
	if retry.groupCommand != "" || other.groupCommand != "" || retry.State() != Paused {
		t.Fatal("detail command broadcast to whole batch")
	}
	ApplyInstances(both, Running, true)
	stamp := other.lastGroup
	if !strings.HasSuffix(retry.groupCommand, "/running") || retry.groupCommand != other.groupCommand {
		t.Fatal("missing group propagation")
	}
	ApplyInstances(both, Paused, true)
	if other.lastGroup <= stamp || !strings.HasSuffix(other.groupCommand, "/paused") {
		t.Fatal("new command could be dropped by peer")
	}
	registry.Lock()
	other.change(Paused, true)
	registry.Unlock()
	ApplyInstances(both, Running, true)
	if other.State() != Running || !other.View().RemotePaused || retry.State() != Running {
		t.Fatal("resume should release only the local pause")
	}
	ApplyInstances(both, Cancelled, true)
	if other.State() != Cancelled || retry.State() != Cancelled {
		t.Fatal("remote pause blocked cancellation")
	}
}
