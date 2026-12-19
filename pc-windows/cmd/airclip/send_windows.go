package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/relay"
	"airclip/pc-windows/internal/sender"
)

const sendWait = 15 * time.Second

var (
	errSendMerged  = errors.New("已合并到新的发送选择")
	errSendChanged = errors.New("设备组、服务器或通道已更改，请重新发送")
)

// Only this summary goes to the desktop. The paths and captured clipboard
// stay in the tray. Every replacement selection gets a new decision ID.
type sendOffer struct {
	ID, DisplayID, Target, Summary string
	CanStore, CanWAN, Online       bool
	WANMask                        int
	Seconds                        int // legacy wire field, always zero
	Detail, Reason                 string
}

type windowsSends struct {
	notices        *sendNoticeHub
	ledger         *deliveryShelf
	drafts         *draftShelf
	restoring      string
	notify         func(string, string)
	book           *peerBook
	pick           func(string, []pickerRow, bool) (string, bool)
	store          *config.Store
	status         func() relay.Status
	local          func() []protocol.DeviceInfo
	discover       func(context.Context, config.Config) []protocol.DeviceInfo
	stun           []string
	loopback       bool
	setupTimeout   time.Duration
	prompt         func(*windowsSends, *sendSelection) error
	noOnline       func()
	verifyServer   func(context.Context, config.Config, string, bool) (protocol.ServerConfigResponse, error)
	mu             sync.Mutex
	exiting        bool
	seq            uint64
	pending        *sendSelection
	active         map[*sendSelection]context.CancelCauseFunc
	displayBatches map[string]string // actual tracked batch -> local-only display identity
}

type sendSelection struct {
	notice   *sendAttempt
	noticeID string
	auth     config.Config
	peer     string
	content  clipboard.Content
	approved []os.FileInfo
	deadline time.Time
	expires  time.Time
	draftID  string
	// Protected by windowsSends.mu. Direct handoff owns an immutable batch.
	offer        sendOffer
	displayID    string
	exitDraft    string // temporary owner during a multi-record exit checkpoint
	draftable    bool   // under q.mu, between admission and exclusive handoff
	displayPhase string // non-actionable preparation only; guarded by q.mu

	pin           string // authenticated identity frozen for this selection
	first         *sendProbe
	discovered    []protocol.DeviceInfo
	promptDone    chan struct{}
	closeOnce     sync.Once
	uploadStarted chan struct{}
	stop          context.CancelFunc
	choice        chan int
}

func (w *sendSelection) valid(c config.Config) bool {
	return c.Token != "" && c.Token == w.auth.Token && c.DeviceID == w.auth.DeviceID && c.GroupGeneration == w.auth.GroupGeneration &&
		c.ServerURL == w.auth.ServerURL && c.Disconnect == w.auth.Disconnect && !c.Hidden(w.peer) && !c.WindowsRemoved(w.peer) && c.Routes[w.peer].Conflict == 0 &&
		c.SameRoutePeer(w.auth, w.peer) && c.Allowed(w.peer) != 0 && c.Allowed(w.peer) == w.auth.Allowed(w.peer)
}

func (w *sendSelection) summary() string {
	switch w.content.Kind {
	case clipboard.ContentFiles:
		return fmt.Sprintf("%d 个文件 · %s", len(w.approved), filepath.Base(w.content.Files[0]))
	case clipboard.ContentImage:
		return "剪贴板截图"
	default:
		return "剪贴板文本"
	}
}

func (q *windowsSends) waiting() *sendOffer {
	if q == nil {
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.waitingLocked()
}

func (q *windowsSends) waitingLocked() *sendOffer {
	w := q.pending
	if w == nil || w.offer.ID == "" || w.expired() {
		return nil
	}
	o := w.offer
	return &o
}

// The click, expiry, append and route selection compete for the same slot.
// Cancel the probe only. The transfer itself keeps the caller's context.
func (q *windowsSends) decide(id string, store bool) error {
	if store {
		return q.chooseRoute(id, explicitStorage)
	}
	return q.chooseRoute(id, 0)
}

func onlinePeer(st relay.Status, id string) bool {
	return st.Connected && slices.ContainsFunc(st.Devices, func(d protocol.DeviceInfo) bool { return d.DeviceID == id && d.Online })
}
func (w *sendSelection) expired() bool {
	now := time.Now()
	return (!w.deadline.IsZero() && !now.Before(w.deadline)) || (!w.expires.IsZero() && !now.Before(w.expires))
}
func (q *windowsSends) chooseRoute(id string, route int) error {
	if q == nil {
		return errSendChanged
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	w := q.pending
	if w == nil || id == "" || w.offer.ID != id || w.expired() || route == explicitStorage && !w.offer.CanStore || route == explicitWAN && !w.offer.CanWAN || route != 0 && route != explicitStorage && route != explicitWAN {
		return errSendChanged
	}
	st := q.status()
	if route != 0 && !w.valid(q.store.Network()) {
		q.pending = nil
		w.stop()
		return errSendChanged
	}
	if route != 0 && (!knownSendPeer(st, w.peer) || onlinePeer(st, w.peer) != (route == explicitWAN)) {
		q.disableOfferLocked(w, errSendUnknown)
		return errSendChanged
	}
	q.pending = nil
	if route == 0 {
		w.draftable = false
		w.displayPhase = ""
	} else {
		w.displayPhase = "正在建立传输"
	}
	w.choice <- route
	w.stop()
	return nil
}

func knownSendPeer(st relay.Status, id string) bool {
	return st.Connected && slices.ContainsFunc(st.Devices, func(d protocol.DeviceInfo) bool { return d.DeviceID == id })
}

// Revocation is permanent, including a server or route change followed by
// restoration before a probe or permit request returns.
func (q *windowsSends) changed(c config.Config) {
	if c.Disconnect {
		c.ServerURL = ""
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.ledger.changed(c)
	for w, cancel := range q.active {
		if !w.valid(c) {
			cancel(errSendChanged)
		}
	}
	if w := q.pending; w != nil && !w.valid(c) {
		q.pending = nil
		w.stop()
	}
}

func (q *windowsSends) begin(w *sendSelection) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.exiting {
		return errExiting
	}
	c := q.store.Network()
	if c.Routes[w.peer].Conflict != 0 || c.Allowed(w.peer) == 0 {
		return errSendPermission
	}
	if !w.valid(c) {
		return errSendChanged
	}
	if q.restoring != "" && q.restoring != w.draftID {
		return errors.New("正在核对未发送任务，请稍候")
	}
	// Expansion may finish after a newer selection has already started waiting.
	if !w.deadline.IsZero() && !time.Now().Before(w.deadline) {
		return context.DeadlineExceeded
	}
	if w.expired() {
		return errDraftUnavailable
	}
	if old := q.pending; old != nil && !old.expired() && old.valid(c) {
		if old.draftID != "" || w.draftID != "" || old.peer != w.peer || old.content.Kind != clipboard.ContentFiles || w.content.Kind != clipboard.ContentFiles {
			return errors.New("请先完成或取消当前发送等待")
		}
		files := slices.Clone(old.content.Files)
		approved := slices.Clone(old.approved)
		seen := make(map[string]bool, len(files))
		for _, p := range files {
			seen[p] = true
		}
		for i, p := range w.content.Files {
			if !seen[p] {
				files = append(files, p)
				approved = append(approved, w.approved[i])
				seen[p] = true
			}
		}
		if len(files) == len(old.content.Files) {
			return errSendMerged
		}
		if !w.deadline.IsZero() && !time.Now().Before(w.deadline) {
			return context.DeadlineExceeded
		}
		w.content.Files, w.approved = files, approved
		w.displayID = old.displayID
		if w.notice != nil {
			w.notice.total = len(files)
		}
		old.draftable = false
		old.displayPhase = ""
		old.stop()
	}
	if w.displayID == "" {
		id, err := newDisplayID()
		if err != nil {
			return err
		}
		w.displayID = id
	}
	w.deadline = time.Time{} // The legacy admission deadline cannot time out consent.
	w.draftable = true
	w.displayPhase = "正在探测局域网"
	q.pending = w
	return nil
}

// A change in meaning always rotates the decision ID, even for the same peer.
func (q *windowsSends) publish(w *sendSelection, p protocol.DeviceInfo, canStore bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.pending != w || w.expired() {
		return
	}
	target := p.DisplayName() + " · " + protocol.IDHint(w.peer)
	wan := w.auth.Allowed(w.peer) & (config.Direct | config.Relay)
	canStore = canStore && !p.Online && wan&config.Relay != 0
	if !canStore && (!p.Online || wan == 0) {
		return
	}
	if w.offer.ID == "" || w.offer.Reason != "" || w.offer.Online != p.Online || w.offer.CanStore != canStore || w.offer.Target != target {
		q.seq++
		w.offer = sendOffer{ID: strconv.FormatUint(q.seq, 10), DisplayID: w.displayID, Target: target, Summary: w.summary(), Detail: w.detail(), CanStore: canStore, Online: p.Online, CanWAN: p.Online, WANMask: wan}
	}
}

// A stale signed discovery entry is only a probe hint. Never hand a failed
// LAN upload back to the route selector, even if another path is available.
func (q *windowsSends) probe(ctx context.Context, w *sendSelection) (protocol.DeviceInfo, int) {
	c := q.store.Network()
	if !w.valid(c) {
		return protocol.DeviceInfo{}, 0
	}
	mask := c.Allowed(w.peer)
	var local []protocol.DeviceInfo
	if mask&config.Local != 0 {
		if w.discovered != nil {
			local = w.discovered
		} else if q.discover != nil {
			local = q.discover(ctx, c)
		}
	}
	if q.local != nil {
		local = append(slices.Clone(q.local()), local...)
	}
	w.discovered = local
	if mask&config.Local == 0 {
		local = nil
	}
	st := q.status()
	p := protocol.DeviceInfo{DeviceID: w.peer, Name: c.Routes[w.peer].Name}
	for _, d := range peerList(c, st.Devices, local, true) {
		if d.DeviceID == w.peer {
			p = d
			break
		}
	}
	if alias := c.Aliases[w.peer]; alias != "" {
		p.Name = alias
	}
	p.Online = p.Online && st.Connected && c.ServerURL != "" && !c.Disconnect
	p.LANOnly = false
	if mask&config.Local != 0 {
		r := c.Routes[w.peer]
		if r.Fingerprint != "" && p.LANCertFP != "" && !strings.EqualFold(r.Fingerprint, p.LANCertFP) {
			return protocol.DeviceInfo{}, 0
		}
		if r.Address != "" {
			p.LANAddrs = append(slices.Clone(p.LANAddrs), r.Address)
			p.LANCertFP = r.Fingerprint
		}
		if ctx.Err() != nil || !w.valid(q.store.Network()) {
			return p, 0
		}
		if w.pin != "" && p.LANCertFP != "" && !strings.EqualFold(w.pin, p.LANCertFP) {
			return protocol.DeviceInfo{}, 0
		}
		if w.pin == "" && p.LANCertFP != "" {
			w.pin = p.LANCertFP
		}
		p.LANOnly = true
		if !w.valid(q.store.Network()) || ctx.Err() != nil || p.DeviceID != w.peer {
			return protocol.DeviceInfo{}, 0
		}
		if sender.New(func() config.Config { return c }).RecheckLAN(ctx, p) != "" && ctx.Err() == nil && w.valid(q.store.Network()) {
			return p, config.Local
		}
	}
	p.LANOnly = false
	return p, 0
}

const explicitStorage = 8
const explicitWAN = 16

func (q *windowsSends) waitRoute(ctx context.Context, w *sendSelection, p protocol.DeviceInfo) (_ protocol.DeviceInfo, selectedRoute int, routeErr error) {
	probe, stop := context.WithCancel(ctx)
	defer stop()
	w.stop = stop
	w.choice = make(chan int, 1)
	if err := q.begin(w); err != nil {
		return p, 0, err
	}
	p, route, checkErr := q.checkSend(probe, w)
	q.mu.Lock()
	defer q.mu.Unlock()
	defer func() {
		if routeErr == nil && selectedRoute != 0 {
			w.displayPhase = "正在建立传输"
		} else {
			w.draftable = false
			w.displayPhase = ""
		}
	}()
	if q.pending == w {
		q.pending = nil
	}
	if ctx.Err() != nil {
		return p, 0, context.Cause(ctx)
	}
	// A click and local recovery can finish together. Only the owner of
	// q.pending may commit a route, and a consumed click takes precedence.
	if !w.valid(q.store.Network()) {
		return p, 0, errSendChanged
	}
	select {
	case choice := <-w.choice:
		if choice == 0 {
			return p, 0, context.Canceled
		}
		st := q.status()
		if !knownSendPeer(st, w.peer) || onlinePeer(st, w.peer) != (choice == explicitWAN) {
			return p, 0, errSendChanged
		}
		// A concurrent discovery may have been cancelled halfway through.
		p.DeviceID = w.peer
		p.LANOnly = false
		p.Online = choice == explicitWAN
		if p.Online {
			if w.auth.Allowed(w.peer)&config.Direct != 0 {
				return p, config.Direct, nil
			}
			return p, config.Relay, nil
		}
		return p, explicitStorage, nil
	default:
		if probe.Err() != nil {
			return p, 0, errSendMerged
		}
		if checkErr != nil {
			return p, 0, checkErr
		}
		if w.expired() {
			return p, 0, errDraftUnavailable
		}
		if route == 0 {
			return p, 0, errSendChanged
		}
		return p, route, nil
	}
}

func (q *windowsSends) send(ctx context.Context, c config.Config, id string, content clipboard.Content, deadline time.Time) (result sender.PushResult, retErr error) {
	admitted := false
	defer func() {
		if !admitted {
			q.noticeError(retErr)
		}
	}()
	if !deadline.IsZero() && !time.Now().Before(deadline) {
		return sender.PushResult{}, context.DeadlineExceeded
	}
	w := &sendSelection{auth: c, peer: id, content: content}
	if id == "" {
		var err error
		id, err = q.selectSend(ctx, c, false, w)
		if err != nil {
			return sender.PushResult{}, err
		}
		w.peer = id
	}
	if id == c.DeviceID || strings.TrimSpace(id) != id || id == "" {
		return sender.PushResult{}, errSendChanged
	}
	switch content.Kind {
	case clipboard.ContentFiles:
		files, err := sender.ExpandFilePaths(content.Files)
		if err != nil {
			return sender.PushResult{}, err
		}
		w.approved, err = clipboard.ApproveFiles(files)
		if err != nil {
			return sender.PushResult{}, err
		}
		w.content.Files = files
	case clipboard.ContentImage:
		w.content.PNGBytes = slices.Clone(content.PNGBytes)
	case clipboard.ContentText:
	default:
		return sender.PushResult{}, errors.New("剪贴板中没有可发送的内容")
	}
	admitted = true
	return q.dispatch(ctx, w)
}

func (q *windowsSends) dispatch(ctx context.Context, w *sendSelection) (result sender.PushResult, retErr error) {
	c, id := w.auth, w.peer
	w.notice = q.notices.begin(c, id, w.content, w.noticeID, w.draftID != "")
	defer func() {
		if errors.Is(retErr, errSendOffline) || errors.Is(retErr, errSendChanged) && !w.valid(q.store.Network()) {
			// A revoked identity may no longer own a clickable notice.
			q.noticeError(retErr)
		} else if w.notice != nil {
			w.notice.finish(retErr)
		} else if q.notify != nil {
			q.noticeError(retErr)
		}
	}()
	w.promptDone = make(chan struct{})
	defer w.closePrompt()
	ctx, cancel := context.WithCancelCause(ctx)
	q.mu.Lock()
	if q.exiting {
		q.mu.Unlock()
		cancel(nil)
		return sender.PushResult{}, errExiting
	}
	if q.active == nil {
		q.active = make(map[*sendSelection]context.CancelCauseFunc)
	}
	q.active[w] = cancel
	q.mu.Unlock()
	defer func() {
		cancel(nil)
		q.mu.Lock()
		delete(q.active, w)
		q.mu.Unlock()
	}()
	p, route, err := q.waitRoute(ctx, w, protocol.DeviceInfo{DeviceID: id})
	if err != nil {
		if w.draftID != "" && errors.Is(err, context.Canceled) && ctx.Err() == nil {
			if e := q.drafts.discard(w.draftID); e != nil {
				return sender.PushResult{}, e
			}
		}
		return sender.PushResult{}, err
	}
	if err = w.checkContent(); err != nil {
		return sender.PushResult{}, err
	}
	if route != config.Local && c.Allowed(id)&config.Local != 0 {
		// A click may have interrupted the probe just as LAN recovered.
		// Recheck before any signalling or permit and consume a single route.
		w.discovered = nil
		attempt, stop := context.WithTimeout(ctx, time.Second)
		local, via := q.probe(attempt, w)
		stop()
		if local.DeviceID != id {
			return sender.PushResult{}, errSendChanged
		}
		if via == config.Local {
			p, route = local, via
		}
	}
	if route != config.Local {
		if err = q.checkPublic(ctx, w, route != explicitStorage); err != nil {
			if ctx.Err() != nil {
				return sender.PushResult{}, context.Cause(ctx)
			}
			return sender.PushResult{}, err
		}
	}
	if ctx.Err() != nil || w.expired() || !w.valid(q.store.Network()) {
		return sender.PushResult{}, errSendChanged
	}
	stopWatching := w.watchStart(route)
	defer stopWatching()
	if route == config.Local && w.content.Kind == clipboard.ContentFiles && q.ledger != nil {
		lan := lanSendOnly(func() config.Config {
			now := q.store.Network()
			if ctx.Err() != nil || !w.valid(now) {
				return config.Config{}
			}
			return now
		})
		supported, err := lan.SupportsLANReceipts(ctx, p)
		if err != nil {
			return sender.PushResult{}, errNotAvailable
		}
		if supported {
			w.observeUpload(lan)
			return q.initDelivery(ctx, w, p, lan)
		}
		if w.notice != nil {
			w.notice.emit(noticeFailure, "对方版本不支持重启后核对收件", "回执不明时请勿重复发送")
		} else if q.notify != nil {
			q.notify("AirClip 局域网直传", "对方版本不支持重启后核对收件，请勿在回执不明时重复发送")
		}
	}
	q.mu.Lock()
	if q.exiting || ctx.Err() != nil {
		q.mu.Unlock()
		return sender.PushResult{}, context.Canceled
	}
	w.draftable = false
	q.mu.Unlock()
	// Remove the resumable record BEFORE any legacy dispatch. A lost ACK or
	// process interruption after this point is not proof the item was unsent.
	if w.draftID != "" {
		if !w.valid(q.store.Network()) || ctx.Err() != nil {
			return sender.PushResult{}, errSendChanged
		}
		if !time.Now().Before(w.expires) {
			return sender.PushResult{}, errDraftUnavailable
		}
		if err := q.drafts.discard(w.draftID); err != nil {
			return sender.PushResult{}, err
		}
		q.mu.Lock()
		if q.restoring == w.draftID {
			q.restoring = ""
		}
		q.mu.Unlock()
	}
	current := func() config.Config {
		now := q.store.Network()
		if ctx.Err() != nil || !w.valid(now) || !knownSendPeer(q.status(), id) {
			return config.Config{}
		}
		return now
	}
	storage := func() *sender.Sender {
		s := sender.NewStorageSender(current, c, id)
		s.EnableOnlineRelay()
		return s
	}
	var client *sender.Sender
	switch route {
	case config.Local:
		client = lanSendOnly(func() config.Config {
			now := q.store.Network()
			if !w.valid(now) || ctx.Err() != nil {
				return config.Config{}
			}
			return now
		})
	case config.Direct:
		if !onlinePeer(q.status(), id) {
			return sender.PushResult{}, errSendChanged
		}
		client = sender.NewDirectSender(q.store, c, id, q.stun, q.loopback)
		setup := q.setupTimeout
		if setup <= 0 {
			setup = sendWait
		}
		client.SetDirectSetupDeadline(time.Now().Add(setup))
		if c.Allowed(id)&config.Relay != 0 {
			client.UseOnlineFallback(func(prompt context.Context) *sender.Sender {
				if prompt.Err() != nil || !onlinePeer(q.status(), id) {
					return nil
				}
				return sender.NewOnlineSender(current, c, id)
			})
		}
	case config.Relay:
		if !onlinePeer(q.status(), id) {
			return sender.PushResult{}, errSendChanged
		}
		client = sender.NewOnlineSender(current, c, id)
	case explicitStorage:
		if st := q.status(); !knownSendPeer(st, id) || onlinePeer(st, id) {
			return sender.PushResult{}, errSendChanged
		}
		client = storage()
	default:
		return sender.PushResult{}, errSendChanged
	}
	// Bind only to the actual tasks created by this sender, never a UI key.
	w.observeUpload(client)
	w.notice.observe(client)
	q.mu.Lock()
	w.displayPhase = ""
	q.mu.Unlock()
	switch w.content.Kind {
	case clipboard.ContentFiles:
		return client.SendSelectedFiles(ctx, p, w.content.Files, protocol.SyncSourceShare, w.approved)
	case clipboard.ContentText:
		return client.SendText(ctx, p, w.content.Text, protocol.SyncSourceClipboard)
	default:
		return client.SendImageBytes(ctx, p, "", w.content.PNGBytes, protocol.SyncSourceClipboard)
	}
}

// A per-device route can override SendLANOnly. Removing the server from the
// sender's view also prevents legacy fallback on an interrupted LAN upload.
func lanSendOnly(get func() config.Config) *sender.Sender {
	s := sender.New(func() config.Config { c := get(); c.ServerURL = ""; return c })
	s.EnableLANRecovery()
	return s
}
