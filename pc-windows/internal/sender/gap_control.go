//go:build windows || darwin

package sender

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

func (ep receiptEndpoint) gapRequest(addr, id string) *http.Request {
	req, _ := http.NewRequest("POST", "https://"+addr+"/api/v1/lan/control", nil)
	h := req.Header
	h.Set("Authorization", "Bearer "+ep.cfg.Token)
	h.Set(protocol.HeaderFromID, ep.cfg.DeviceID)
	h.Set(protocol.HeaderToID, ep.peer.DeviceID)
	h.Set("X-AirClip-Control-Version", "1")
	h.Set("X-AirClip-Side", "send")
	h.Set("X-AirClip-Task", "gap:"+id)
	return req
}

// Best effort only. A transport failure may have happened on either side of
// admission. Neither an End nor its response is evidence of file delivery.
func (ep receiptEndpoint) endGap(client *http.Client, cancelled bool) {
	ctx, stop := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer stop()
	for _, id := range []string{ep.previousGap, ep.nextGap} {
		if id == "" || ctx.Err() != nil || ep.check() != nil {
			continue
		}
		req := ep.gapRequest(ep.addr, id).WithContext(ctx)
		req.Header.Set("X-AirClip-Gap-End", "1")
		state := transfer.Running
		if cancelled {
			state = transfer.Cancelled
		}
		req.Header.Set("X-AirClip-State", state)
		if resp, err := client.Do(req); err == nil {
			resp.Body.Close()
		}
	}
}

// Unlike ordinary discovery, successful ping alone does not allow dispatch.
// Keep polling while paused, including when the peer moves to a new address.
func (ep *receiptEndpoint) awaitGap(parent context.Context, client *http.Client, t *transfer.Task, g *transfer.GapControl) error {
	// Only a verified exchange renews the outage budget. A deliberate
	// pause with a live peer is not a lost connection.
	var ctx context.Context
	var cancel context.CancelFunc
	reset := func() {
		if cancel != nil {
			cancel()
		}
		ctx, cancel = context.WithTimeout(parent, 90*time.Second)
	}
	reset()
	defer func() { cancel() }()
	defer t.Note("")
	probe := func(addr string) (online, ready bool, err error) {
		if ctx.Err() != nil {
			return false, false, context.Cause(ctx)
		}
		if err = ep.check(); err != nil {
			return
		}
		candidate := *ep
		candidate.addr = addr
		ping, stop := context.WithTimeout(ctx, 1500*time.Millisecond)
		ok := candidate.ping(ping, client)
		stop()
		if !ok {
			return false, false, nil
		}
		if !candidate.gapCapable {
			return false, false, ErrDeliveryUnconfirmed
		}
		req := ep.gapRequest(addr, ep.previousGap)
		deadline, apply := g.Prepare(req.Header)
		if apply == nil {
			return false, false, ErrDeliveryUnconfirmed
		}
		bounded, stop := context.WithDeadline(ctx, deadline)
		defer stop()
		resp, err := client.Do(req.WithContext(bounded))
		if err != nil {
			return false, false, nil
		}
		defer resp.Body.Close()
		if resp.StatusCode >= 500 {
			return false, false, nil
		}
		if resp.StatusCode != 200 {
			return false, false, ErrDeliveryUnconfirmed
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
		if err != nil || bounded.Err() != nil {
			return false, false, nil
		}
		if len(raw) > 4096 || !uniqueReceiptFields(raw) {
			return false, false, ErrDeliveryUnconfirmed
		}
		ready, valid := apply(raw)
		if !valid {
			return false, false, ErrDeliveryUnconfirmed
		}
		if t.State() == transfer.Cancelled {
			var frame struct {
				State string `json:"state"`
			}
			// apply already verified the exact task, authorization and freshness.
			if json.Unmarshal(raw, &frame) == nil && frame.State == transfer.Cancelled {
				return false, false, ErrLANBatchCancelled
			}
			return false, false, transfer.ErrCancelled
		}
		if err = ep.check(); err != nil {
			return
		}
		ep.addr = addr
		// A valid exchange proves connectivity even when dispatch is paused.
		t.ReportReconnect(false)
		return true, ready, nil
	}
	for delay := 250 * time.Millisecond; ; delay = min(4*time.Second, 2*delay) {
		online, ready, err := probe(ep.addr)
		if err != nil || ready {
			return err
		}
		if !online {
			g.Lost()
			if ctx.Err() == nil {
				t.ReportReconnect(true)
			}
			t.Note("等待局域网恢复，下一项尚未发送")
			for _, addr := range ep.alternates(ctx, ep.addr) {
				online, ready, err = probe(addr)
				if err != nil || ready {
					return err
				}
				if online {
					break
				}
			}
		}
		if online {
			reset()
			delay = 350 * time.Millisecond
			t.Note("")
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-g.Wake():
		case <-time.After(delay):
		}
	}
}
