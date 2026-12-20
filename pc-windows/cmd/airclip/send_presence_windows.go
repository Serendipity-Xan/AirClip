package main

import (
	"context"
	"errors"
	"sync"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/directhttp"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
)

type sendHint struct{ known, online bool }
type sendProof struct {
	hint   sendHint
	at     time.Time
	online bool
}

func (h sendHint) label() string {
	if !h.known {
		return "missing"
	}
	if h.online {
		return "online"
	}
	return "offline"
}

// Missing push rows carry no authority in either direction. A disconnect,
// duplicate row or conflicting identity remains a hard stop.
func (q *windowsSends) rosterHint(w *sendSelection) (sendHint, error) {
	live, err := w.presence(q.status().ForDeviceGroup(w.auth))
	if err == errSendUnknown {
		return sendHint{}, nil
	}
	return sendHint{known: err == nil, online: live}, err
}

func (q *windowsSends) activeHint(ctx context.Context, w *sendSelection) (sendHint, error) {
	c := q.store.Network()
	if ctx.Err() != nil || !w.valid(c) || w.expired() {
		return sendHint{}, errSendChanged
	}
	if c.Routes[w.peer].Pending() {
		return sendHint{}, errSendSync
	}
	if q.lan.conflicted(c, w.peer) {
		return sendHint{}, errSendIdentity
	}
	return q.rosterHint(w)
}

const (
	sendPresenceFresh = 2 * time.Second
	sendQueryBudget   = 4 * time.Second
)

// Each decision starts with a new HTTP request. There is at most one extra
// read, scoped to the same selection. An unchanged contradictory push needs
// two matching HTTP responses. A new hint during a read invalidates a stale
// answer. Never retry credentials, certificate conflicts, permits or bodies.
func (q *windowsSends) resolvePublic(ctx context.Context, w *sendSelection, c config.Config, choice int) (bool, error) {
	client := sender.NewPresenceClient(c)
	defer client.CloseIdleConnections()
	stage := "offer"
	if choice == explicitStorage {
		stage = "storage"
	} else if choice == explicitWAN {
		stage = "online"
	}
	var previous sendHint
	// A slow quota read can outlive the roster. Keep its result only for
	// the second read in this decision, never across a click or new guard.
	var limits protocol.ServerConfigResponse
	var quotaAt time.Time
	for attempt := 0; attempt < 2; attempt++ {
		before, err := q.activeHint(ctx, w)
		if err != nil {
			w.trace.record(stage, "before_roster", time.Now(), err)
			return false, err
		}
		w.proof = sendProof{hint: before}
		start := time.Now()
		w.trace.record(stage, "push_"+before.label(), start, nil)
		var row sender.Presence
		check, cancel := context.WithTimeout(ctx, sendQueryBudget)
		check, exchange := directhttp.Capture(check)
		if q.verifyServer != nil {
			if !before.known {
				err = sender.ErrPresenceMissing
			} else {
				row.Online = before.online
				limits, err = q.verifyServer(check, c, w.peer, row.Online)
			}
		} else {
			row, err = client.ResolvePresence(check, w.peer, w.pin)
		}
		if check.Err() != nil {
			err = check.Err()
		}
		cancel()
		observed := time.Now()
		actual := sendHint{known: err == nil, online: row.Online}
		source := exchange.Source()
		if err == nil {
			source += "_" + actual.label()
		}
		w.trace.record(stage, source, start, err)
		switch {
		case errors.Is(err, sender.ErrPresenceConflict):
			return false, errSendIdentity
		case errors.Is(err, sender.ErrPresenceDenied):
			return false, errSendPermission
		case errors.Is(err, sender.ErrPresenceServer):
			return false, errSendServer
		case errors.Is(err, sender.ErrPresenceMissing), errors.Is(err, context.DeadlineExceeded):
			continue
		case err != nil:
			return false, errSendUnknown
		}
		if w.pin == "" {
			w.pin = row.Fingerprint
		}
		after, err := q.activeHint(ctx, w)
		if err != nil {
			w.trace.record(stage, "after_roster", start, err)
			return false, err
		}
		if !row.Online && (choice == explicitWAN || c.Allowed(w.peer)&config.Relay == 0) {
			return false, errSendWentOffline
		}
		if after.known && after != actual && (before != after || previous != actual) {
			w.trace.record(stage, "conflict", start, errSendUnknown)
			// A response overtaken by a new push cannot corroborate the next read.
			if before == after {
				previous = actual
			}
			continue
		}
		if !row.Online {
			if q.verifyServer == nil && time.Since(quotaAt) > sendQueryBudget {
				start = time.Now()
				quota, stop := context.WithTimeout(ctx, sendQueryBudget)
				limits, err = client.GetServerConfig(quota)
				if quota.Err() != nil {
					err = quota.Err()
				}
				stop()
				if err == nil && limits.OfflineTTLSeconds <= 0 {
					err = errSendQuota
				}
				quotaAt = time.Now()
				w.trace.record("quota", "http", start, err)
				if err != nil {
					return false, errSendQuota
				}
			}
			final, err := q.activeHint(ctx, w)
			if err != nil {
				w.trace.record(stage, "after_quota", start, err)
				return false, err
			}
			if final != after && final.online || time.Since(observed) > sendPresenceFresh {
				w.trace.record(stage, "refresh_after_quota", observed, nil)
				if final == after {
					previous = actual
				}
				continue
			}
			after = final
			count, total, largest := w.sizes()
			if !limits.OK || limits.MaxOfflineFileBytes <= 0 || limits.MaxOfflineTotalBytes <= 0 {
				return false, errSendQuota
			}
			if count == 0 || largest > limits.MaxOfflineFileBytes || total > limits.MaxOfflineTotalBytes {
				return false, errSendLimit
			}
		}
		w.proof = sendProof{hint: after, at: observed, online: row.Online}
		return row.Online, nil
	}
	return false, errSendUnknown
}

// Before opening a body, refresh expired evidence or a newly contradictory
// hint, including after a pause. Keep this copy private to the relay workers:
// the sender reads its original selection concurrently on every body read.
func (q *windowsSends) relayGuard(w *sendSelection) func(context.Context, bool) (bool, error) {
	var mu sync.Mutex
	gate := &sendSelection{auth: w.auth, peer: w.peer, content: w.content, approved: w.approved, pin: w.pin, proof: w.proof, trace: w.trace}
	return func(ctx context.Context, onlineOnly bool) (bool, error) {
		mu.Lock()
		defer mu.Unlock()
		hint, err := q.activeHint(ctx, gate)
		if err != nil {
			gate.trace.record("guard", "before_payload", time.Now(), err)
			return false, err
		}
		if time.Since(gate.proof.at) > sendPresenceFresh || hint != gate.proof.hint {
			choice := explicitStorage
			if onlineOnly {
				choice = explicitWAN
			}
			if _, err := q.publicState(ctx, gate, choice); err != nil {
				if err == errSendWentOffline {
					return false, sender.ErrOnlinePeerOffline
				}
				return false, err
			}
		}
		if onlineOnly && !gate.proof.online {
			return false, sender.ErrOnlinePeerOffline
		}
		return gate.proof.online, nil
	}
}
