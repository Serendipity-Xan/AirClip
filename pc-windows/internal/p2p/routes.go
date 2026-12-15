package p2p

import (
	"encoding/json"
	"errors"

	"airclip/pc-windows/internal/config"
)

var ErrRouteDisabled = errors.New("对方当前未开启公网直连")

type routeReply struct {
	Policy *config.Policy `json:"policy,omitempty"`
	Code   string         `json:"code,omitempty"`
}

// These fields are carried inside existing authenticated frames. Older peers
// ignore the extra FILE_START property and send an empty FILE_START_ACK.
func (o SendBatchOptions) fileStart(meta FileStartMeta) ([]byte, error) {
	var policy *config.Policy
	if o.Store != nil {
		if p := o.Store.PeerPolicy(o.ToDeviceID); p.Mask != 0 {
			policy = &p
		}
	}
	return json.Marshal(struct {
		FileStartMeta
		Policy *config.Policy `json:"policy,omitempty"`
	}{meta, policy})
}

func (o SendBatchOptions) handleRouteReply(frame Frame) bool {
	var reply routeReply
	if len(frame.Payload) == 0 || json.Unmarshal(frame.Payload, &reply) != nil {
		return false
	}
	if o.Store != nil && reply.Policy != nil {
		if c := o.Store.Get(); c.Token == o.Token && c.DeviceID == o.FromDeviceID {
			_ = o.Store.MergePolicy(o.ToDeviceID, *reply.Policy)
		}
	}
	return reply.Code == "ROUTE_DISABLED"
}

// Bind the encrypted metadata to the authenticated offer before merging.
// The receiver must decide admission before allocating a file or sending ACK.
func (o OfferOptions) admit(meta FileStartMeta, payload []byte) ([]byte, bool) {
	get := o.GetConfig
	if get == nil && o.Store != nil {
		get = o.Store.Get
	}
	if get == nil {
		return nil, true
	}
	cfg := get()
	peer := o.FromDeviceID
	if peer == "" || peer == cfg.DeviceID || peer != meta.FromDeviceID || cfg.DeviceID != meta.ToDeviceID || cfg.Token != o.Token {
		return nil, false
	}
	var incoming, reply routeReply
	if o.Store != nil {
		if json.Unmarshal(payload, &incoming) == nil && incoming.Policy != nil {
			_ = o.Store.MergePolicy(peer, *incoming.Policy)
		}
		cfg = get()
		// An unconfigured phone may ask for our policy without sending one.
		// Avoid creating a new restriction for an old, unconfigured pair.
		if cfg.Routes[peer].Effective() != 0 {
			p := o.Store.PeerPolicy(peer)
			reply.Policy = &p
		}
	}
	allowed := cfg.Token == o.Token && cfg.DeviceID == meta.ToDeviceID && cfg.Accept(peer, meta.BatchID, meta.BatchTotal, config.Direct)
	if !allowed {
		reply.Code = "ROUTE_DISABLED"
	}
	if allowed && reply.Policy == nil {
		return nil, true
	}
	data, _ := json.Marshal(reply)
	return data, allowed
}
