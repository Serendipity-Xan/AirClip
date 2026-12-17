package p2p

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

var ErrRouteDisabled = errors.New("对方当前未开启公网直连")

type routeReply struct {
	Policy *config.Policy `json:"policy,omitempty"`
	Code   string         `json:"code,omitempty"`
}

func sessionPeer(c config.Config, token, peer string, generation *uint64) bool {
	return c.Token == token && c.DeviceID != "" && !c.Disconnect && !c.Hidden(peer) &&
		(generation == nil || c.GroupGeneration == *generation) && peer != "" && peer != c.DeviceID &&
		len(peer) <= 160 && strings.TrimSpace(peer) == peer && strings.IndexFunc(peer, unicode.IsControl) < 0
}

func (o SendBatchOptions) auth(ctx context.Context) (config.Config, error) {
	if err := ctx.Err(); err != nil {
		return config.Config{}, err
	}
	if o.Check != nil {
		if err := o.Check(); err != nil {
			return config.Config{}, err
		}
	}
	if o.Store == nil {
		return config.Config{}, nil
	}
	c := o.Store.Get()
	if !sessionPeer(c, o.Token, o.ToDeviceID, o.GroupGeneration) || c.DeviceID != o.FromDeviceID || c.ServerURL != o.ServerURL {
		return config.Config{}, context.Canceled
	}
	return c, nil
}

func (o SendBatchOptions) check(ctx context.Context) error {
	_, err := o.auth(ctx)
	return err
}

type clipboardPullKey struct{}

// WithClipboardPull marks a reverse response to an explicit clipboard request.
// This is a hint for text deduplication, never permission to start a transfer.
func WithClipboardPull(ctx context.Context) context.Context {
	return context.WithValue(ctx, clipboardPullKey{}, true)
}

// These fields are carried inside existing authenticated frames. Older peers
// ignore the extra FILE_START property and send an empty FILE_START_ACK.
func (o SendBatchOptions) fileStart(ctx context.Context, meta FileStartMeta) ([]byte, error) {
	var policy *config.Policy
	if o.Store != nil {
		cfg, err := o.auth(ctx)
		if err != nil {
			return nil, err
		}
		p, err := o.Store.ExchangePolicy(ctx, cfg, o.ToDeviceID, config.Policy{})
		if err != nil {
			return nil, err
		}
		if p.Mask != 0 {
			policy = &p
		}
	}
	pull := ctx.Value(clipboardPullKey{}) == true && meta.Kind == protocol.KindText &&
		meta.SyncSource == protocol.SyncSourceClipboard && meta.BatchIndex == 0 && meta.BatchTotal == 1
	return json.Marshal(struct {
		FileStartMeta
		Policy       *config.Policy `json:"policy,omitempty"`
		ExplicitPull bool           `json:"explicit_pull,omitempty"`
	}{meta, policy, pull})
}

func (o SendBatchOptions) handleRouteReply(ctx context.Context, frame Frame) error {
	var reply routeReply
	if len(frame.Payload) != 0 && json.Unmarshal(frame.Payload, &reply) == nil && o.Store != nil && reply.Policy != nil {
		cfg, err := o.auth(ctx)
		if err != nil {
			return err
		}
		if _, err := o.Store.ExchangePolicy(ctx, cfg, o.ToDeviceID, *reply.Policy); err != nil {
			return err
		}
	}
	if reply.Code == "ROUTE_DISABLED" {
		return ErrRouteDisabled
	}
	return o.check(ctx)
}

func (o OfferOptions) matches(cfg config.Config, m protocol.TransferMeta) bool {
	return sessionPeer(cfg, o.Token, o.FromDeviceID, o.GroupGeneration) &&
		m.FromDeviceID == o.FromDeviceID && m.ToDeviceID == cfg.DeviceID
}

// Preserve the legacy batch admission rule. The local task adapter additionally
// requires an enabled, unambiguous direct route, including during publication.
func (o OfferOptions) allowed(cfg config.Config, m protocol.TransferMeta) bool {
	if !o.matches(cfg, m) {
		return false
	}
	if _, strict := o.Ingestor.(incomingStarter); strict {
		return cfg.Allowed(m.FromDeviceID)&config.Direct != 0 && cfg.Routes[m.FromDeviceID].Conflict == 0
	}
	return cfg.Accept(m.FromDeviceID, m.BatchID, m.BatchTotal, config.Direct)
}

// Bind the encrypted metadata to the authenticated offer before merging.
// The receiver must decide admission before allocating a file or sending ACK.
func (o OfferOptions) admit(ctx context.Context, m protocol.TransferMeta, payload []byte) ([]byte, bool) {
	if o.GetConfig == nil {
		return nil, true
	}
	cfg := o.GetConfig()
	if !o.matches(cfg, m) {
		return nil, false
	}
	// A newer policy can update a legacy pair. For an explicitly selected
	// direct session, it must not reopen a route revoked since signalling.
	if _, strict := o.Ingestor.(incomingStarter); strict && !o.allowed(cfg, m) {
		return nil, false
	}
	peer := m.FromDeviceID
	var incoming, reply routeReply
	if o.Store != nil {
		if err := json.Unmarshal(payload, &incoming); err != nil {
			return nil, false
		}
		// An old, unconfigured pair must not create a new restriction.
		if incoming.Policy != nil || cfg.Routes[peer].Effective() != 0 {
			var policy config.Policy
			if incoming.Policy != nil {
				policy = *incoming.Policy
			}
			p, err := o.Store.ExchangePolicy(ctx, cfg, peer, policy)
			if err != nil || p.Mask == 0 {
				return nil, false
			}
			reply.Policy = &p
		}
		cfg = o.GetConfig()
		if !o.matches(cfg, m) {
			return nil, false
		}
	}
	allowed := o.allowed(cfg, m)
	if !allowed {
		reply.Code = "ROUTE_DISABLED"
	}
	if allowed && reply.Policy == nil {
		return nil, true
	}
	data, _ := json.Marshal(reply)
	return data, allowed
}
