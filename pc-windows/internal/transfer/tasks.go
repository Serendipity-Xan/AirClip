// Package transfer tracks one job per file. The batch/index key survives route
// changes (LAN and relay assign different transfer IDs).
package transfer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"airclip/pc-windows/internal/protocol"
)

var ErrCancelled = errors.New("传输已取消")

const (
	Running   = "running"
	Paused    = "paused"
	Cancelled = "cancelled"
	Done      = "done"
	Failed    = "failed"
)

type View struct {
	ID, Batch, Name, Peer, Route, State string
	Index, Total                        int
	Size, Bytes, Speed                  int64
	IdleSeconds                         int64
	Sending, RemotePaused               bool
	Started, Finished                   time.Time
	Note, Fallback                      string
	Retryable, ConfirmWAN               bool
}
type Task struct {
	v                      View
	groupCommand           string
	lastGroup              int64
	local, remote          string
	changed                chan struct{}
	lastProgress, timeSeen time.Time
	lastChange             time.Time
	lastBytes              int64
	cancel                 context.CancelFunc
	retry, cleanup         func()
	choice                 chan bool
	retrying               bool
}

var registry = struct {
	sync.Mutex
	sent  func(View)
	tasks map[string]*Task
}{tasks: map[string]*Task{}}

func Key(batch string, index int) string { return fmt.Sprintf("%s:%d", batch, index) }
func Begin(batch string, index, total int, name, peer string, size int64, sending bool) *Task {
	registry.Lock()
	defer registry.Unlock()
	active := false
	for _, t := range registry.tasks {
		if t.live() {
			active = true
			break
		}
	}
	if !active {
		for _, t := range registry.tasks {
			if t.v.Batch == batch {
				active = true
				break
			}
		}
	}
	if !active {
		for id, old := range registry.tasks {
			if old.local != Failed {
				delete(registry.tasks, id)
			}
		}
	}
	id := Key(batch, index)
	now := time.Now()
	t := &Task{v: View{ID: id, Batch: batch, Index: index, Total: total, Name: name, Peer: peer, Size: size, Sending: sending, Started: now}, changed: make(chan struct{}), local: Running, remote: Running, lastProgress: now, timeSeen: now}
	registry.tasks[id] = t
	return t
}
func Incoming(m protocol.TransferMeta) *Task {
	t := Begin(m.BatchID, m.BatchIndex, m.BatchTotal, m.Filename, m.FromDeviceName, m.Size, false)
	t.Route(m.Mode)
	return t
}
func (t *Task) live() bool { return t.local == Running || t.local == Paused }
func (t *Task) signal()    { close(t.changed); t.changed = make(chan struct{}) }
func (t *Task) Route(route string) {
	registry.Lock()
	defer registry.Unlock()
	if t.v.Route != route {
		t.v.Route, t.v.Note = route, ""
		t.lastChange = time.Now()
		t.v.Bytes, t.v.Speed, t.lastBytes, t.lastProgress = 0, 0, 0, time.Now()
	}
}
func (t *Task) State() string { registry.Lock(); defer registry.Unlock(); return t.local }
func (t *Task) Held() bool {
	registry.Lock()
	defer registry.Unlock()
	return (t.local == Paused || t.remote == Paused) && time.Since(t.timeSeen) < 90*time.Second
}
func (t *Task) Add(n int64) {
	if t == nil {
		return
	}
	registry.Lock()
	defer registry.Unlock()
	t.position(t.v.Bytes + n)
}

func (t *Task) SetBytes(n int64) {
	registry.Lock()
	defer registry.Unlock()
	t.position(n)
}

func (t *Task) position(n int64) {
	if n < t.v.Bytes {
		t.v.Speed, t.lastBytes, t.lastProgress = 0, n, time.Now()
	}
	before := t.v.Bytes
	t.v.Bytes = max(0, n)
	if t.v.Size > 0 {
		t.v.Bytes = min(t.v.Size, t.v.Bytes)
	}
	if before != t.v.Bytes {
		t.lastChange = time.Now()
	}
	if t.v.Bytes == t.lastBytes {
		return
	}
	now := time.Now()
	if delta := now.Sub(t.lastProgress); delta >= 250*time.Millisecond {
		t.v.Speed = int64(float64(t.v.Bytes-t.lastBytes) / delta.Seconds())
		t.lastBytes = t.v.Bytes
		t.lastProgress = now
	}
}
func OnSent(fn func(View)) { registry.Lock(); registry.sent = fn; registry.Unlock() }
func (t *Task) Finish(ok bool) {
	if t == nil {
		return
	}
	registry.Lock()
	defer registry.Unlock()
	if !t.live() {
		return
	}
	if !ok {
		t.fail("传输未完成，请在发送端重新发送", nil)
		return
	}
	t.cleanup = nil
	t.local = Done
	t.v.Finished = time.Now()
	t.v.Bytes = max(t.v.Bytes, t.v.Size)
	if t.v.Sending && registry.sent != nil {
		v := t.v
		v.State = Done
		go registry.sent(v)
	}
	t.signal()
}
func (t *Task) Bind(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	registry.Lock()
	t.cancel = cancel
	if t.local == Cancelled {
		cancel()
	}
	registry.Unlock()
	return ctx, cancel
}
func (t *Task) Wait(ctx context.Context) error {
	if t == nil {
		return ctx.Err()
	}
	for {
		registry.Lock()
		state, remote, changed := t.local, t.remote, t.changed
		registry.Unlock()
		if state == Failed {
			return errors.New("传输已中断")
		}
		if state == Cancelled || remote == Cancelled {
			return ErrCancelled
		}
		if state != Paused && remote != Paused {
			return ctx.Err()
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

type reader struct {
	io.Reader
	t   *Task
	ctx context.Context
}

func (t *Task) Reader(ctx context.Context, r io.Reader) io.Reader { return reader{r, t, ctx} }
func (r reader) Read(buf []byte) (int, error) {
	if err := r.t.Wait(r.ctx); err != nil {
		return 0, err
	}
	n, e := r.Reader.Read(buf)
	r.t.Add(int64(n))
	return n, e
}
func (t *Task) change(state string, remote bool) {
	if !t.live() {
		return
	}
	t.timeSeen = time.Now()
	if state == Cancelled {
		t.local = Cancelled
		if t.cancel != nil {
			t.cancel()
		}
	} else if state == Paused || state == Running {
		if remote {
			if t.remote == state {
				return
			}
			t.remote = state
		} else {
			t.local = state
		}
	}
	t.signal()
}
func Control(ids []string, state string) { Apply(ids, state, false) }
func Apply(ids []string, state string, whole bool) {
	registry.Lock()
	defer registry.Unlock()
	stamp := strconv.FormatInt(time.Now().UnixMilli(), 10) + "/" + state
	for _, id := range ids {
		if t := registry.tasks[id]; t != nil {
			if whole && !t.v.Sending {
				t.groupCommand = stamp
			}
			t.change(state, false)
		}
	}
}
func LastSuccessful() bool {
	registry.Lock()
	defer registry.Unlock()
	for _, t := range registry.tasks {
		if t.local == Failed || t.local == Cancelled {
			return false
		}
	}
	return len(registry.tasks) > 0
}

// View includes completed and cancelled tasks, even when a subsequent batch
// has already replaced the same wire key in the desktop registry.
func (t *Task) View() View {
	registry.Lock()
	defer registry.Unlock()
	return t.view()
}

func (t *Task) view() View {
	v := t.v
	v.State = t.local
	v.RemotePaused = t.remote == Paused && t.live()
	v.Retryable, v.ConfirmWAN = t.retry != nil && !t.retrying, t.choice != nil && t.live()
	last := t.lastChange
	if last.IsZero() {
		last = v.Started
	}
	v.IdleSeconds = int64(time.Since(last) / time.Second)
	if v.RemotePaused || v.State != Running || v.IdleSeconds >= 2 {
		v.Speed = 0
	}
	return v
}

// Control applies only to this instance. A retry can reuse the wire key.
func (t *Task) Control(state string) {
	registry.Lock()
	defer registry.Unlock()
	t.change(state, false)
}

// Release drops retry closures (which can own clipboard bytes) when a native
// client handles its own history. Leave cancellation visible for LAN polling.
func (t *Task) Release() {
	registry.Lock()
	defer registry.Unlock()
	if !t.live() && t.local != Cancelled && registry.tasks[t.v.ID] == t {
		delete(registry.tasks, t.v.ID)
	}
}

func Snapshot() []View {
	registry.Lock()
	defer registry.Unlock()
	var views []View
	active := false
	for _, t := range registry.tasks {
		if t.local == Cancelled {
			continue
		}
		if t.live() || t.local == Failed {
			active = true
		}
		views = append(views, t.view())
	}
	if !active {
		return nil
	}
	sort.Slice(views, func(i, j int) bool { return views[i].Started.Before(views[j].Started) })
	return views
}

// Requests run over the same pinned TLS client or authenticated relay as data.
func (t *Task) remoteGroup(command string) {
	if !t.v.Sending {
		return
	}
	stamp, value, ok := strings.Cut(command, "/")
	if !ok {
		return
	}
	ver, e := strconv.ParseInt(stamp, 10, 64)
	if e != nil || ver <= t.lastGroup {
		return
	}
	for _, other := range registry.tasks {
		if other.v.Sending && other.v.Batch == t.v.Batch && other.lastGroup < ver {
			other.lastGroup = ver
			other.change(value, true)
		}
	}
}
func LANControl(w http.ResponseWriter, r *http.Request) {
	registry.Lock()
	defer registry.Unlock()
	t := registry.tasks[r.Header.Get("X-AirClip-Task")]
	if t == nil || t.v.Sending {
		w.WriteHeader(404)
		return
	}
	t.change(r.Header.Get("X-AirClip-State"), true)
	_ = json.NewEncoder(w).Encode(map[string]string{"state": t.local, "group": t.groupCommand})
}
func (t *Task) Sync(ctx context.Context, client *http.Client, endpoint, token string) func() {
	stop := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		tick := time.NewTicker(450 * time.Millisecond)
		defer tick.Stop()
		for {
			registry.Lock()
			ch := t.changed
			registry.Unlock()
			select {
			case <-tick.C:
			case <-ch:
			case <-ctx.Done():
			case <-stop:
			}
			registry.Lock()
			state, group := t.local, t.groupCommand
			registry.Unlock()
			if state == Done || state == Failed {
				return
			}
			if state != Cancelled {
				select {
				case <-ctx.Done():
					return
				case <-stop:
					return
				default:
				}
			}
			reqCtx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
			req, err := http.NewRequestWithContext(reqCtx, "POST", endpoint, nil)
			if err != nil {
				cancel()
				return
			}
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("X-AirClip-Task", t.v.ID)
			if group != "" {
				req.Header.Set("X-AirClip-Group", group)
			}
			req.Header.Set("X-AirClip-State", state)
			if t.v.Sending {
				req.Header.Set("X-AirClip-Side", "send")
			} else {
				req.Header.Set("X-AirClip-Side", "receive")
			}
			resp, err := client.Do(req)
			if err == nil {
				var reply struct{ State, Group string }
				if resp.StatusCode == 200 && json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&reply) == nil {
					registry.Lock()
					t.remoteGroup(reply.Group)
					t.change(reply.State, true)
					registry.Unlock()
				}
				resp.Body.Close()
			}
			cancel()
			if state == Cancelled {
				return
			}
		}
	}()
	return func() { close(stop); <-finished }
}
