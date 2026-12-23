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
	"slices"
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

// Receipt describes what a successful upload actually proved. It is local
// metadata, not part of the Windows UI, peer protocol or task control key.
type Receipt struct {
	Mode, TransferID string
	PeerConfirmed    bool
	HistoryText      string `json:"-"` // Only delivered to OnSent, never retained on the task.
}

type View struct {
	DeliveryPending                     bool    `json:"-"` // Local cancellation is provisional until the sender settles.
	Receipt                             Receipt `json:"-"`
	ID, Batch, Name, Peer, Route, State string
	Index, Total                        int
	Size, Bytes, Speed                  int64
	IdleSeconds                         int64
	Sending, RemotePaused, WholePaused  bool
	Started, Finished                   time.Time
	Note, Fallback                      string
	Retryable                           bool
	FailureID                           string `json:",omitempty"` // Local attempt, never a wire key.
}
type Task struct {
	lan                    *lanControlState
	v                      View
	peerID, localID        string
	groupCommand           string // receiver's latest command, repeated on each poll
	lastGroup              int64
	inheritedPause         bool // sender waiting on a sibling's batch control
	groupSource            bool // sender has seen this batch pause on its own control stream
	local, remote          string
	changed                chan struct{}
	lastProgress, timeSeen time.Time
	lastChange             time.Time
	lastBytes              int64
	cancel                 context.CancelFunc
	retry, cleanup         func()
	retrying               bool
	onReconnect            func(bool)
	uploadStarted          chan<- struct{}
	reconnecting           bool
}

var registry = struct {
	sync.Mutex
	sent        func(View)
	tasks       taskIndex
	lastCommand int64
}{tasks: taskIndex{}}

func Key(batch string, index int) string { return fmt.Sprintf("%s:%d", batch, index) }
func Begin(batch string, index, total int, name, peer string, size int64, sending bool) *Task {
	return BeginForPeer(batch, index, total, name, peer, size, sending, peer, "")
}

// BeginForPeer separates the device identity used for batch controls from its display name.
func BeginForPeer(batch string, index, total int, name, peer string, size int64, sending bool, peerID, localID string) *Task {
	registry.Lock()
	defer registry.Unlock()
	return beginLocked(batch, index, total, name, peer, size, sending, peerID, localID)
}

func beginLocked(batch string, index, total int, name, peer string, size int64, sending bool, peerID, localID string) *Task {
	active := false
	for t := range registry.tasks.all {
		if t.live() {
			active = true
			break
		}
	}
	if !active {
		for t := range registry.tasks.all {
			if t.v.Batch == batch {
				active = true
				break
			}
		}
	}
	if !active {
		for id, rows := range registry.tasks {
			rows = slices.DeleteFunc(rows, func(old *Task) bool { return old.local != Failed })
			if len(rows) == 0 {
				delete(registry.tasks, id)
			} else {
				registry.tasks[id] = rows
			}
		}
	}
	id := Key(batch, index)
	now := time.Now()
	t := &Task{v: View{ID: id, Batch: batch, Index: index, Total: total, Name: name, Peer: peer, Size: size, Sending: sending, Started: now}, changed: make(chan struct{}), local: Running, remote: Running, lastProgress: now, timeSeen: now}
	t.peerID, t.localID = peerID, localID
	registry.tasks.add(t)
	return t
}
func Incoming(m protocol.TransferMeta) *Task {
	t := BeginForPeer(m.BatchID, m.BatchIndex, m.BatchTotal, m.Filename, m.FromDeviceName, m.Size, false, m.FromDeviceID, m.ToDeviceID)
	t.Route(m.Mode)
	return t
}

func (t *Task) live() bool { return t.local == Running || t.local == Paused }
func (t *Task) signal() {
	if !t.live() {
		t.onReconnect = nil
		t.uploadStarted = nil
	}
	close(t.changed)
	t.changed = make(chan struct{})
}
func (t *Task) Route(route string) {
	registry.Lock()
	defer registry.Unlock()
	if t.v.Route != route {
		if t.v.Route == protocol.ModeLAN && t.lan != nil {
			t.lan = nil
		}
		if route == protocol.ModeLAN && t.lan != nil && t.local == Paused {
			t.lan.newPause()
		}
		t.v.Route, t.v.Note = route, ""
		t.lastChange = time.Now()
		t.v.Bytes, t.v.Speed, t.lastBytes, t.lastProgress = 0, 0, 0, time.Now()
	}
}
func (t *Task) State() string { registry.Lock(); defer registry.Unlock(); return t.local }
func (t *Task) Held() bool {
	registry.Lock()
	defer registry.Unlock()
	return (t.local == Paused || t.remotePaused()) && time.Since(t.timeSeen) < 90*time.Second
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

// NotifyUpload signals the first payload progress (or empty-file receipt).
// No user callbacks run under the registry lock. One buffered channel per batch.
func (t *Task) NotifyUpload(ch chan<- struct{}) {
	registry.Lock()
	defer registry.Unlock()
	if t.live() && t.v.Sending {
		t.uploadStarted = ch
	}
}

func (t *Task) signalUpload() {
	if t.uploadStarted != nil {
		select {
		case t.uploadStarted <- struct{}{}:
		default:
		}
		t.uploadStarted = nil
	}
}

func (t *Task) position(n int64) {
	if n > 0 {
		t.signalUpload()
	}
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
func OnSent(fn func(View))     { registry.Lock(); registry.sent = fn; registry.Unlock() }
func (t *Task) Finish(ok bool) { t.finish(ok, Receipt{}) }

// FinishUpload publishes the result and Done atomically. Calling Route here
// would reset byte progress, and a batch result can mix stream and offline.
func (t *Task) FinishUpload(receipt Receipt) { t.finish(true, receipt) }

func (t *Task) finish(ok bool, receipt Receipt) {
	if t == nil {
		return
	}
	registry.Lock()
	defer registry.Unlock()
	// A confirmed publication wins for this file only. The batch marker
	// still closes all subsequent admissions, even if the click won first.
	if !t.live() && !(ok && t.local == Cancelled && !t.v.Sending && t.lan != nil && t.lan.cancelBatch != nil) {
		return
	}
	if !ok {
		t.fail("传输未完成，请在发送端重新发送", nil)
		return
	}
	t.finishUploadLocked(receipt)
}

// Cancellation must stop I/O immediately, but only the sender knows whether
// a commit was possible. Keep this distinction on the individual attempt.
func (t *Task) BeginDelivery() bool {
	registry.Lock()
	defer registry.Unlock()
	// A tracked LAN outbox has its own durable cancellation protocol.
	if !t.live() || (t.lan != nil && t.lan.stopSend != nil) {
		return false
	}
	t.v.DeliveryPending = true
	return true
}

// SettleDelivery orders the receipt and cancellation under the same lock.
// A validated LAN receipt proves publication even if a late click got the
// lock first. A relay submission racing cancellation still needs verification.
// Other errors (e.g. permission denied) retain their normal handling.
func (t *Task) SettleDelivery(receipt Receipt, result, unconfirmed error) error {
	registry.Lock()
	defer registry.Unlock()
	if !t.v.DeliveryPending {
		return result
	}
	t.v.DeliveryPending = false
	if !t.live() && t.local != Cancelled {
		return result
	}
	switch {
	case result == nil && (t.live() || receipt.Mode == protocol.ModeLAN && receipt.PeerConfirmed):
		t.finishUploadLocked(receipt)
	case result == nil || errors.Is(result, unconfirmed):
		t.fail(unconfirmed.Error(), nil)
		return unconfirmed
	}
	return result
}

func (t *Task) finishUploadLocked(receipt Receipt) {
	t.cleanup = nil
	t.v.Receipt = receipt
	t.v.Receipt.HistoryText = ""
	// Publish the actual per-item route together with completion. A stream
	// can end in authorized offline storage. Route() would reset byte counts.
	if t.v.Sending && receipt.Mode != "" {
		t.signalUpload()
		t.v.Route = receipt.Mode
	}
	t.local = Done
	t.releaseGroup()
	t.v.Finished = time.Now()
	t.v.Bytes = max(t.v.Bytes, t.v.Size)
	if t.v.Sending && registry.sent != nil {
		v := t.v
		v.State = Done
		v.Receipt.HistoryText = receipt.HistoryText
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
		state, held, changed := t.local, t.remotePaused(), t.changed
		registry.Unlock()
		if state == Failed {
			return errors.New("传输已中断")
		}
		if state == Cancelled {
			return ErrCancelled
		}
		if state != Paused && !held {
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
	if t.lan != nil && !remote && t.v.Route == protocol.ModeLAN && t.lan.localAction(t, state) {
		return
	}
	t.timeSeen = time.Now()
	if state == Cancelled {
		t.local = Cancelled
		t.releaseGroup()
		if t.cancel != nil {
			t.cancel()
		}
	} else if state == Paused || state == Running {
		if remote {
			// A relay may answer running before a queued file even has a
			// receiver. Only a file carrying this group's command can be
			// resumed individually while the rest of the queue is held.
			if t.remote == state && !(t.inheritedPause && t.groupSource) {
				return
			}
			t.remote = state
			if t.groupSource {
				t.inheritedPause = false
			}
		} else {
			t.local = state
			if state == Running {
				t.releaseGroup()
			}
		}
	}
	t.signal()
}
func Control(ids []string, state string) error { return Apply(ids, state, false) }
func Apply(ids []string, state string, whole bool) error {
	registry.Lock()
	defer registry.Unlock()
	var stamp int64
	var err error
	for _, id := range ids {
		if t := registry.tasks.unique(id); t != nil {
			err = errors.Join(err, t.apply(state, whole, &stamp))
		}
	}
	return err
}
func LastSuccessful() bool {
	registry.Lock()
	defer registry.Unlock()
	for t := range registry.tasks.all {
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
	v.RemotePaused = t.remotePaused() && t.live()
	v.WholePaused = t.wholePaused() && t.live()
	v.Retryable = t.retry != nil && !t.retrying
	if t.retrying {
		v.FailureID = ""
	}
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
func (t *Task) Control(state string) error {
	registry.Lock()
	defer registry.Unlock()
	if err := t.persistLocalGapCancel(state); err != nil {
		return err
	}
	t.change(state, false)
	return nil
}

// Release drops retry closures (which can own clipboard bytes) when a native
// client handles its own history. Leave cancellation visible for LAN polling.
func (t *Task) Release() {
	registry.Lock()
	defer registry.Unlock()
	if !t.live() && t.local != Cancelled {
		registry.tasks.remove(t)
	}
}

func Snapshot() []View {
	registry.Lock()
	defer registry.Unlock()
	var views []View
	active := false
	for t := range registry.tasks.all {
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
	t.applyRemoteGroup(command, false)
}

func (t *Task) applyRemoteGroup(command string, confirmedCancel bool) {
	if !t.v.Sending || !t.live() || !t.current() {
		return
	}
	stamp, value, ok := strings.Cut(command, "/")
	if !ok {
		return
	}
	ver, e := strconv.ParseInt(stamp, 10, 64)
	if e != nil || ver <= 0 || ver < t.lastGroup || (value != Paused && value != Running && value != Cancelled) {
		return
	}
	if ver == t.lastGroup {
		t.groupSource = value == Paused
		return
	}
	// An authenticated, current v1 job can carry the receiver's explicit
	// group command even if the subsequent receipt query goes offline.
	if value == Cancelled && confirmedCancel && t.lan != nil && t.lan.batchControl && t.lan.stopSend != nil {
		t.lan.stopErr = t.lan.stopSend(true)
	}
	for other := range registry.tasks.all {
		if !t.sameBatch(other) || !other.live() || other.lastGroup >= ver {
			continue
		}
		other.lastGroup = ver
		other.groupSource = other == t && value == Paused
		if value == Cancelled {
			other.change(Cancelled, true)
		} else {
			// A batch resume only releases the inherited hold. A file
			// paused in its own reply must wait for its own resume.
			other.inheritedPause = value == Paused
			other.signal()
		}
	}
}
func LANControl(w http.ResponseWriter, r *http.Request) {
	registry.Lock()
	defer registry.Unlock()
	t := registry.tasks.receiver(r.Header.Get("X-AirClip-Task"), r.Header.Get(protocol.HeaderFromID))
	if t == nil {
		w.WriteHeader(404)
		return
	}
	// Once negotiated, an unversioned poll must not bypass the current
	// identity and permission checks or clear a peer's pause.
	if t.lan != nil && t.lan.negotiated {
		w.WriteHeader(409)
		return
	}
	t.change(r.Header.Get("X-AirClip-State"), true)
	_ = json.NewEncoder(w).Encode(map[string]string{"state": t.local, "group": t.groupCommand})
}
func (t *Task) Sync(ctx context.Context, client *http.Client, endpoint, token string) func() {
	registry.Lock()
	lan := t.lan
	enabled := lan != nil && t.v.Sending && t.v.Route == protocol.ModeLAN
	registry.Unlock()
	if enabled {
		return t.syncLAN(ctx, client, endpoint, token, lan)
	}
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
			state, group, route := t.local, t.groupCommand, t.v.Route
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
				if t.localID != "" && route == protocol.ModeLAN {
					req.Header.Set(protocol.HeaderFromID, t.localID)
				}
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
