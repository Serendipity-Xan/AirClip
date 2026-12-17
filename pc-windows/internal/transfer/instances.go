package transfer

import (
	"strconv"
	"time"
)

// ApplyInstances keeps an old UI selection bound to its original tasks even
// when a retry has already taken the same wire keys. As in Apply, only a
// whole receiving batch forwards a group command to queued files on the peer.
func ApplyInstances(tasks map[string]*Task, state string, whole bool) {
	registry.Lock()
	defer registry.Unlock()
	stamp := time.Now().UnixMilli()
	for _, task := range tasks {
		if task != nil && task.lastGroup >= stamp {
			stamp = task.lastGroup + 1
		}
	}
	command := strconv.FormatInt(stamp, 10) + "/" + state
	for _, task := range tasks {
		if task == nil || !task.live() || state != Cancelled && task.remote == Paused {
			continue
		}
		if whole && !task.v.Sending && registry.tasks[task.v.ID] == task {
			task.groupCommand = command
			task.lastGroup = stamp
		}
		task.change(state, false)
	}
}
