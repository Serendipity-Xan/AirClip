package lan

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

// Only launched by WindowsReceiptInteropTest; never listen beyond loopback.
func TestAndroidReceiptPeer(t *testing.T) {
	if os.Getenv("AIRCLIP_JVM_RECEIPT_FIXTURE") != "1" {
		t.Skip("requires synthetic JVM harness")
	}
	cfg := config.DefaultConfig()
	cfg.DeviceID = "desk"
	cfg.Token = "synthetic-receipt-test"
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	sink := filepath.Join(root, "received")
	if err := os.MkdirAll(sink, 0700); err != nil {
		t.Fatal(err)
	}
	mux := newReceiptMux(t, func() config.Config { return cfg }, receiptFixture(sink), filepath.Join(root, "ledger"))
	if os.Getenv("AIRCLIP_BATCH_GAP") == "1" {
		serveBatchGap(t, mux)
		return
	}
	if os.Getenv("AIRCLIP_HANDOVER") == "1" {
		serveLANHandover(t, mux)
		return
	}
	if os.Getenv("AIRCLIP_CONTROL_TEST") == "1" {
		// Drive real receiver actions between control exchanges, not synthetic replies.
		s := &Server{getConfig: func() config.Config { return cfg }}
		if err := s.EnableLANReceipts(filepath.Join(root, "ledger")); err != nil {
			t.Fatal(err)
		}
		job := s.incomingLAN(protocol.TransferMeta{Mode: protocol.ModeLAN, BatchID: "b_" + strings.Repeat("6", 32), BatchTotal: 1, FromDeviceID: "phone", ToDeviceID: "desk"}, cfg)
		defer job.Finish(true)
		job.Control(transfer.Paused)
		var phase atomic.Int32
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/lan/control" {
				w.WriteHeader(404)
				return
			}
			s.handleLANControl(w, r)
			if phase.Load() == 0 && r.Header.Get("X-AirClip-Resume-Id") != "" && job.State() == transfer.Running {
				phase.Store(1)
			}
			if job.View().RemotePaused && phase.CompareAndSwap(1, 2) {
				transfer.Apply([]string{job.View().ID}, transfer.Running, true)
			}
		}))
		defer server.Close()
		fmt.Println(server.Listener.Addr().String(), CertFingerprintDER(server.Certificate().Raw))
		_, _ = io.Copy(io.Discard, os.Stdin)
		if phase.Load() != 2 || job.State() != transfer.Running {
			t.Fatal("incomplete control handshake")
		}
		return
	}
	var initial, resumed, inits, rotations atomic.Int64
	peer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/lan/receipt" && (r.ContentLength != 0 || r.Header.Get(protocol.HeaderFilename) != "") {
			t.Error("non-minimal query")
			w.WriteHeader(400)
			return
		}
		if r.URL.Path == "/api/v1/lan/push" && r.Header.Get(protocol.HeaderBatchIndex) == "6" {
			result := httptest.NewRecorder()
			mux.ServeHTTP(result, r)
			if result.Code != 200 {
				t.Error("publication failed", result.Code)
			}
			panic(http.ErrAbortHandler)
		}
		if strings.HasSuffix(r.URL.Path, "/init") {
			inits.Add(1)
		}
		if strings.HasSuffix(r.URL.Path, "/resume") {
			rotations.Add(1)
		}
		if r.Method == http.MethodPut {
			counter := &initial
			if rotations.Load() != 0 {
				counter = &resumed
			}
			r.Body = &countedChunk{r.Body, counter}
		}
		mux.ServeHTTP(w, r)
	}))
	defer peer.Close()
	fmt.Println(peer.Listener.Addr().String(), CertFingerprintDER(peer.Certificate().Raw))
	_, _ = io.Copy(io.Discard, os.Stdin)
	if os.Getenv("AIRCLIP_COUNT_CHUNKS") == "1" {
		lines := []string{}
		for _, n := range []int64{inits.Load(), rotations.Load(), initial.Load(), resumed.Load()} {
			lines = append(lines, strconv.FormatInt(n, 10))
		}
		if err := os.WriteFile(filepath.Join(root, "counts"), []byte(strings.Join(lines, " ")), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

type countedChunk struct {
	io.ReadCloser
	counter *atomic.Int64
}

func (c *countedChunk) Read(p []byte) (int, error) {
	n, e := c.ReadCloser.Read(p)
	c.counter.Add(int64(n))
	return n, e
}
