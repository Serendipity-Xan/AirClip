package sender

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"

	"airclip/pc-windows/internal/protocol"
)

// ErrDeliveryUnconfirmed means the peer may already have committed the data.
// Do not replay the request over another route or treat it as a success.
var ErrDeliveryUnconfirmed = errors.New("未收到有效的传输回执，请先确认对方是否已接收，避免重复发送")

// Both v1 push and multipart complete can commit a transfer. A transport
// failure after the POST was written is as ambiguous as a damaged reply.
func doDelivery(client *http.Client, req *http.Request, size int64, lan bool, transferID string) (PushResult, error) {
	var written atomic.Bool
	trace := &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) {
		if info.Err == nil {
			written.Store(true)
		}
	}}
	resp, err := client.Do(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
	if err != nil {
		if written.Load() {
			return PushResult{}, ErrDeliveryUnconfirmed
		}
		return PushResult{}, err
	}
	defer resp.Body.Close()

	mode := protocol.ModeStream
	switch {
	case resp.StatusCode == http.StatusOK:
		if lan {
			mode = protocol.ModeLAN
		}
	case !lan && resp.StatusCode == http.StatusAccepted:
		mode = protocol.ModeOffline
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return PushResult{}, ErrDeliveryUnconfirmed
	default:
		return PushResult{}, parseAPIError(resp)
	}

	// Missing/null bytes must not silently confirm an empty file. Read one
	// bounded JSON value in full, including any trailing data or read error.
	var receipt struct {
		OK         bool   `json:"ok"`
		Bytes      *int64 `json:"bytes"`
		Mode       string `json:"mode"`
		TransferID string `json:"transfer_id"`
	}
	const limit = 64 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(body) > limit || json.Unmarshal(body, &receipt) != nil || !receipt.OK ||
		receipt.Bytes == nil || *receipt.Bytes < 0 || (size >= 0 && *receipt.Bytes != size) ||
		(receipt.Mode != "" && receipt.Mode != mode) || (transferID != "" && receipt.TransferID != transferID) {
		return PushResult{}, ErrDeliveryUnconfirmed
	}
	return PushResult{Mode: mode, TransferID: receipt.TransferID, Bytes: *receipt.Bytes}, nil
}
