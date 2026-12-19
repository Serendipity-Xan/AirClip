package tray

import (
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/transfer"
)

// TaskbarFrame is display-only. Even a fully written request body is not
// evidence of delivery. No network or control action consumes this value.
type TaskbarFrame struct {
	State   string
	Percent int
	Color   string
}

// Only completed siblings of a still-live batch contribute. A serial queue's
// untouched tail contributes bytes but must not mask its paused/retrying head.
func TaskbarProgress(rows []transfer.TaskbarSample, waiting bool, scope, color string) TaskbarFrame {
	if !config.ValidTaskbarSettings(scope, color) {
		scope, color = config.DefaultTaskbarScope, config.DefaultTaskbarColor
	}
	type group struct{ active, started, gap bool }
	groups := map[int]group{}
	for _, r := range rows {
		if r.Done || scope == "send" && !r.Sending || scope == "receive" && r.Sending {
			continue
		}
		g := groups[r.Group]
		g.active = true
		g.started = g.started || !r.Queued
		g.gap = g.gap || r.Gap
		groups[r.Group] = g
	}
	if len(groups) == 0 {
		if waiting && scope != "receive" {
			return TaskbarFrame{State: "waiting", Color: color}
		}
		return TaskbarFrame{}
	}
	var done, total float64
	var running, paused, retry, gap bool
	for _, r := range rows {
		g := groups[r.Group]
		if !g.active {
			continue
		}
		if r.Size > 0 && !r.Gap {
			total += float64(r.Size)
			done += float64(min(r.Size, max(0, r.Bytes)))
		}
		if r.Done || (r.Queued && g.started) {
			continue
		}
		gap = gap || g.gap
		switch {
		case r.Paused:
			paused = true
		case r.Reconnecting:
			retry = true
		default:
			running = true
		}
	}
	f := TaskbarFrame{State: "running", Color: color}
	if total > 0 {
		f.Percent = min(100, int(done*100/total))
	}
	// Incoming gap slots have no size for the unseen tail. Keep a visible
	// unfilled segment instead of reporting a completed batch.
	if gap {
		f.Percent = min(99, f.Percent)
	}
	if !running {
		if paused && !retry {
			f.State = "paused"
		} else if retry && !paused {
			f.State = "reconnecting"
		}
	}
	return f
}
