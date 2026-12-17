package relay

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

// Mirrors NewID("cp_"), DefaultClipboardPullTimeout and maxClipboardPullBodyBytes
// on the server. A phone can register over HTTP without maintaining a socket.
var clipboardRequestID = regexp.MustCompile(`^cp_[0-9a-f]{24}$`)

const (
	clipboardTimeout = 10 * time.Second
	clipboardLimit   = 25 << 20
)

func (c *Client) clipboardRoute(ctx context.Context, auth config.Config, peer string) int {
	now := c.opts.Store.Network()
	if ctx.Err() != nil || now.ServerURL == "" || now.Token == "" || now.DeviceID == "" ||
		now.ServerURL != auth.ServerURL || now.Token != auth.Token || now.DeviceID != auth.DeviceID || now.GroupGeneration != auth.GroupGeneration ||
		peer == now.DeviceID || !relayID.MatchString(peer) || now.Hidden(peer) || now.Routes[peer].Conflict != 0 {
		return 0
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if !c.status.Connected {
		return 0
	}
	found := false
	for _, device := range c.status.Devices {
		if device.DeviceID != peer {
			continue
		}
		if found || device.Platform != "android" {
			return 0
		}
		found = true
	}
	if !found {
		return 0
	}
	return now.Allowed(peer) & (config.Direct | config.Relay)
}

// Only runSession's reader touches clipboardRequests. Expire old request IDs
// without allowing an immediate replay to dispatch a second file transfer.
func (c *Client) requestClipboard(socketCtx context.Context, auth config.Config, id, peer string) {
	if !clipboardRequestID.MatchString(id) || c.clipboardRoute(socketCtx, auth, peer) == 0 {
		return
	}
	if _, duplicate := c.clipboardRequests[id]; duplicate {
		return
	}
	select {
	case c.clipboardSlots <- struct{}{}:
	default:
		return
	}
	// Bound replay history without imposing a rate limit on valid requests.
	if len(c.clipboardRequests) >= completedPullCap {
		oldest := ""
		for key, when := range c.clipboardRequests {
			if oldest == "" || when.Before(c.clipboardRequests[oldest]) {
				oldest = key
			}
		}
		delete(c.clipboardRequests, oldest)
	}
	c.clipboardRequests[id] = time.Now()
	ctx, cancel := context.WithTimeout(socketCtx, clipboardTimeout)
	c.wg.Go(func() {
		defer func() { <-c.clipboardSlots }()
		defer cancel()
		route := c.clipboardRoute(ctx, auth, peer)
		if route == 0 {
			return
		}
		// A WS notification alone cannot start a read or a reverse upload.
		pending := func() bool {
			if c.clipboardRoute(ctx, auth, peer) != route {
				return false
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodHead, strings.TrimRight(auth.ServerURL, "/")+"/api/v1/clipboard/pull/"+id, nil)
			if err != nil {
				return false
			}
			req.Header.Set("Authorization", "Bearer "+auth.Token)
			req.Header.Set(protocol.HeaderFromID, peer)
			req.Header.Set(protocol.HeaderToID, auth.DeviceID)
			resp, err := c.httpClient.Do(req)
			if err != nil {
				return false
			}
			resp.Body.Close()
			return resp.StatusCode == http.StatusNoContent && c.clipboardRoute(ctx, auth, peer) == route
		}
		if !pending() {
			return
		}
		snapshot := c.opts.OnClipboardPull(ctx, peer, auth, pending)
		if c.clipboardRoute(ctx, auth, peer) != route {
			return
		}
		switch snapshot.Kind {
		case protocol.KindText, protocol.KindImage:
			if route&config.Relay == 0 || len(snapshot.Body) == 0 || !pending() {
				return
			}
			if len(snapshot.Body) > clipboardLimit {
				snapshot = protocol.ClipboardSnapshot{Kind: "error", Message: "剪贴板内容超过 25 MiB 实时拉取上限"}
			}
		case "queued", "empty", "error":
			if len(snapshot.Body) != 0 {
				return
			}
			snapshot.MimeType, snapshot.Filename = "", ""
		default:
			return
		}
		err := c.postClipboard(ctx, auth, id, peer, snapshot, func() bool {
			return c.clipboardRoute(ctx, auth, peer) == route
		})
		if len(snapshot.Body) != 0 && c.opts.OnClipboardSent != nil {
			c.opts.OnClipboardSent(peer, snapshot.Kind, len(snapshot.Body), err)
		}
	})
}
