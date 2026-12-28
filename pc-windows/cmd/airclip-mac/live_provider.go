package main

import (
	"context"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
)

// This exact message is allowlisted by Android's LivePullHttp.
const pullSendInstead = "请求设备仅支持拉取 25 MiB 以内的单个文件，请在电脑上主动发送"

type verifiedPull struct {
	epoch     uint64
	pin, addr string
	file      lan.LiveClipboardFile
}

func (a *engine) requesterValidLocked(id string, auth config.Config, v *verifiedPull) bool {
	p, ok := a.livePeerLocked(id)
	return ok && p.DeviceID == id && a.discoveryEpoch == v.epoch && strings.EqualFold(p.LANCertFP, v.pin) &&
		(slices.Contains(p.LANAddrs, v.addr) || auth.Routes[id].Address == v.addr)
}

// No discovery, retries or redirects during a reverse check. Probe only a
// known pinned endpoint on the actual GET's source IP, never an address from
// request headers. A ticket must be consumed before asking AppKit to read.
func (a *engine) liveSnapshot(ctx context.Context, id string, auth config.Config, opt lan.LivePullOptions) lan.LiveClipboardResult {
	if !opt.AcceptFile && opt.PullID == "" {
		return lan.LiveClipboardResult{ClipboardSnapshot: a.readSnapshot(ctx, nil, id, auth, nil)}
	}
	refused := lan.LiveClipboardResult{ClipboardSnapshot: protocol.ClipboardSnapshot{Kind: "error", Message: "本次拉取未获确认，请重新发起"}}
	remote, err := netip.ParseAddrPort(opt.RemoteAddr)
	if err != nil || !opt.AcceptFile || !lan.ValidPullID(opt.PullID) || ctx.Err() != nil || a.ctx.Err() != nil {
		return refused
	}
	a.peerMu.Lock()
	p, ok := a.livePeerLocked(id)
	v := &verifiedPull{epoch: a.discoveryEpoch, pin: p.LANCertFP}
	a.peerMu.Unlock()
	route := auth.Routes[id]
	if !ok || p.DeviceID != id || !validLANPeer(&auth, p) || route.Fingerprint != "" && !strings.EqualFold(route.Fingerprint, v.pin) ||
		!lan.LivePullAllowed(a.store.Network(), auth, id) || auth.MacRemovedDeviceIDs[id] {
		return refused
	}
	addresses := p.LANAddrs
	if route.Address != "" {
		addresses = []string{route.Address}
	}
	p.LANAddrs = nil
	for _, raw := range addresses {
		if addr, err := netip.ParseAddrPort(raw); err == nil && addr.Addr().Unmap() == remote.Addr().Unmap() {
			p.LANAddrs = append(p.LANAddrs, raw)
		}
	}
	if len(p.LANAddrs) == 0 {
		return refused
	}
	addr, client, _ := sender.ProbeLiveLAN(ctx, auth, p)
	if client == nil {
		return refused
	}
	defer client.CloseIdleConnections()
	v.addr = addr
	a.peerMu.Lock()
	valid := a.requesterValidLocked(id, auth, v) && lan.LivePullAllowed(a.store.Network(), auth, id)
	a.peerMu.Unlock()
	if !valid || a.ctx.Err() != nil {
		return refused
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, "https://"+addr+"/api/v1/lan/clipboard/confirm", nil)
	if err != nil {
		return refused
	}
	req.Header.Set("Authorization", "Bearer "+auth.Token)
	req.Header.Set(protocol.HeaderFromID, auth.DeviceID)
	req.Header.Set(protocol.HeaderToID, id)
	req.Header.Set(lan.PullIDHeader, opt.PullID)
	resp, err := client.Do(req)
	if err != nil {
		return refused
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return refused
	}
	snap := a.readSnapshotFor(ctx, nil, id, auth, nil, v)
	result := lan.LiveClipboardResult{ClipboardSnapshot: snap}
	if snap.Kind == protocol.KindFile {
		result.Files = []lan.LiveClipboardFile{v.file}
	}
	return result
}

// The shared writer checks the reopened handle against Info (identity, size,
// modification time) before emitting headers and checks policy on every block.
func (a *engine) liveFile(ctx context.Context, id string, auth config.Config, v *verifiedPull, path string, info os.FileInfo) lan.LiveClipboardFile {
	return lan.LiveClipboardFile{Name: filepath.Base(path), Info: info, Open: func() (*os.File, error) {
		a.peerMu.Lock()
		valid := a.requesterValidLocked(id, auth, v) && lan.LivePullAllowed(a.store.Network(), auth, id)
		a.peerMu.Unlock()
		if !valid || ctx.Err() != nil || a.ctx.Err() != nil || !publicSelection(a.stage, []string{path}) {
			return nil, os.ErrPermission
		}
		entry, err := os.Lstat(path)
		if err != nil || !entry.Mode().IsRegular() || !os.SameFile(entry, info) {
			return nil, os.ErrPermission
		}
		return os.Open(path)
	}}
}
