package transfer

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"runtime"
	"strings"
	"time"

	"airclip/pc-windows/internal/protocol"
)

const (
	controlWindow     = 1500 * time.Millisecond
	controlVersion    = "X-AirClip-Control-Version"
	batchCancelHeader = "X-AirClip-Cancel-Batch"
	pauseHeader       = "X-AirClip-Pause-Id"
	resumeHeader      = "X-AirClip-Resume-Id"
)

// All fields are protected by registry. A click is bound to both ends of
// the current pause, not to a reusable batch/index or a retry's task.
type lanControlState struct {
	check           func() error
	cancelBatch     func() error     // negotiated active item, explicit whole action only
	stopSend        func(bool) error // local tracked sender only, never a network operation
	stopErr         error
	batchControl    bool
	wholeCancel     bool
	cancelGap       func() error // receiver gap only; registry held, never acquire a transport lock
	cancelPending   bool         // a failed durable cancel must not permit next-item admission
	negotiated      bool
	localID, peerID string
	seen            time.Time
	click           *lanClick
	wake            chan struct{}
	inGap           bool
	wholePause      int64 // same user action, never a batch-wide blanket resume
}
type lanClick struct {
	local, peer string
	until       time.Time
}
type lanReply struct {
	Version int    `json:"control_version"`
	Task    string `json:"task"`
	State   string `json:"state"`
	Group   string `json:"group"`
	Pause   string `json:"pause_id,omitempty"`
	Resume  string `json:"resume_id,omitempty"`
}

// EnableLANControl is opt-in before Sync. The optional policy check must
// be a nonblocking config snapshot, never call back into transfer.
func (t *Task) EnableLANControl(check ...func() error) {
	if runtime.GOOS != "windows" && runtime.GOOS != "darwin" {
		return
	}
	registry.Lock()
	defer registry.Unlock()
	if t.peerID == "" || t.localID == "" || t.peerID == t.localID || t.lan != nil {
		return
	}
	l := &lanControlState{}
	if len(check) > 0 {
		l.check = check[0]
	}
	if t.local == Paused {
		l.newPause()
	}
	t.lan = l
}
func (l *lanControlState) allowed() bool { return l.check == nil || l.check() == nil }

func (t *Task) persistLocalGapCancel(state string) error {
	if state == Cancelled && t.live() && t.lan != nil && t.lan.cancelGap != nil {
		if !t.current() || !t.lan.allowed() {
			return errors.New("LAN 批次已不在有效等待状态")
		}
		return t.lan.persistGapCancel()
	}
	return nil
}
func (l *lanControlState) persistGapCancel() error {
	err := l.cancelGap()
	l.cancelPending = err != nil
	return err
}

func (l *lanControlState) newPause() {
	var id [16]byte
	rand.Read(id[:])
	l.localID = hex.EncodeToString(id[:])
	l.click = nil
}
func (l *lanControlState) release(t *Task) {
	l.localID = ""
	l.click = nil
	t.local = Running
	t.releaseGroup()
	t.signal()
}
func (l *lanControlState) localAction(t *Task, state string) bool {
	switch state {
	case Paused:
		l.newPause()
	case Cancelled:
		l.click = nil
		l.localID = ""
	case Running:
		if !l.negotiated {
			l.localID = ""
			return false
		}
		if !t.current() || !l.allowed() || time.Since(l.seen) > controlWindow || (l.localID == "" && l.peerID == "") || (t.v.Sending && l.wake == nil) {
			return true
		}
		l.click = &lanClick{l.localID, l.peerID, time.Now().Add(controlWindow)}
		if t.v.Sending {
			select {
			case l.wake <- struct{}{}:
			default:
			}
		}
		return true
	}
	return false
}
func (l *lanControlState) takeClick() *lanClick {
	c := l.click
	l.click = nil
	if c == nil || c.local != l.localID || c.peer != l.peerID || time.Now().After(c.until) {
		return nil
	}
	return c
}
func validPause(id string) bool {
	if len(id) != 32 || strings.ToLower(id) != id {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}
func validControl(state, pause, resume string) bool {
	return (state == Running || state == Paused || state == Cancelled) && ((state == Paused && validPause(pause)) || (state != Paused && pause == "")) && (resume == "" || validPause(resume))
}
func (l *lanControlState) observe(t *Task, state, pause, resume string) {
	if !t.live() {
		return
	}
	l.seen = time.Now()
	l.negotiated = true
	l.peerID = pause
	t.change(state, true)
	if t.local == Paused && resume != "" && resume == l.localID {
		l.release(t)
	}
}

// LANControlV1 is called only after LAN bearer authentication, never by relay.
func LANControlV1(w http.ResponseWriter, r *http.Request) {
	reply, status := lanControlV1(r, nil, false)
	if status == 500 {
		http.Error(w, `{"ok":false,"code":"CANCEL_UNCONFIRMED"}`, status)
		return
	}
	if status != 200 {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(reply)
}

func lanControlV1(r *http.Request, expected *Task, endGap bool) (lanReply, int) {
	h := r.Header
	for _, key := range []string{controlVersion, protocol.HeaderFromID, protocol.HeaderToID, "X-AirClip-Task", "X-AirClip-State", "X-AirClip-Side"} {
		if len(h.Values(key)) != 1 || h.Get(key) == "" {
			return lanReply{}, 400
		}
	}
	state, pause, resume := h.Get("X-AirClip-State"), h.Get(pauseHeader), h.Get(resumeHeader)
	if r.Method != "POST" || r.ContentLength != 0 || h.Get(controlVersion) != "1" || h.Get("X-AirClip-Side") != "send" || len(h.Values(pauseHeader)) > 1 || len(h.Values(resumeHeader)) > 1 || !validControl(state, pause, resume) {
		return lanReply{}, 400
	}
	whole := len(h.Values(batchCancelHeader)) != 0
	if whole && (len(h.Values(batchCancelHeader)) != 1 || h.Get(batchCancelHeader) != "1" || state != Cancelled || resume != "" || expected != nil) {
		return lanReply{}, 400
	}
	registry.Lock()
	t := registry.tasks.receiver(h.Get("X-AirClip-Task"), h.Get(protocol.HeaderFromID))
	if t == nil || (expected != nil && t != expected) || t.localID != h.Get(protocol.HeaderToID) || t.v.Route != protocol.ModeLAN || t.lan == nil || (!t.live() && t.local != Cancelled) {
		registry.Unlock()
		return lanReply{}, 404
	}
	l := t.lan
	if !l.allowed() || r.Context().Err() != nil {
		l.click = nil
		registry.Unlock()
		return lanReply{}, 409
	}
	if whole {
		if l.cancelBatch == nil || !t.live() {
			registry.Unlock()
			return lanReply{}, 409
		}
		if l.cancelBatch() != nil {
			l.cancelPending = true
			t.change(Cancelled, true)
			registry.Unlock()
			return lanReply{}, 500
		}
	}
	if l.cancelGap != nil {
		if expected != t || (state == Cancelled && !endGap) {
			registry.Unlock()
			return lanReply{}, 400
		}
		if state == Cancelled && t.live() && l.persistGapCancel() != nil {
			registry.Unlock()
			return lanReply{}, 500
		}
	}
	l.observe(t, state, pause, resume)
	echo := ""
	if c := l.takeClick(); c != nil && t.live() {
		echo = c.peer
		if t.local == Paused {
			l.release(t)
		}
	}
	reply := lanReply{1, t.v.ID, t.local, t.groupCommand, l.localID, echo}
	if t.local == Cancelled {
		reply.Pause = ""
	}
	registry.Unlock()
	return reply, 200
}

// One serial loop prevents a stale heartbeat overwriting a newer control
// reply. A sender click wakes it for exactly one deadline-bound exchange.
func (t *Task) syncLAN(ctx context.Context, client *http.Client, endpoint, token string, l *lanControlState) func() {
	stop := make(chan struct{})
	done := make(chan struct{})
	wake := make(chan struct{}, 1)
	wake <- struct{}{} // negotiate promptly, even if already paused
	registry.Lock()
	l.wake = wake
	registry.Unlock()
	pinned := *client
	pinned.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	go func() {
		defer close(done)
		defer func() {
			registry.Lock()
			if l.wake == wake {
				l.wake = nil
				l.click = nil
				l.seen = time.Time{}
			}
			registry.Unlock()
		}()
		tick := time.NewTicker(450 * time.Millisecond)
		defer tick.Stop()
		for {
			registry.Lock()
			ch := t.changed
			registry.Unlock()
			select {
			case <-tick.C:
			case <-ch:
			case <-wake:
			case <-stop:
			case <-ctx.Done():
			}
			registry.Lock()
			if t.lan != l || l.wake != wake || !t.current() || !l.allowed() || (!t.live() && t.local != Cancelled) {
				registry.Unlock()
				return
			}
			state, pause, whole := t.local, l.localID, l.wholeCancel && l.batchControl
			click := l.takeClick()
			registry.Unlock()
			if state != Cancelled {
				select {
				case <-ctx.Done():
					return
				case <-stop:
					return
				default:
				}
			}
			deadline := time.Now().Add(controlWindow)
			if click != nil {
				deadline = click.until
			}
			reqCtx, cancel := context.WithDeadline(context.Background(), deadline)
			req, err := http.NewRequestWithContext(reqCtx, "POST", endpoint, nil)
			if err != nil || req.URL.Scheme != "https" {
				cancel()
				return
			}
			h := req.Header
			h.Set("Authorization", "Bearer "+token)
			h.Set(controlVersion, "1")
			h.Set("X-AirClip-Side", "send")
			h.Set("X-AirClip-Task", t.v.ID)
			h.Set(protocol.HeaderFromID, t.localID)
			h.Set(protocol.HeaderToID, t.peerID)
			h.Set("X-AirClip-State", state)
			if state == Cancelled && whole {
				h.Set(batchCancelHeader, "1")
			}
			if state == Paused {
				h.Set(pauseHeader, pause)
			}
			if click != nil && click.peer != "" {
				h.Set(resumeHeader, click.peer)
			}
			resp, err := pinned.Do(req)
			if err == nil {
				raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 4097))
				resp.Body.Close()
				var reply lanReply
				if readErr == nil && len(raw) <= 4096 && resp.StatusCode == 200 && json.Unmarshal(raw, &reply) == nil {
					registry.Lock()
					if t.lan == l && l.wake == wake && t.current() && t.live() && l.allowed() && ctx.Err() == nil && reqCtx.Err() == nil && time.Now().Before(deadline) {
						if reply.Version == 1 && reply.Task == t.v.ID && validControl(reply.State, reply.Pause, reply.Resume) {
							t.applyRemoteGroup(reply.Group, reply.State == Cancelled && reply.Resume == "")
							l.observe(t, reply.State, reply.Pause, reply.Resume)
							if click != nil && t.local == Paused && click.local == l.localID {
								l.release(t)
							}
						} else if reply.Version == 0 && !l.negotiated && reply.Task == "" && reply.Resume == "" && reply.Pause == "" {
							t.remoteGroup(reply.Group)
							t.change(reply.State, true)
						}
					}
					registry.Unlock()
				}
			}
			cancel()
			if state == Cancelled {
				return
			}
		}
	}()
	return func() { close(stop); <-done }
}
