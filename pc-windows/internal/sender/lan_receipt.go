//go:build windows || darwin

package sender

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

const (
	receiptHeader = "X-AirClip-Receipt"
	digestHeader  = "X-AirClip-SHA256"
)

// ErrLANBatchCancelled carries verified remote cancellation, not a delivery result.
var ErrLANBatchCancelled = errors.New("对方已取消本批传输，不再发送")

var ErrLANHandoffMissing = errors.New("未取得原批次的继续凭据，请打开接收端后再核对，勿整批重发")
var ErrLANCancelUnconfirmed = errors.New("对方取消状态不明，未继续发送")

var errInvalidTrackedItem = errors.New("局域网发送清单无效")

func validTrackedItem(batch string, index, total int, size int64, digest string) bool {
	if len(batch) != 34 || !strings.HasPrefix(batch, "b_") || batch != strings.ToLower(batch) ||
		index < 0 || index >= total || size < 0 || len(digest) != 64 || digest != strings.ToLower(digest) {
		return false
	}
	_, batchErr := hex.DecodeString(batch[2:])
	_, digestErr := hex.DecodeString(digest)
	return batchErr == nil && digestErr == nil
}

type receiptEndpoint struct {
	s                    *Sender
	cfg                  config.Config
	peer                 protocol.DeviceInfo
	addr                 string
	capable              bool
	resumable            bool
	gapCapable           bool
	previousGap, nextGap string
	restartAfter         string                                // one explicit handoff following an exact predecessor GET
	onStop               func(index int, delivered bool) error // internal rejoin/resume proof
}

func (ep receiptEndpoint) check() error {
	now, id := ep.s.getConfig(), ep.peer.DeviceID
	if !now.SameRoutePeer(ep.cfg, id) || now.ReceiptEpoch != ep.cfg.ReceiptEpoch ||
		now.WindowsRemoved(id) || now.Hidden(id) || now.Routes[id].Conflict != 0 || now.Allowed(id)&config.Local == 0 {
		return ErrNoAllowedRoute
	}
	return nil
}

// Only literal local addresses. Never resolve a hostname, follow a redirect,
// negotiate a WAN route or use an unpinned connection for a ledger operation.
func receiptAddress(raw string) string {
	ap, err := netip.ParseAddrPort(strings.TrimSpace(raw))
	ip := ap.Addr().Unmap()
	if err != nil || ap.Port() == 0 || ip.Zone() != "" || !(ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLoopback()) {
		return ""
	}
	return netip.AddrPortFrom(ip, ap.Port()).String()
}

func (s *Sender) receiptPeer(ctx context.Context, p protocol.DeviceInfo) (receiptEndpoint, error) {
	cfg := s.getConfig()
	id := p.DeviceID
	if s.direct != nil || s.storage != nil || strings.TrimSpace(cfg.Token) == "" || cfg.DeviceID == "" ||
		cfg.DeviceID != strings.TrimSpace(cfg.DeviceID) || id == "" || id != strings.TrimSpace(id) || id == cfg.DeviceID || cfg.Hidden(id) || cfg.Allowed(id)&config.Local == 0 {
		return receiptEndpoint{}, ErrNoAllowedRoute
	}
	route := cfg.Routes[id]
	if route.Conflict != 0 {
		return receiptEndpoint{}, ErrNoAllowedRoute
	}
	if route.Address != "" || route.Fingerprint != "" {
		if p.LANCertFP != "" && !strings.EqualFold(route.Fingerprint, p.LANCertFP) {
			return receiptEndpoint{}, ErrLANProbe
		}
		p.LANCertFP = route.Fingerprint
	}
	if !isValidCertFP(p.LANCertFP) {
		return receiptEndpoint{}, ErrLANProbe
	}
	ep := receiptEndpoint{s: s, cfg: cfg, peer: p}
	probe, cancel := context.WithTimeout(ctx, max(time.Second, s.lanProbeTimeout))
	client := newPinnedLANClient(p.LANCertFP, time.Second)
	defer client.CloseIdleConnections()
	defer cancel()
	hosts := make(map[string]bool)
	for _, raw := range append([]string{route.Address}, p.LANAddrs...) {
		if addr := receiptAddress(raw); addr != "" {
			hosts[addr] = true
		}
	}
	replies := make(chan receiptEndpoint, len(hosts))
	for addr := range hosts {
		go func() {
			candidate := ep
			candidate.addr = addr
			if !candidate.ping(probe, client) {
				candidate.addr = ""
			}
			replies <- candidate
		}()
	}
	for range hosts {
		select {
		case reply := <-replies:
			if reply.addr != "" && ctx.Err() == nil {
				return reply, reply.check()
			}
		case <-probe.Done():
			return receiptEndpoint{}, ErrLANProbe
		}
	}
	return receiptEndpoint{}, ErrLANProbe
}

func (ep *receiptEndpoint) ping(ctx context.Context, client *http.Client) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+ep.addr+"/api/v1/lan/ping", nil)
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+ep.cfg.Token)
	fields, err := receiptJSON(client, req)
	var id string
	if err != nil || string(fields["ok"]) != "true" || json.Unmarshal(fields["device_id"], &id) != nil || id != ep.peer.DeviceID {
		return false
	}
	ep.capable = string(fields["receipt_version"]) == "1"
	ep.resumable = ep.capable && string(fields["resume_version"]) == "1"
	ep.gapCapable = ep.resumable && string(fields["gap_version"]) == "1"
	return true
}

func receiptJSON(client *http.Client, req *http.Request) (map[string]json.RawMessage, error) {
	resp, err := client.Do(req)
	if err != nil {
		return nil, ErrLANProbe
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &APIError{StatusCode: resp.StatusCode}
	}
	limit := 64 << 10
	if req.URL.Path == "/api/v1/lan/ping" {
		limit = 8192
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	var fields map[string]json.RawMessage
	if err != nil || len(body) > limit || !uniqueReceiptFields(body) || json.Unmarshal(body, &fields) != nil {
		return nil, ErrDeliveryUnconfirmed
	}
	return fields, nil
}

// SupportsLANReceipts reports false,nil only for an authenticated peer that
// did not advertise v1. An error is not permission to downgrade and send.
func (s *Sender) SupportsLANReceipts(ctx context.Context, p protocol.DeviceInfo) (bool, error) {
	return s.SupportsLANRecovery(ctx, p, false)
}

// SupportsLANRecovery checks the minimum capability saved with this batch.
func (s *Sender) SupportsLANRecovery(ctx context.Context, p protocol.DeviceInfo, requireGap bool) (bool, error) {
	ep, err := s.receiptPeer(ctx, p)
	return err == nil && ep.capable && (!requireGap || ep.gapCapable), err
}

// CheckLANReceipt never sends the filename or file. False (even with nil
// error) means unknown and must not be interpreted as permission to resend.
func (s *Sender) CheckLANReceipt(ctx context.Context, p protocol.DeviceInfo, batch string, index, total int, size int64, digest string) (bool, error) {
	delivered, _, err := s.InspectLANReceipt(ctx, p, batch, index, total, size, digest)
	return delivered, err
}

// InspectLANReceipt is read-only. A partial result is a snapshot, not a grant
// to upload. A manual resume always rechecks it after verifying the source.
func (s *Sender) InspectLANReceipt(ctx context.Context, p protocol.DeviceInfo, batch string, index, total int, size int64, digest string) (bool, *LANPartial, error) {
	return s.inspectLANReceipt(ctx, p, batch, index, total, size, digest, nil)
}

// LANReceiptStatus separates durable delivery proof from batch cancellation.
// The two can both be true; cancelled predecessors remain delivered.
func (s *Sender) LANReceiptStatus(ctx context.Context, p protocol.DeviceInfo, batch string, index, total int, size int64, digest string) (delivered bool, partial *LANPartial, cancelled bool, err error) {
	var status lanGapStatus
	delivered, partial, err = s.inspectLANReceipt(ctx, p, batch, index, total, size, digest, &status)
	return delivered, partial, err == nil && status.cancelled, err
}

// RecheckLANBatch uses a previously confirmed ordinal, not the file being
// resumed. A legacy peer does not participate in batch control.
func (s *Sender) RecheckLANBatch(ctx context.Context, p protocol.DeviceInfo, batch string, index, total int, size int64, digest string) error {
	status := lanGapStatus{skipLegacy: true}
	delivered, _, err := s.inspectLANReceipt(ctx, p, batch, index, total, size, digest, &status)
	if err != nil {
		return err
	}
	if status.cancelled {
		return ErrLANBatchCancelled
	}
	if !status.legacy && !delivered {
		return ErrDeliveryUnconfirmed
	}
	return nil
}

type lanGapStatus struct {
	id, restart                   string
	cancelled, skipLegacy, legacy bool
}

func (s *Sender) inspectLANReceipt(ctx context.Context, p protocol.DeviceInfo, batch string, index, total int, size int64, digest string, status *lanGapStatus) (bool, *LANPartial, error) {
	if !validTrackedItem(batch, index, total, size, digest) {
		return false, nil, errInvalidTrackedItem
	}
	ep, err := s.receiptPeer(ctx, p)
	if err != nil {
		return false, nil, err
	}
	if !ep.capable {
		return false, nil, ErrDeliveryUnconfirmed
	}
	if status != nil && status.skipLegacy && !ep.gapCapable {
		status.legacy = true
		return false, nil, nil
	}
	client := newPinnedLANClient(ep.peer.LANCertFP, 5*time.Second)
	defer client.CloseIdleConnections()
	it := uploadItem{batchID: batch, batchIndex: index, batchTotal: total, size: size}
	return ep.inspectGap(ctx, client, it, digest, nil, status)
}

func (ep receiptEndpoint) inspect(ctx context.Context, client *http.Client, it uploadItem, digest string, old *LANPartial) (bool, *LANPartial, error) {
	var status lanGapStatus
	delivered, part, err := ep.inspectGap(ctx, client, it, digest, old, &status)
	if err == nil && status.cancelled {
		if ep.onStop != nil {
			if e := ep.onStop(it.batchIndex, delivered); e != nil {
				return delivered, nil, e
			}
		}
		return delivered, nil, ErrLANBatchCancelled
	}
	return delivered, part, err
}

func (ep receiptEndpoint) inspectGap(ctx context.Context, client *http.Client, it uploadItem, digest string, old *LANPartial, status *lanGapStatus) (bool, *LANPartial, error) {
	batch, index, total, size := it.batchID, it.batchIndex, it.batchTotal, it.size
	method, path := http.MethodGet, "/api/v1/lan/receipt"
	if old != nil {
		method, path = http.MethodPost, "/api/v1/lan/multipart/"+old.transferID+"/resume"
	}
	if err := ep.check(); err != nil {
		return false, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://"+ep.addr+path, nil)
	if err != nil {
		return false, nil, ErrLANProbe
	}
	h := req.Header
	h.Set("Authorization", "Bearer "+ep.cfg.Token)
	h.Set(receiptHeader, "1")
	h.Set(digestHeader, digest)
	h.Set(protocol.HeaderFromID, ep.cfg.DeviceID)
	h.Set(protocol.HeaderToID, ep.peer.DeviceID)
	h.Set(protocol.HeaderBatchID, batch)
	h.Set(protocol.HeaderBatchIndex, strconv.Itoa(index))
	h.Set(protocol.HeaderBatchTotal, strconv.Itoa(total))
	h.Set(protocol.HeaderSize, strconv.FormatInt(size, 10))
	if old != nil && old.removalPause != "" {
		h.Set("X-AirClip-Removal-Pause", old.removalPause)
	}
	fields, err := receiptJSON(client, req)
	if err != nil {
		return false, nil, err
	}
	if err := ep.check(); err != nil {
		return false, nil, err
	}
	if err := ctx.Err(); err != nil {
		return false, nil, err
	}
	if string(fields["ok"]) != "true" {
		return false, nil, ErrDeliveryUnconfirmed
	}
	state := string(fields["state"])
	unknown := old == nil && state == `"unknown"`
	if raw, present := fields["restart_id"]; present {
		var key string
		if old != nil || !ep.gapCapable || index+1 >= total || state != `"delivered"` || fields["gap_id"] != nil ||
			json.Unmarshal(raw, &key) != nil || !handoffID.MatchString(key) {
			return false, nil, ErrDeliveryUnconfirmed
		}
		if status != nil {
			status.restart = key
		}
	}
	if fields["removal_pause_id"] != nil && (old != nil || state != `"partial"` || !ep.resumable) {
		return false, nil, ErrDeliveryUnconfirmed
	}
	// A bare unknown carries no evidence. A cancellation flag on an active
	// claim must be bound to exactly the same identity as a delivery receipt.
	flags := fields["gap_cancelled"] != nil || fields["gap_cancel_unconfirmed"] != nil
	if unknown && !flags {
		return false, nil, nil
	}
	if flags && (old != nil || (!unknown && state != `"delivered"`) || !ep.gapCapable || total < 2) {
		return false, nil, ErrDeliveryUnconfirmed
	}
	// Exact keys and numbers: null/missing must not match index 0 or an empty file.
	for key, want := range map[string]string{"batch_id": batch, "from_id": ep.cfg.DeviceID, "to_id": ep.peer.DeviceID, "sha256": digest} {
		var got string
		if json.Unmarshal(fields[key], &got) != nil || got != want {
			return false, nil, ErrDeliveryUnconfirmed
		}
	}
	if string(fields["batch_index"]) != strconv.Itoa(index) || string(fields["batch_total"]) != strconv.Itoa(total) || string(fields["bytes"]) != strconv.FormatInt(size, 10) {
		return false, nil, ErrDeliveryUnconfirmed
	}
	if ep.gapCapable && status != nil && old == nil && (unknown || state == `"delivered"`) {
		// A receiver that could not durably resolve a cancellation is not
		// granting continuation. Preserve the local outcome; never infer yes.
		if flag := string(fields["gap_cancel_unconfirmed"]); flag != "" && flag != "false" {
			return !unknown, nil, ErrLANCancelUnconfirmed
		}
		switch string(fields["gap_cancelled"]) {
		case "", "false":
		case "true":
			status.cancelled = true
		default:
			return false, nil, ErrDeliveryUnconfirmed
		}
		if unknown {
			if !status.cancelled || fields["gap_id"] != nil {
				return false, nil, ErrDeliveryUnconfirmed
			}
			return false, nil, nil
		}
		if raw, ok := fields["gap_id"]; ok {
			if json.Unmarshal(raw, &status.id) != nil || len(status.id) != 32 || strings.ToLower(status.id) != status.id {
				return false, nil, ErrDeliveryUnconfirmed
			}
			if _, err := hex.DecodeString(status.id); err != nil {
				return false, nil, ErrDeliveryUnconfirmed
			}
		}
	}
	if old == nil && state == `"delivered"` {
		return true, nil, nil
	}
	if state != `"partial"` || !ep.resumable {
		return false, nil, ErrDeliveryUnconfirmed
	}
	partial, err := parseLANPartial(fields, size, old)
	return false, partial, err
}

// SupportsLANResume requires both versions, on a fresh identity-bound ping.
func (s *Sender) SupportsLANResume(ctx context.Context, p protocol.DeviceInfo) (bool, error) {
	ep, err := s.receiptPeer(ctx, p)
	return ep.resumable, err
}
