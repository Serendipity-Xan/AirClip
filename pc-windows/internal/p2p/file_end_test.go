package p2p

import (
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// A zero-byte item goes directly from FILE_START_ACK to FILE_END, so a
// closed receive channel exercises the exact boundary without a timer.
func TestFileEndSocketClosed(t *testing.T) {
	for _, scenario := range []string{"beforeStartAck", "writeFailed", "submitted", "unknownStatus", "malformedSuccess"} {
		t.Run(scenario, func(t *testing.T) {
			conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			addr := conn.LocalAddr().(*net.UDPAddr)
			key := DeriveSessionKey("test", "session")
			aead, err := NewSessionAEAD(key)
			if err != nil {
				t.Fatal(err)
			}
			packets := make(chan udpPacket, 2)
			if scenario != "beforeStartAck" {
				packets <- udpPacket{data: SealFrame(aead, FrameFileStartAck, RoleResponder, 0, 0, 1, nil)}
			}
			if scenario == "unknownStatus" {
				packets <- udpPacket{data: SealFrame(aead, FrameFileEndAck, RoleResponder, 0, 0, 2, []byte{255})}
			}
			if scenario == "malformedSuccess" {
				packets <- udpPacket{data: SealFrame(aead, FrameFileEndAck, RoleResponder, 0, 0, 2, []byte{FileEndOK, 0})}
			}
			close(packets)
			item := SendItem{OpenBody: func() (io.ReadCloser, error) {
				if scenario == "writeFailed" {
					_ = conn.Close()
				}
				return io.NopCloser(strings.NewReader("")), nil
			}}
			var nonce uint32
			_, err = sendSingleFile(t.Context(), conn, packets, aead, key[:], "session", addr, SendBatchOptions{}, 0, item, func() uint32 { nonce++; return nonce }, time.Second)
			wantUnconfirmed := scenario != "beforeStartAck" && scenario != "writeFailed"
			if err == nil || errors.Is(err, ErrDeliveryUnconfirmed) != wantUnconfirmed {
				t.Fatalf("want unconfirmed=%t, got %v", wantUnconfirmed, err)
			}
		})
	}
}
