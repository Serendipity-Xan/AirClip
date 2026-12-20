package p2p

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"airclip/pc-windows/internal/protocol"
)

// A responder's first PUNCH can arrive on a one-way path while a second
// endpoint has a different NAT mapping from the one in the answer.
func TestDev24PunchRequiresRoundTrip(t *testing.T) {
	listen := func() *net.UDPConn {
		c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	const sid = "private-session"
	key := DeriveSessionKey("test", sid)
	punch := BuildPunchPacket(key[:], sid, TypePunch, RoleInitiator)
	ack := BuildPunchPacket(key[:], sid, TypePunchAck, RoleInitiator)
	for _, oneWay := range []bool{false, true} {
		t.Run(fmt.Sprint(oneWay), func(t *testing.T) {
			local, bad, learned := listen(), listen(), listen()
			recv, stop := startUDPReader(local)
			defer stop()
			incoming := BuildPunchPacket(key[:], sid, TypePunch, RoleResponder)
			dst := local.LocalAddr().(*net.UDPAddr)
			_, _ = bad.WriteToUDP(incoming, dst)
			timeout := 200 * time.Millisecond
			if !oneWay {
				timeout = 2 * time.Second
				_, _ = learned.WriteToUDP(incoming, dst)
				go func() {
					var buf [128]byte
					for count := 0; count < 2; {
						n, _, err := learned.ReadFromUDP(buf[:])
						if err != nil {
							return
						}
						if kind, role, ok := VerifyPunchPacket(key[:], sid, buf[:n]); ok && kind == TypePunch && role == RoleInitiator {
							count++ // lose the first ACK on the learned mapping
						}
					}
					_, _ = learned.WriteToUDP(BuildPunchPacket(key[:], sid, TypePunchAck, RoleResponder), dst)
				}()
			}
			got, err := initiatorPunch(t.Context(), local, recv, key[:], sid, []*net.UDPAddr{bad.LocalAddr().(*net.UDPAddr)}, punch, ack, timeout)
			if oneWay {
				if got != nil || !errors.Is(err, ErrPunchTimeout) || FailureReason(err) != ErrNoPunchAck.Error() {
					t.Fatalf("one-way path counted as direct: %v", err)
				}
			} else if err != nil || got.Port != learned.LocalAddr().(*net.UDPAddr).Port {
				t.Fatalf("mapping retry failed: %v", err)
			}
		})
	}
}

type diagnosticSink struct{ body chan string }

func (s diagnosticSink) Ingest(_ protocol.TransferMeta, r io.Reader) (int64, error) {
	b, err := io.ReadAll(r)
	s.body <- string(b)
	return int64(len(b)), err
}

func TestDev24AnswerFailureIsRedacted(t *testing.T) {
	var out strings.Builder
	err := HandleOffer(t.Context(), OfferOptions{
		SessionID: "private-session", Token: "private-token", FromDeviceID: "private-id",
		Ingestor: diagnosticSink{}, STUNServers: []string{}, IncludeLoopback: true,
		SendAnswer: func(string, []string) error { return errors.New("private-host: private-path") },
		Logf:       func(format string, args ...any) { fmt.Fprintf(&out, format+"\n", args...) },
	})
	if !errors.Is(err, ErrAnswer) || !strings.Contains(out.String(), ErrAnswer.Error()) || strings.Contains(out.String(), "private-") || strings.Contains(out.String(), "answer_sent") {
		t.Fatal("failed answer was hidden, logged unsafely, or treated as sent")
	}
}

func TestDev24RetryAndDiagnostics(t *testing.T) {
	const token, text, batch = "private-token", "private-content", "private-batch"
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
	defer cancel()
	var sendLog, receiveLog strings.Builder
	logger := func(out *strings.Builder) func(string, ...any) {
		return func(format string, args ...any) { fmt.Fprintf(out, format+"\n", args...) }
	}
	sink := diagnosticSink{make(chan string, 2)}
	done := make(chan error, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req protocol.P2POfferRequest
		if r.URL.Path != "/api/v1/p2p/offer" || json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Candidates) == 0 {
			t.Error("unexpected request")
			return
		}
		answer := make(chan string, 1)
		go func() {
			done <- HandleOffer(ctx, OfferOptions{
				SessionID: req.SessionID, Token: token, FromDeviceID: req.FromDeviceID,
				Ingestor: sink, Logf: logger(&receiveLog), RemoteCandidates: req.Candidates[:1],
				STUNServers: []string{}, IncludeLoopback: true,
				SendAnswer: func(_ string, c []string) error { answer <- c[0]; return nil },
			})
		}()
		select {
		case candidate := <-answer:
			_ = json.NewEncoder(w).Encode(protocol.P2POfferResponse{SessionID: req.SessionID, OK: true, Candidates: []string{candidate}})
		case <-ctx.Done():
		}
	}))
	defer srv.Close()
	peer := peerKey{srv.URL, "private-from", "private-to"}
	recentFailures.record(peer, time.Now(), ErrOfferTimeout)
	res, err := SendBatch(ctx, SendBatchOptions{
		ServerURL: srv.URL, Token: token, FromDeviceID: peer.from, ToDeviceID: peer.to,
		STUNServers: []string{}, IncludeLoopback: true, Logf: logger(&sendLog),
		Items: []SendItem{{BatchID: batch, BatchTotal: 1, Kind: protocol.KindText, Filename: "private-name", Size: int64(len(text)),
			OpenBody: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(text)), nil },
		}},
	})
	if err != nil || res.Count != 1 || res.Mode != protocol.ModeP2P || len(sink.body) != 1 || <-sink.body != text {
		t.Fatalf("delivery: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for _, out := range []string{sendLog.String(), receiveLog.String()} {
		for _, forbidden := range []string{"private-", "127.0.0.1", "::1", res.SessionID, srv.URL} {
			if strings.Contains(out, forbidden) {
				t.Fatal("diagnostic leaked data")
			}
		}
		for _, field := range []string{"session=" + DiagnosticID(res.SessionID), "batch=" + DiagnosticID(batch), "stage=local", "stage=peer", "v4=1", "v6=", "stage=punch_ok", "elapsed_ms=", "receipts=1 result=ok"} {
			if !strings.Contains(out, field) {
				t.Fatal("missing", field)
			}
		}
	}
	if !strings.Contains(sendLog.String(), "retry=true stun_ms=600 offer_ms=3000 punch_ms=2000") || !strings.Contains(sendLog.String(), "stage=first_data_ack") || !strings.Contains(receiveLog.String(), "stage=answer_sent") {
		t.Fatal("incomplete retry or data diagnostics")
	}
}
