package relay

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

// NewSessionClient advertises resumable relay support, but never downloads or
// acknowledges content from a server event. The caller owns the choice of one
// invitation and passes the lifetime of that authorization to Receive.
func NewSessionClient(opts Options, allowDirect func(config.Config, string) bool, allowRelay func(config.Config, protocol.TransferMeta) bool, onInvite func(protocol.TransferMeta)) *Client {
	c := NewDirectClient(opts, allowDirect)
	if opts.Store != nil && opts.GetConfig != nil && opts.Ingestor != nil && allowRelay != nil && onInvite != nil {
		c.allowRelay, c.onInvite = allowRelay, onInvite
		if opts.OnClipboardPull != nil {
			c.clipboardRequests = make(map[string]time.Time)
			c.clipboardSlots = make(chan struct{}, 4)
		}
		// The configured authority is part of the user's selection.
		c.httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	return c
}

var relayID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

func validInvitation(m protocol.TransferMeta, device string) bool {
	kind, err := protocol.NormalizeKind(m.Kind)
	if err != nil || kind != m.Kind || !relayID.MatchString(m.TransferID) || device == "" || m.ToDeviceID != device ||
		m.FromDeviceID == device || strings.TrimSpace(m.FromDeviceID) == "" || strings.TrimSpace(m.BatchID) == "" ||
		m.BatchIndex < 0 || m.BatchIndex >= m.BatchTotal || m.Filename == "" || m.Size < -1 || (m.Size == -1 && m.Mode != protocol.ModeStream) ||
		(m.SyncSource != "" && protocol.NormalizeSyncSource(m.SyncSource) != m.SyncSource) {
		return false
	}
	if m.RelayV == 2 {
		return validRelayMeta(m, device)
	}
	return (m.RelayV == 0 || m.RelayV == 1) && m.ChunkSize == 0 && (m.Mode == protocol.ModeStream || m.Mode == protocol.ModeOffline)
}

func (c *Client) relayAllowed(auth config.Config, m protocol.TransferMeta) bool {
	live := c.opts.Store.Network()
	return live.Token != "" && live.Token == auth.Token && live.DeviceID == auth.DeviceID && live.GroupGeneration == auth.GroupGeneration &&
		live.ServerURL != "" && live.ServerURL == auth.ServerURL && !live.Hidden(m.FromDeviceID) &&
		live.Allowed(m.FromDeviceID)&config.Relay != 0 && c.allowRelay(auth, m)
}

func (c *Client) sessionMessage(cfg config.Config, payload []byte) {
	var msg protocol.WSServerMessage
	if json.Unmarshal(payload, &msg) != nil {
		return
	}
	switch msg.Type {
	case "welcome":
		for _, m := range msg.PendingItems {
			c.invite(cfg, m)
		}
	case "incoming_transfer":
		if msg.Transfer != nil {
			c.invite(cfg, *msg.Transfer)
		}
	case "relay_committed":
		if msg.Transfer != nil && c.opts.OnRelayCommitted != nil {
			c.opts.OnRelayCommitted(*msg.Transfer)
		}
	}
}

func (c *Client) invite(cfg config.Config, m protocol.TransferMeta) {
	generation := cfg.GroupGeneration
	m.GroupGeneration = &generation
	if !validInvitation(m, cfg.DeviceID) || !c.relayAllowed(cfg, m) {
		return
	}
	c.mu.RLock()
	_, busy := c.inFlightPull[m.TransferID]
	when, done := c.completedPull[m.TransferID]
	c.mu.RUnlock()
	if !busy && (!done || time.Since(when) >= completedPullTTL) {
		c.onInvite(m)
	}
}

type incomingStarter interface {
	BeginIncoming(protocol.TransferMeta, string) (protocol.TransferMeta, *transfer.Task)
}

// Receive synchronously claims one selected invitation. Network requests and
// replay protection use the server ID. The application may supply its own ID
// and task for every local callback, including publication and duplicates.
func (c *Client) Receive(ctx context.Context, m protocol.TransferMeta) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.allowRelay == nil {
		return errSession
	}
	auth := c.opts.GetConfig()
	if !validInvitation(m, auth.DeviceID) || (m.GroupGeneration != nil && *m.GroupGeneration != auth.GroupGeneration) {
		return errSession
	}
	generation := auth.GroupGeneration
	m.GroupGeneration = &generation
	if !c.relayAllowed(auth, m) {
		return context.Canceled
	}
	c.mu.Lock()
	if _, busy := c.inFlightPull[m.TransferID]; busy {
		c.mu.Unlock()
		return errors.New("此项正在领取")
	}
	if when, done := c.completedPull[m.TransferID]; done && time.Since(when) < completedPullTTL {
		c.mu.Unlock()
		return nil
	}
	p := newRelayPull(ctx, c, auth, m)
	c.inFlightPull[m.TransferID] = p
	c.mu.Unlock()
	defer func() {
		p.cancel()
		p.cleanup()
		c.mu.Lock()
		delete(c.inFlightPull, m.TransferID)
		c.mu.Unlock()
	}()
	if starter, ok := c.opts.Ingestor.(incomingStarter); ok {
		p.local, p.task = starter.BeginIncoming(m, auth.Token)
		if p.task == nil {
			return context.Canceled
		}
	} else {
		p.task = transfer.Incoming(m)
	}
	if tracker, ok := c.opts.Ingestor.(protocol.ReceiveTracker); ok {
		defer tracker.BeginReceive(p.local)()
	}
	// attempt includes automatic, in-process resumption. Do not enter the
	// Windows retry prompt or create a second task for the same selection.
	var err error
	if m.RelayV == 2 {
		err = p.attempt()
	} else {
		err = p.receiveV1()
	}
	if p.delivered {
		if err != nil {
			c.logf("relay %s published, receipt unconfirmed: %v", m.TransferID, err)
		}
		return nil
	}
	if errors.Is(err, transfer.ErrCancelled) || p.task.State() == transfer.Cancelled || ctx.Err() != nil {
		p.task.Control(transfer.Cancelled)
		return transfer.ErrCancelled
	}
	if err == nil {
		err = errSession
	}
	p.task.Fail(err.Error(), nil)
	return err
}
