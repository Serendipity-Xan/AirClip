package sender

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/p2p"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

var ErrDirectDenied = errors.New("设备或直连权限已更改，请重新选择目标")

// NewDirectSender skips discovery, alternative routes and automatic retries.
// An empty non-nil STUN list disables external discovery for loopback tests.
func NewDirectSender(store *config.Store, snapshot config.Config, target string, stunServers []string, includeLoopback bool) *Sender {
	get := func() config.Config { return config.Config{} }
	if store != nil {
		get = store.Network
	}
	s := New(get, store)
	s.p2pSTUNServers = slices.Clone(stunServers)
	s.p2pIncludeLoopback = includeLoopback
	s.direct = &directPeer{
		device: snapshot.DeviceID, token: snapshot.Token, server: snapshot.ServerURL,
		generation: snapshot.GroupGeneration, target: target,
		admitted: directAllowed(snapshot, target), relayAdmitted: storageAllowed(snapshot, target), get: get,
		Transport: s.p2pOfferClient.Transport.(*http.Transport),
	}
	s.p2pOfferClient.Transport = s.direct
	s.p2pOfferClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return s
}

// SetDirectSetupDeadline pins the original wait deadline before sending.
// Established tunnels keep the caller's transfer context.
func (s *Sender) SetDirectSetupDeadline(deadline time.Time) {
	if s.direct != nil {
		s.direct.setupDeadline = deadline
	}
}

type directPeer struct {
	*http.Transport
	device, token, server, target string
	generation                    uint64
	setupDeadline                 time.Time
	admitted                      bool
	relayAdmitted                 bool // The initial selection must also permit a fallback.
	onlineFallback                bool // Opt-in only; storage handoffs must not change intent.
	get                           func() config.Config
}

func directAllowed(c config.Config, peer string) bool {
	return peer != "" && strings.TrimSpace(peer) == peer && peer != c.DeviceID &&
		strings.TrimSpace(c.DeviceID) != "" && strings.TrimSpace(c.Token) != "" && strings.TrimSpace(c.ServerURL) != "" &&
		!c.Disconnect && !c.Hidden(peer) && c.Routes[peer].Conflict == 0 && c.Allowed(peer)&config.Direct != 0
}

func (p *directPeer) allowed(c config.Config) bool {
	return p.admitted && p.device == c.DeviceID && p.token == c.Token && p.generation == c.GroupGeneration &&
		p.server == c.ServerURL && directAllowed(c, p.target)
}

func (p *directPeer) check() error {
	if !p.allowed(p.get()) {
		return ErrDirectDenied
	}
	return nil
}

// Check the transport status independently from any JSON error code. Only
// known signalling responses can authorize a prompt for this batch.
type directOfferStatus struct{ code int }

type directOfferKey struct{}

// P2P uses the existing relay/control endpoint for task state only. Neither
// the signalling client nor a redirect may upload a file to the relay.
func (p *directPeer) RoundTrip(r *http.Request) (*http.Response, error) {
	base := strings.TrimRight(p.server, "/") + "/api/v1/"
	endpoint := r.URL.String()
	control := endpoint == base+"relay/control" && r.Body == nil
	if r.Method != http.MethodPost || (!control && endpoint != base+"p2p/offer") || p.check() != nil {
		if r.Body != nil {
			r.Body.Close()
		}
		return nil, ErrDirectDenied
	}
	resp, err := p.Transport.RoundTrip(r)
	if status, ok := r.Context().Value(directOfferKey{}).(*directOfferStatus); ok && err == nil && !control {
		status.code = resp.StatusCode
	}
	return resp, err
}

// Keep the detailed error chain available for errors.Is without exposing a
// source path or configured server URL in the native task message.
type directFailure struct{ cause error }

func (e directFailure) Error() string { return p2p.FailureReason(e.cause) }
func (e directFailure) Unwrap() error { return e.cause }

func (s *Sender) sendDirect(ctx context.Context, cfg config.Config, target protocol.DeviceInfo, batch string, items []uploadItem) (PushResult, error) {
	active := false
	for _, it := range items {
		if it.task.State() != transfer.Cancelled {
			active = true
			it.task.Route(protocol.ModeP2P)
		}
	}
	if !active {
		return PushResult{}, transfer.ErrCancelled
	}
	if err := ctx.Err(); err != nil {
		return PushResult{}, err
	}
	if err := s.direct.check(); err != nil {
		return PushResult{}, err
	}
	var offer directOfferStatus
	if s.OnDirectUnavailable != nil {
		ctx = context.WithValue(ctx, directOfferKey{}, &offer)
	}
	res, err := s.sendP2P(ctx, cfg, target, items)
	if err == nil {
		return PushResult{Mode: protocol.ModeP2P, TransferID: res.SessionID, BatchID: batch,
			Bytes: res.Bytes, Count: res.Count, TargetName: displayTargetName(target)}, nil
	}
	if errors.Is(err, p2p.ErrDeliveryUnconfirmed) {
		// Only the submitted item may have committed. Earlier ACKs stand, and
		// later items must not inherit its ambiguous-delivery status.
		for i := res.Count + 1; i < len(items); i++ {
			items[i].task.Fail("前一项直连中断，本项未发送", nil)
		}
		return PushResult{}, ErrDeliveryUnconfirmed
	}
	if errors.Is(err, p2p.ErrRouteDisabled) {
		return PushResult{}, p2p.ErrRouteDisabled
	}
	if errors.Is(err, ErrDirectDenied) || s.direct.check() != nil {
		return PushResult{}, ErrDirectDenied
	}
	if ctx.Err() != nil {
		return PushResult{}, ctx.Err()
	}
	if errors.Is(err, transfer.ErrCancelled) {
		return PushResult{}, transfer.ErrCancelled
	}
	if s.OnDirectUnavailable != nil && s.direct.relayAdmitted && offer.safeFailure(res, err) && storageAllowed(s.getConfig(), target.DeviceID) {
		return s.offerStorage(ctx, target, batch, items, err)
	}
	return PushResult{}, directFailure{err}
}

// SendBatch wraps every sendSingleFile failure in ErrTransfer, including
// FILE_START and empty files. A zero byte count alone cannot prove safety.
func (o directOfferStatus) safeFailure(res p2p.BatchResult, err error) bool {
	if res != (p2p.BatchResult{}) || errors.Is(err, p2p.ErrTransfer) || errors.Is(err, context.Canceled) ||
		errors.Is(err, p2p.ErrRouteDisabled) || errors.Is(err, p2p.ErrDeliveryUnconfirmed) || errors.Is(err, transfer.ErrCancelled) {
		return false
	}
	switch o.code {
	case 0:
		return errors.Is(err, p2p.ErrOfferTimeout) || errors.Is(err, p2p.ErrNoCandidates) || errors.Is(err, p2p.ErrSocket)
	case http.StatusOK:
		return errors.Is(err, p2p.ErrPunchTimeout) || errors.Is(err, p2p.ErrNoPeerCandidates) || errors.Is(err, p2p.ErrNoPublicPath) || errors.Is(err, p2p.ErrSocket)
	case http.StatusConflict:
		return errors.Is(err, p2p.ErrTargetOffline)
	case http.StatusGatewayTimeout:
		return errors.Is(err, p2p.ErrOfferTimeout)
	}
	return false
}

func (s *Sender) offerStorage(ctx context.Context, target protocol.DeviceInfo, batch string, items []uploadItem, cause error) (PushResult, error) {
	// Only the prompt uses the linked context. During upload each task binds
	// its own cancellation again, so siblings remain independently controllable.
	prompt, stop := context.WithCancel(ctx)
	defer stop()
	for _, it := range items {
		var cancel context.CancelFunc
		prompt, cancel = it.task.Bind(prompt)
		defer cancel()
		v := it.task.View()
		if (v.State != transfer.Running && v.State != transfer.Paused) || v.Batch != batch || v.Bytes != 0 {
			return PushResult{}, transfer.ErrCancelled
		}
	}
	if prompt.Err() != nil || s.direct.check() != nil {
		return PushResult{}, ErrDirectDenied
	}
	for _, it := range items {
		it.task.Note(p2p.FailureReason(cause))
	}
	next := s.OnDirectUnavailable(prompt)
	interrupted := prompt.Err() != nil
	stop()
	if next != nil && (next.storage == nil || next.storage.onlineOnly != s.direct.onlineFallback || !next.storage.claim(batch, target)) {
		return PushResult{}, ErrStorageDenied
	}
	if interrupted || ctx.Err() != nil {
		if ctx.Err() != nil {
			return PushResult{}, ctx.Err()
		}
		return PushResult{}, transfer.ErrCancelled
	}
	if next == nil {
		return PushResult{}, directFailure{cause}
	}
	cfg := s.getConfig()
	if !s.direct.allowed(cfg) || !next.storage.valid(cfg, target, batch) {
		return PushResult{}, ErrStorageDenied
	}
	if s.P2PLogf != nil {
		s.P2PLogf("p2p role=send batch=%s stage=fallback online_only=%t reason=%s", p2p.DiagnosticID(batch), next.storage.onlineOnly, p2p.FailureReason(cause))
	}
	for _, it := range items {
		it.task.Fallback(p2p.FailureReason(cause))
	}
	defer next.relayClient.CloseIdleConnections()
	return next.sendBatchRelay(ctx, cfg, target, batch, items)
}

// Reuse the same wire protocol and task readers for explicit direct sends
// and the existing Windows route selector. Only the former pins the route.
func (s *Sender) sendP2P(ctx context.Context, cfg config.Config, target protocol.DeviceInfo, items []uploadItem) (p2p.BatchResult, error) {
	opts := p2p.SendBatchOptions{
		Store: s.store, ServerURL: cfg.ServerURL, Token: cfg.Token,
		FromDeviceID: cfg.DeviceID, FromDeviceName: cfg.DeviceName, ToDeviceID: target.DeviceID,
		Items: make([]p2p.SendItem, len(items)), HTTPClient: s.p2pOfferClient, Logf: s.P2PLogf,
		STUNServers: s.p2pSTUNServers, IncludeLoopback: s.p2pIncludeLoopback,
		PunchTimeout: s.p2pPunchTimeout, OfferHTTPTimeout: s.p2pOfferTimeout,
	}
	if s.direct != nil {
		opts.SetupDeadline = s.direct.setupDeadline
		opts.GroupGeneration = &cfg.GroupGeneration
		opts.Check = s.direct.check
	}
	for i, it := range items {
		opts.Items[i] = p2p.SendItem{
			Task: it.task, BatchID: it.batchID, BatchIndex: it.batchIndex, BatchTotal: it.batchTotal,
			Kind: it.kind, Filename: it.filename, MimeType: it.mimeType, Size: it.size, SyncSource: it.syncSource,
			OpenBody: func() (io.ReadCloser, error) {
				if s.direct != nil {
					if err := s.direct.check(); err != nil {
						return nil, err
					}
				}
				f, err := it.openBody()
				if err != nil {
					return nil, err
				}
				var r io.Reader = f
				if s.direct != nil {
					r = directReader{r, s.direct}
				}
				return struct {
					io.Reader
					io.Closer
				}{it.task.Reader(ctx, r), f}, nil
			},
		}
	}
	return p2p.SendBatch(ctx, opts)
}

type directReader struct {
	io.Reader
	peer *directPeer
}

func (r directReader) Read(b []byte) (int, error) {
	n, err := r.Reader.Read(b)
	if denied := r.peer.check(); denied != nil {
		return 0, denied
	}
	return n, err
}
