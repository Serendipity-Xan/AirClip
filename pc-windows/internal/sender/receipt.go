package sender

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync/atomic"

	"airclip/pc-windows/internal/protocol"
)

// ErrDeliveryUnconfirmed means the peer may already have committed the data.
// Do not replay the request over another route or treat it as a success.
var ErrDeliveryUnconfirmed = errors.New("未收到有效的传输回执，请先确认对方是否已接收，避免重复发送")

// encoding/json accepts repeated keys and case-insensitive field aliases.
// Do not allow a later field to turn a negative receipt into a confirmation.
func uniqueReceiptFields(body []byte) bool {
	d := json.NewDecoder(bytes.NewReader(body))
	open, err := d.Token()
	if err != nil || open != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool)
	for d.More() {
		tok, err := d.Token()
		key, ok := tok.(string)
		if err != nil || !ok {
			return false
		}
		key = strings.ToLower(key)
		if seen[key] {
			return false
		}
		seen[key] = true
		var raw json.RawMessage
		if d.Decode(&raw) != nil {
			return false
		}
	}
	return true
}

// A cancelled Do can return before the transport calls WroteRequest. Mark
// possible delivery before handing the last bytes (or chunked EOF) to it.
// This is not proof of success; only the peer's receipt can provide that.
type deliveryBody struct {
	io.ReadCloser
	length, read int64
	possible     *atomic.Bool
}

func (b *deliveryBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.read += int64(n)
	if (b.length > 0 && b.read >= b.length) || (b.length <= 0 && err == io.EOF) {
		b.possible.Store(true)
	}
	return n, err
}

// Both v1 push and multipart complete can commit a transfer.
func doDelivery(client *http.Client, req *http.Request, size int64, lan bool, transferID string) (PushResult, error) {
	var possible atomic.Bool
	trace := &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) {
		if info.Err == nil {
			possible.Store(true)
		}
	}}
	bodyless := req.Body == nil || req.Body == http.NoBody
	if bodyless {
		// Empty pushes and multipart completion have no body read to observe.
		trace.WroteHeaders = func() { possible.Store(true) }
	}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
	if !bodyless {
		req.Body = &deliveryBody{ReadCloser: req.Body, length: req.ContentLength, possible: &possible}
	}
	resp, err := client.Do(req)
	if err != nil {
		if possible.Load() {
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
	case resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusGatewayTimeout:
		if lan {
			return PushResult{}, ErrDeliveryUnconfirmed
		}
		return PushResult{}, relayGatewayError(resp, transferID != "")
	default:
		return PushResult{}, parseAPIError(resp)
	}

	// Missing/null bytes must not silently confirm an empty file. Read one
	// bounded JSON value in full, including any trailing data or read error.
	var receipt struct {
		OK         bool   `json:"ok"`
		Delivered  bool   `json:"delivered"`
		Bytes      *int64 `json:"bytes"`
		Mode       string `json:"mode"`
		TransferID string `json:"transfer_id"`
	}
	const limit = 64 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(body) > limit || json.Unmarshal(body, &receipt) != nil || !uniqueReceiptFields(body) || !receipt.OK ||
		receipt.Bytes == nil || *receipt.Bytes < 0 || (size >= 0 && *receipt.Bytes != size) ||
		(receipt.Mode != "" && receipt.Mode != mode) || (transferID != "" && receipt.TransferID != transferID) {
		return PushResult{}, ErrDeliveryUnconfirmed
	}
	return PushResult{Mode: mode, TransferID: receipt.TransferID, Bytes: *receipt.Bytes,
		peerConfirmed: mode == protocol.ModeStream && receipt.Mode == protocol.ModeStream && receipt.Delivered}, nil
}

// A gateway may replace a successful push or multipart completion response
// after the receiver committed or the server stored the file. Only the
// service's explicit pre-commit failures are safe to report as ordinary errors.
func relayGatewayError(resp *http.Response, multipart bool) error {
	const limit = 4096
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	var failure protocol.ErrorResponse
	if err != nil || len(body) > limit || json.Unmarshal(body, &failure) != nil || !uniqueReceiptFields(body) || failure.OK {
		return ErrDeliveryUnconfirmed
	}
	// Unlike a single push, multipart completion can also time out draining
	// an already claimed stream (server/internal/api/multipart.go).
	if (!multipart && resp.StatusCode == http.StatusGatewayTimeout && failure.Code == "RECEIVER_TIMEOUT") ||
		(resp.StatusCode == http.StatusBadGateway && failure.Code == "STREAM_ABORTED") {
		return &APIError{StatusCode: resp.StatusCode, Code: failure.Code, Message: failure.Error}
	}
	return ErrDeliveryUnconfirmed
}
