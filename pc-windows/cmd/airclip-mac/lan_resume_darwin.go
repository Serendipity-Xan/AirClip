package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
)

func (a *engine) startLAN(cert *lan.CertBundle, agg *macReceiver) (*lan.Server, error) {
	return lan.StartReceiptServer(a.store.Get().LANPort, cert, a.store.Get, agg, filepath.Join(filepath.Dir(a.store.Path()), "lan-receipts"), a.store)
}
func pauseLAN(s *lan.Server) { s.PauseForExit() }

// The journal is the only outgoing ledger. Never persist a session capability,
// bitmap, group secret or address. Reconstruct the commitment from the user's
// fresh selection, including the original pin but allowing an IP change.
func lanCommitment(c config.Config, p protocol.DeviceInfo, batch, path, digest string, info os.FileInfo) string {
	st := info.Sys().(*syscall.Stat_t)
	sum := sha256.Sum256(fmt.Appendf(nil, "mac-lan-v1:%q:%d:%q:%q:%d:%q:%q:%q:%d:%d:%d:%d:%s", c.Token, c.ReceiptEpoch, c.DeviceID, p.DeviceID, c.LANPeerVersion(p.DeviceID), strings.ToLower(p.LANCertFP), batch, path, st.Dev, st.Ino, info.Size(), info.ModTime().UnixNano(), digest))
	return batch + ":" + hex.EncodeToString(sum[:])
}

// Fail closed before init. Swift acknowledges only after the shadow failure
// row is written atomically. A crash before the ACK cannot strand any PUTs.
func (a *engine) checkpointLAN(ctx context.Context, id string) error {
	reply := make(chan command, 1)
	a.readMu.Lock()
	a.pending[id] = reply
	a.readMu.Unlock()
	defer func() { a.readMu.Lock(); delete(a.pending, id); a.readMu.Unlock() }()
	if err := a.emit(event{"event": "checkpointLAN", "id": id}); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case r := <-reply:
		if r.Op == "checkpointLAN" && r.Saved {
			return nil
		}
	case <-time.After(10 * time.Second):
	}
	return errLANCheckpoint
}

func (a *engine) sendLANFile(ctx context.Context, s *sender.Sender, p protocol.DeviceInfo, req command, initial config.Config, state *lanAttempt) (sender.PushResult, error) {
	var empty sender.PushResult
	resume := req.LANResume != ""
	path, info := req.Paths[0], req.approved[0]
	if info.Size() > 65536*int64(sender.LANMultipartChunkSize) {
		return empty, errSelectionChanged
	}
	id := p.DeviceID
	if p.LANCertFP == "" {
		p.LANCertFP = initial.Routes[id].Fingerprint
	}
	// Pin the entire operation to dispatch, not a later re-read during hashing.
	current := func() config.Config {
		c := a.lanConfig()
		if !c.SameRoutePeer(initial, id) || c.ReceiptEpoch != initial.ReceiptEpoch || c.MacRemovedDeviceIDs[id] {
			return config.Config{}
		}
		return c
	}
	if current().Token == "" {
		return empty, sender.ErrNoAllowedRoute
	}
	// Retain the normal LAN policy exchange. This helper's lanConfig disables WAN.
	s.SyncLANRoutes(ctx, []protocol.DeviceInfo{p})
	tracked := sender.New(current)
	capable, err := tracked.SupportsLANResume(ctx, p)
	if err != nil {
		return empty, err
	}
	if !capable {
		if resume {
			return empty, errLegacyLAN
		}
		state.legacy = true
		return s.SendSelectedFiles(ctx, p, req.Paths, protocol.SyncSourceShare, req.approved)
	}
	var nonce [16]byte
	rand.Read(nonce[:])
	batch := "b_" + hex.EncodeToString(nonce[:])
	if resume {
		if len(req.LANResume) != 99 {
			return empty, errLANIdentity
		}
		batch = req.LANResume[:34]
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return empty, errSelectionChanged
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || !stat.Mode().IsRegular() || !os.SameFile(stat, info) || stat.Size() != info.Size() || !stat.ModTime().Equal(info.ModTime()) {
		return empty, errSelectionChanged
	}
	h := sha256.New()
	for left := info.Size(); left > 0; {
		if ctx.Err() != nil {
			return empty, ctx.Err()
		}
		n, err := io.CopyN(h, f, min(left, 4<<20))
		if err != nil {
			return empty, errSelectionChanged
		}
		left -= n
	}
	digest := hex.EncodeToString(h.Sum(nil))
	state.key = lanCommitment(initial, p, batch, path, digest, info)
	if resume && state.key != req.LANResume {
		return empty, errLANIdentity
	}
	tracked.OnTask = s.OnTask
	tracked.SetLANRediscovery(func(ctx context.Context) []protocol.DeviceInfo {
		a.peerMu.Lock()
		defer a.peerMu.Unlock()
		if next, ok := a.livePeerLocked(id); ok && ctx.Err() == nil {
			return []protocol.DeviceInfo{next}
		}
		return nil
	})
	item := sender.TrackedFile{Path: path, Info: info, Digest: digest, Resume: resume}
	mark := func(_ int, phase string) error {
		if phase != "pending" {
			return nil // resume already has a durable row; terminal events replace it
		}
		err := a.checkpointLAN(ctx, state.id)
		// Serialize authorization with control/tick before sender can start
		// init or publish a failure. A late ACK cannot revive a cancelled task.
		a.taskMu.Lock()
		defer a.taskMu.Unlock()
		if state.row == nil || a.active[state.id] != state.row {
			return context.Canceled
		}
		if err != nil {
			state.row.lanPreflight = errLANCheckpoint
			return errLANCheckpoint
		}
		state.row.lanPreflight = nil
		return nil
	}
	return tracked.SendTrackedLANWithCancel(ctx, p, batch, 1, []sender.TrackedFile{item}, mark, sender.LANBatchHooks{RequireResume: true})
}
