package transfer

import (
	"errors"
	"strconv"
	"strings"
	"time"
)

// ApplyInstances keeps an old UI selection bound to its original tasks even
// when a retry has already taken the same wire keys.
func ApplyInstances(tasks map[string]*Task, state string, whole bool) error {
	registry.Lock()
	defer registry.Unlock()
	var stamp int64
	var err error
	for _, t := range tasks {
		if t == nil || state == Paused && t.remotePaused() {
			continue
		}
		// A simultaneous pause must be releasable on both sides. A
		// running receiver can also carry a pending whole-batch resume.
		if state == Running && t.local != Paused && !(whole && t.wholePaused()) && !(t.lan != nil && t.lan.negotiated && t.remote == Paused) {
			continue
		}
		err = errors.Join(err, t.apply(state, whole, &stamp))
	}
	return err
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

func (t *Task) apply(state string, whole bool, stamp *int64) error {
	if !t.live() || state != Paused && state != Running && state != Cancelled {
		return nil
	}
	if err := t.persistLocalGapCancel(state); err != nil {
		return err
	}
	if state == Cancelled && t.v.Sending && t.lan != nil && t.lan.stopSend != nil {
		if !t.current() {
			return errors.New("发送任务已失效")
		}
		err := t.lan.stopSend(whole)
		t.lan.stopErr = err
		// Even if persistence fails, stop all live siblings now. A UI
		// snapshot may contain only one member of a serial batch.
		for other := range registry.tasks.all {
			if other == t || whole && t.sameBatch(other) && other.localID == t.localID && other.lan != nil && other.lan.stopSend != nil && other.live() {
				other.lan.wholeCancel = whole
				other.change(Cancelled, false)
			}
		}
		return err
	}
	if whole && state == Cancelled && t.lan != nil && t.lan.cancelBatch != nil {
		if !t.current() || !t.lan.allowed() {
			return errors.New("局域网批次已失效")
		}
		if err := t.lan.cancelBatch(); err != nil {
			// Stop local I/O, but do not advertise a successful group command.
			t.lan.cancelPending = true
			t.change(Cancelled, false)
			return err
		}
		t.lan.wholeCancel = true
	}
	// The Windows list passes whole=true even for a single row. Never
	// advertise a group release before this item's exchange succeeds.
	if state == Running && t.lan != nil && t.lan.negotiated {
		t.change(state, false)
		return nil
	}
	// A queued sibling must not consume an offline Continue addressed to
	// the gap owner. Its matching marker is released after a live reply.
	if state == Running && t.v.Sending && t.lan != nil && t.lan.wholePause != 0 && t.local == Paused && !t.lan.negotiated {
		for owner := range registry.tasks.all {
			if owner != t && t.sameBatch(owner) && owner.localID == t.localID && owner.live() && owner.lan != nil && owner.lan.inGap && owner.lan.wholePause == t.lan.wholePause {
				return nil
			}
		}
	}
	if t.v.Sending && t.lan != nil && state == Paused {
		if whole && t.local == Paused && t.lan.wholePause == 0 {
			return nil
		}
		t.lan.wholePause = 0
		if whole {
			if *stamp == 0 {
				*stamp = nextCommand()
			}
			t.lan.wholePause = *stamp
		}
	}
	if whole && !t.v.Sending && t.current() {
		if *stamp == 0 {
			*stamp = nextCommand()
		}
		t.setGroup(*stamp, state)
	}
	t.change(state, false)
	return nil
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
