package p2p

import (
	"context"
	"fmt"
	"strings"
	"time"

	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

// The application can replace the wire ID with a local instance ID. Use the
// returned metadata for every callback. Only the file index is used on UDP.
type incomingStarter interface {
	BeginIncoming(protocol.TransferMeta, string) (protocol.TransferMeta, *transfer.Task)
}

func (o OfferOptions) incomingMeta(meta FileStartMeta, fileIdx uint16) protocol.TransferMeta {
	kind, err := protocol.NormalizeKind(meta.Kind)
	if err != nil {
		kind = protocol.KindFile
	}
	batchID := strings.TrimSpace(meta.BatchID)
	if batchID == "" {
		batchID = "b_" + o.SessionID
	}
	filename := strings.TrimSpace(meta.Filename)
	if filename == "" {
		filename = "file.bin"
		if kind == protocol.KindText {
			filename = "clipboard.txt"
		}
	}
	fromName := strings.TrimSpace(meta.FromDeviceName)
	if fromName == "" {
		fromName = meta.FromDeviceID
		if fromName == "" {
			fromName = "未知设备"
		}
	}
	return protocol.TransferMeta{
		GroupGeneration: o.GroupGeneration,
		TransferID:      fmt.Sprintf("%s_%d", o.SessionID, fileIdx),
		BatchID:         batchID,
		BatchIndex:      meta.BatchIndex,
		BatchTotal:      max(meta.BatchTotal, 1),
		FromDeviceID:    meta.FromDeviceID,
		FromDeviceName:  fromName,
		ToDeviceID:      meta.ToDeviceID,
		Kind:            kind,
		Filename:        filename,
		MimeType:        meta.MimeType,
		Size:            meta.Size,
		Mode:            protocol.ModeP2P,
		SyncSource:      protocol.NormalizeSyncSource(meta.SyncSource),
		CreatedAt:       time.Now().Unix(),
	}
}

func (a *activeRecvFile) check(ctx context.Context, opts OfferOptions) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.task != nil && a.task.State() == transfer.Cancelled {
		return transfer.ErrCancelled
	}
	if opts.GetConfig != nil && !opts.allowed(opts.GetConfig(), a.meta) {
		return ErrRouteDisabled
	}
	return nil
}
