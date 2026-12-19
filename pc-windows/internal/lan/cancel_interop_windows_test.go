package lan

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/transfer"
)

// Only Java/Kotlin exercises this separate test program against loopback.
func TestPersistencePeer(t *testing.T) {
	if os.Getenv("AIRCLIP_CANCEL_RECEIVER") != "1" {
		t.Skip("requires isolated JVM fixture")
	}
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{DeviceID: "desk", Token: "synthetic-receipt-test"}
	sink := filepath.Join(root, "received")
	if err := os.MkdirAll(sink, 0700); err != nil {
		t.Fatal(err)
	}
	view := os.Getenv("AIRCLIP_VIEW_RECEIVER") == "1"
	if view {
		cfg.Routes = map[string]config.Route{"phone": {Mask: config.Local}}
	}
	s, mux := newReceiptServerMux(t, func() config.Config { return cfg }, receiptFixture(sink), filepath.Join(root, "ledger"))
	server := httptest.NewTLSServer(mux)
	defer server.Close()
	fmt.Println(server.Listener.Addr().String(), CertFingerprintDER(server.Certificate().Raw))
	if view {
		if err := json.NewEncoder(os.Stdout).Encode(s.ReceiveSummaries()); err != nil {
			t.Fatal(err)
		}
	}
	input := bufio.NewReader(io.LimitReader(os.Stdin, 256))
	line, err := input.ReadString('\n')
	if err == io.EOF {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	key := strings.TrimSpace(line)
	found := false
	for _, row := range transfer.Snapshot() {
		if !row.Sending && row.ID == key && strings.HasPrefix(key, "gap:") {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("missing receive gap")
	}
	if err := transfer.Apply([]string{key}, transfer.Cancelled, true); err != nil {
		t.Fatal(err)
	}
	fmt.Println("cancel persisted")
	_, _ = io.Copy(io.Discard, os.Stdin)
}
