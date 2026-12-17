package transfer

import (
	"strconv"
	"strings"
	"time"
)

// ApplyInstances keeps an old UI selection bound to its original tasks even
// when a retry has already taken the same wire keys.
func ApplyInstances(tasks map[string]*Task, state string, whole bool) {
	registry.Lock()
	defer registry.Unlock()
	var stamp int64
	for _, t := range tasks {
		if t == nil || state == Paused && t.remotePaused() {
			continue
		}
		// A simultaneous pause must be releasable on both sides. A
		// running receiver can also carry a pending whole-batch resume.
		if state == Running && t.local != Paused && !(whole && t.wholePaused()) {
			continue
		}
		t.apply(state, whole, &stamp)
	}
}

// All helpers below run with registry locked. Use a single monotonic clock for
// group commands, even if the task carrying the last command has disappeared.
func nextCommand() int64 {
	registry.lastCommand = max(time.Now().UnixMilli(), registry.lastCommand+1)
	return registry.lastCommand
}

func (t *Task) setGroup(stamp int64, state string) {
	t.groupCommand = strconv.FormatInt(stamp, 10) + "/" + state
	t.lastGroup = stamp
}

func (t *Task) apply(state string, whole bool, stamp *int64) {
	if !t.live() || state != Paused && state != Running && state != Cancelled {
		return
	}
	if whole && !t.v.Sending && t.current() {
		if *stamp == 0 {
			*stamp = nextCommand()
		}
		t.setGroup(*stamp, state)
	}
	t.change(state, false)
}

func (t *Task) sameBatch(other *Task) bool {
	return t.v.Sending == other.v.Sending && t.v.Batch == other.v.Batch && t.peerID == other.peerID
}

func (t *Task) remotePaused() bool { return t.remote == Paused || t.inheritedPause }
func (t *Task) wholePaused() bool  { return strings.HasSuffix(t.groupCommand, "/"+Paused) }

// A queued file waits before it can create a receiver or poll its own state.
// Release that wait while the last receiver can still return a command. Only
// change the group command, never a sibling's individual state.
func (t *Task) releaseGroup() {
	if !t.current() {
		return
	}
	if t.v.Sending {
		// A legacy receiver may finish without sending a group resume.
		// Once its last control stream is gone no further reply can arrive.
		if t.live() || !t.groupSource {
			return
		}
		for other := range registry.tasks.all {
			if other.live() && other.groupSource && t.sameBatch(other) {
				return
			}
		}
		for other := range registry.tasks.all {
			if other.live() && other.inheritedPause && t.sameBatch(other) {
				other.inheritedPause = false
				other.signal()
			}
		}
		return
	}
	if !t.wholePaused() {
		return
	}
	for other := range registry.tasks.all {
		if other.local == Paused && other.wholePaused() && t.sameBatch(other) {
			return
		}
	}
	stamp := nextCommand()
	for other := range registry.tasks.all {
		if other.wholePaused() && t.sameBatch(other) {
			other.setGroup(stamp, Running)
			other.signal()
		}
	}
}
