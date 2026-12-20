package main

import (
	"context"
	"errors"
	"sync"
	"time"

	"airclip/pc-windows/internal/config"
)

// A sample belongs to one server and group, never to a device or transfer.
// Time the existing periodic/manual policy request rather than polling the
// network from the WebView. Ignore a slow completion after a later attempt.
type homeProbe struct {
	mu     sync.Mutex
	seq    uint64
	group  uint64
	server string
	at     time.Time
	ms     int64
	failed bool
}

func (p *homeProbe) invalidate(c config.Config) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c.Disconnect || c.GroupGeneration != p.group || c.ServerURL != p.server {
		p.seq++
		p.at = time.Time{}
	}
}

func (p *homeProbe) begin(c config.Config) func(error) {
	p.mu.Lock()
	p.seq++
	seq := p.seq
	if p.group != c.GroupGeneration || p.server != c.ServerURL {
		p.at = time.Time{}
	}
	p.group, p.server = c.GroupGeneration, c.ServerURL
	p.mu.Unlock()
	start := time.Now()
	return func(err error) {
		end := time.Now()
		p.mu.Lock()
		defer p.mu.Unlock()
		if seq != p.seq {
			return
		}
		p.at, p.ms, p.failed = end, -1, false
		if err == nil {
			p.ms = end.Sub(start).Milliseconds()
		} else {
			// An HTTP error or an invalid policy response does not prove a network outage.
			p.failed = errors.Is(err, context.DeadlineExceeded) || errors.Is(err, config.ErrRouteNetwork)
		}
	}
}

func (p *homeProbe) snapshot(c config.Config, now time.Time) (int64, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c.Disconnect || c.ServerURL == "" || c.ServerURL != p.server || c.GroupGeneration != p.group ||
		p.at.IsZero() || now.Before(p.at) || now.Sub(p.at) > 15*time.Second {
		return -1, false
	}
	return p.ms, p.failed
}
