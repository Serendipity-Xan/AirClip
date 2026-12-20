package p2p

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"
	"time"

	"airclip/pc-windows/internal/protocol"
)

// Companion for P2PInteropTest. Only candidate exchange is simulated. Never
// call a public STUN service or forward a non-loopback candidate to the peer.
func TestAndroidInteropPeer(t *testing.T) {
	port, err := strconv.ParseUint(os.Getenv("AIRCLIP_TEST_PEER_PORT"), 10, 16)
	if err != nil || port == 0 {
		t.Skip("run through P2PInteropTest")
	}
	peer := net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port)))
	const token = "synthetic-p2p-interop-token"
	body := make([]byte, 393219)
	for i := range body {
		body[i] = byte(i*31 + 7)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	announce := func(session string, candidates []string) error {
		for _, c := range candidates {
			host, p, e := net.SplitHostPort(c)
			if e == nil && host == "127.0.0.1" {
				fmt.Println("PEER", session, p)
				return nil
			}
		}
		return fmt.Errorf("missing loopback")
	}
	switch os.Getenv("AIRCLIP_TEST_ROLE") {
	case "send":
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var offer protocol.P2POfferRequest
			if r.URL.Path != "/api/v1/p2p/offer" || json.NewDecoder(r.Body).Decode(&offer) != nil || announce(offer.SessionID, offer.Candidates) != nil {
				http.Error(w, "invalid", 400)
				return
			}
			_ = json.NewEncoder(w).Encode(protocol.P2POfferResponse{OK: true, SessionID: offer.SessionID, Candidates: []string{peer}})
		}))
		defer server.Close()
		item := SendItem{BatchID: "b_interop", BatchTotal: 1, Kind: protocol.KindFile, Filename: "互通.bin", MimeType: "application/octet-stream", SyncSource: protocol.SyncSourceShare, Size: int64(len(body)), OpenBody: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }}
		res, err := SendBatch(ctx, SendBatchOptions{ServerURL: server.URL, Token: token, FromDeviceID: "win-test", FromDeviceName: "Test", ToDeviceID: "and-test", Items: []SendItem{item}, STUNServers: []string{}, IncludeLoopback: true})
		if err != nil || res.Mode != protocol.ModeP2P || res.Count != 1 || res.Bytes != item.Size {
			t.Fatalf("direct delivery failed: %v", err)
		}
	case "receive":
		sink := &interopSink{want: body}
		err := HandleOffer(ctx, OfferOptions{SessionID: "p2p_interop_test", Token: token, FromDeviceID: "and-test", RemoteCandidates: []string{peer}, SendAnswer: announce, Ingestor: sink, STUNServers: []string{}, IncludeLoopback: true})
		if err != nil || sink.copies != 1 {
			t.Fatalf("received %d deliveries: %v", sink.copies, err)
		}
	default:
		t.Fatal("invalid role")
	}
}

type interopSink struct {
	want   []byte
	copies int
}

func (s *interopSink) Ingest(meta protocol.TransferMeta, r io.Reader) (int64, error) {
	s.copies++
	b, err := io.ReadAll(io.LimitReader(r, int64(len(s.want)+1)))
	if err != nil || !bytes.Equal(s.want, b) || meta.Filename != "互通.bin" || meta.BatchTotal != 1 || s.copies != 1 {
		return 0, fmt.Errorf("incorrect delivery")
	}
	return int64(len(b)), nil
}
