package transfer

import "strings"

// TaskbarSample is private to the Windows process. Group is an ephemeral
// per-snapshot number so identical wire keys from two devices never mix.
// No paths, names or device identifiers leave the registry here.
type TaskbarSample struct {
	Group                                            int
	Sending, Done, Paused, Reconnecting, Queued, Gap bool
	Size, Bytes                                      int64
}

// Do not block the Win32 message pump on a receipt or cancellation write.
// On contention the caller keeps the previous icon until its next tick.
func TaskbarSnapshot() ([]TaskbarSample, bool) {
	if !registry.TryLock() {
		return nil, false
	}
	defer registry.Unlock()
	type key struct {
		batch, peer, local string
		sending            bool
	}
	// A completed batch may remain in the registry for history. Avoid
	// allocating rows or grouping its files every timer tick while idle.
	live := false
	for t := range registry.tasks.all {
		if t.live() {
			live = true
			break
		}
	}
	if !live {
		return nil, true
	}
	groups := map[key]int{}
	var rows []TaskbarSample
	for t := range registry.tasks.all {
		if !t.live() && t.local != Done {
			continue
		}
		v := t.v
		k := key{v.Batch, t.peerID, t.localID, v.Sending}
		id, ok := groups[k]
		if !ok {
			id = len(groups) + 1
			groups[k] = id
		}
		reconnect := strings.HasPrefix(v.Note, "等待局域网恢复，") || strings.HasPrefix(v.Note, "等待网络，正在自动重试") || strings.HasPrefix(v.Note, "等待网络或发送端，正在自动重试") || strings.HasPrefix(v.Note, "正在重连")
		rows = append(rows, TaskbarSample{Group: id, Sending: v.Sending, Done: t.local == Done,
			Paused: t.local == Paused || t.remotePaused() || t.wholePaused(), Reconnecting: reconnect,
			Queued: v.Sending && v.Route == "" && v.Bytes == 0 && !reconnect, Gap: strings.HasPrefix(v.ID, "gap:"), Size: v.Size, Bytes: v.Bytes})
	}
	return rows, true
}
