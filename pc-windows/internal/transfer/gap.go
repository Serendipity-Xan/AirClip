//go:build windows || darwin

package transfer

import (
	"encoding/json"
	"net/http"
	"time"

	"airclip/pc-windows/internal/protocol"
)

// BeginTrackedLAN publishes a task only after its outbox hooks are bound.
// stop must never call transfer; it only updates the batch's local ledger.
func BeginTrackedLAN(batch string, index, total int, name, peer string, size int64, peerID, localID string, check func() error, stop func(bool) error, batchControl bool) *Task {
	registry.Lock()
	defer registry.Unlock()
	t := beginLocked(batch, index, total, name, peer, size, true, peerID, localID)
	t.lan = &lanControlState{check: check, stopSend: stop, batchControl: batchControl}
	return t
}

func (t *Task) LANStopError() error {
	registry.Lock()
	defer registry.Unlock()
	if t.lan == nil {
		return nil
	}
	return t.lan.stopErr
}

// WholeLANCancel distinguishes a deliberate batch command from a cancelled
// context and from an individual file action.
func (t *Task) WholeLANCancel() bool {
	registry.Lock()
	defer registry.Unlock()
	return t.lan != nil && t.lan.wholeCancel
}

// IncomingLANBatch exposes the task and the durable cancellation hook in
// one registry operation. Callbacks must not reenter transfer or lock a gap.
func IncomingLANBatch(m protocol.TransferMeta, allowed, cancel func() error) *Task {
	registry.Lock()
	defer registry.Unlock()
	t := beginLocked(m.BatchID, m.BatchIndex, m.BatchTotal, m.Filename, m.FromDeviceName, m.Size, false, m.FromDeviceID, m.ToDeviceID)
	t.v.Route = protocol.ModeLAN
	t.lan = &lanControlState{negotiated: true, check: allowed, cancelBatch: cancel}
	return t
}

// A gap owns neither bytes nor a file receipt. Its random control key is never
// reused for the next incoming file, even if a desktop selection is stale.
func NewLANGap(m protocol.TransferMeta, id string, allowed, cancel func() error) *Task {
	registry.Lock()
	defer registry.Unlock()
	key := "gap:" + id
	if !validPause(id) || len(registry.tasks[key]) != 0 || cancel == nil {
		return nil
	}
	now := time.Now()
	t := &Task{v: View{ID: key, Batch: m.BatchID, Index: m.BatchIndex + 1, Total: m.BatchTotal, Name: "等待下一项", Peer: m.FromDeviceName, Route: protocol.ModeLAN, Started: now},
		peerID: m.FromDeviceID, localID: m.ToDeviceID, local: Running, remote: Running, changed: make(chan struct{}), timeSeen: now, lastProgress: now,
		lan: &lanControlState{negotiated: true, check: allowed, cancelGap: cancel}}
	registry.tasks.add(t)
	return t
}

// Admission and a click on the old gap must have exactly one winner.
func (t *Task) CloseLANGap(admit bool) bool {
	registry.Lock()
	defer registry.Unlock()
	if admit && (!t.current() || t.local != Running || t.lan.cancelPending || t.remotePaused() || !t.lan.allowed() || time.Since(t.lan.seen) > controlWindow) {
		return false
	}
	registry.tasks.remove(t)
	if t.live() {
		t.local = Cancelled
		t.signal()
	}
	return true
}

func (t *Task) PollLANGap(r *http.Request, end bool) (any, int) {
	return lanControlV1(r, t, end)
}

// GapControl serializes bounded exchanges on the next unsent task. No
// goroutine from a previous gap can change a newly admitted file.
type GapControl struct {
	t    *Task
	key  string
	l    *lanControlState
	wake chan struct{}
}

func (t *Task) StartGapControl(id string) *GapControl {
	t.Route(protocol.ModeLAN)
	registry.Lock()
	defer registry.Unlock()
	l := t.lan
	l.inGap = true
	l.negotiated = true
	l.wake = make(chan struct{}, 1)
	return &GapControl{t, "gap:" + id, l, l.wake}
}
func (g *GapControl) Wake() <-chan struct{} { return g.wake }
func (g *GapControl) Lost() {
	registry.Lock()
	defer registry.Unlock()
	if g.l.wake == g.wake {
		g.l.click = nil
		g.l.seen = time.Time{}
	}
}
func (g *GapControl) Close() {
	registry.Lock()
	defer registry.Unlock()
	if g.l.wake == g.wake {
		g.l.inGap = false
		g.l.wake = nil
		g.l.seen = time.Time{}
		g.l.click = nil
		g.l.peerID = ""
	}
}
func (g *GapControl) valid() bool {
	return g.t.current() && g.t.live() && g.t.lan == g.l && g.l.wake == g.wake && g.l.allowed()
}

// A response to a previous pause can never release the next pause. Local
// clicks are spent before the network call, including on a failed request.
func (g *GapControl) Prepare(h http.Header) (time.Time, func([]byte) (bool, bool)) {
	registry.Lock()
	defer registry.Unlock()
	if !g.valid() {
		return time.Time{}, nil
	}
	t, l := g.t, g.l
	h.Set("X-AirClip-Task", g.key)
	h.Set("X-AirClip-State", t.local)
	if t.local == Paused {
		h.Set(pauseHeader, l.localID)
	}
	click := l.takeClick()
	deadline := time.Now().Add(controlWindow)
	if click != nil {
		deadline = click.until
		if click.peer != "" {
			h.Set(resumeHeader, click.peer)
		}
	}
	return deadline, func(raw []byte) (bool, bool) {
		var reply lanReply
		if json.Unmarshal(raw, &reply) != nil || reply.Version != 1 || reply.Task != g.key || !validControl(reply.State, reply.Pause, reply.Resume) {
			return false, false
		}
		registry.Lock()
		defer registry.Unlock()
		if !g.valid() || !time.Now().Before(deadline) {
			return false, false
		}
		wasPaused, stamp := t.local == Paused, l.wholePause
		l.observe(t, reply.State, reply.Pause, reply.Resume)
		if click != nil && reply.Pause == "" && t.local == Paused && click.local == l.localID {
			l.release(t)
		}
		if t.local == Cancelled || (wasPaused && t.local == Running && stamp != 0) {
			for other := range registry.tasks.all {
				if other == t || !other.live() || !t.sameBatch(other) || other.localID != t.localID || other.lan == nil {
					continue
				}
				if t.local == Cancelled {
					other.change(Cancelled, true)
				} else if other.local == Paused && other.lan.wholePause == stamp {
					other.lan.release(other)
				}
			}
		}
		// After a local pause was released, explicitly tell the receiver we are
		// running before attempting the next item. A pause during I/O also re-polls.
		return t.local == Running && !t.remotePaused() && h.Get("X-AirClip-State") == Running, true
	}
}
