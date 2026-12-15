package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/sender"
)

type testInbox chan string

func (i testInbox) Ingest(meta protocol.TransferMeta, r io.Reader) (int64, error) {
	b, err := io.ReadAll(r)
	i <- meta.ToDeviceID + "/" + meta.SyncSource + "/" + string(b)
	return int64(len(b)), err
}

func TestLANDiscoveryToDelivery(t *testing.T) {
	var requests atomic.Int32
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(500) }))
	defer relay.Close()
	dir := t.TempDir()
	cert, err := lan.LoadOrCreateCert(dir)
	if err != nil {
		t.Fatal(err)
	}
	phone := config.DefaultConfig()
	phone.DeviceID = "phone-new"
	phone.DeviceName = "Same model"
	getPhone := func() config.Config { return phone }
	inbox := make(testInbox, 3)
	srv, err := lan.StartServer(0, cert, getPhone, inbox)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close(context.Background())
	udp, err := lan.StartDiscoveryResponder("127.0.0.1:0", getPhone, srv.Port, cert.Fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	defer udp.Close()
	cfg := config.DefaultConfig()
	cfg.Token = phone.Token
	cfg.ServerURL = relay.URL
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	local := lan.DiscoverPeers(ctx, cfg.Token, udp.Addr().(*net.UDPAddr).Port, 350*time.Millisecond)
	history := []protocol.DeviceInfo{{DeviceID: "phone-old", Name: phone.DeviceName}, {DeviceID: phone.DeviceID, Name: phone.DeviceName, LANCertFP: strings.Repeat("0", 64)}}
	path := filepath.Join(dir, "sample.txt")
	if err := os.WriteFile(path, []byte("sample"), 0600); err != nil {
		t.Fatal(err)
	}
	s := sender.New(func() config.Config { return cfg })
	for _, action := range []string{"drop", "clipboard", "sendto"} {
		records := history
		preferred := ""
		if action == "drop" {
			preferred = phone.DeviceID
		}
		if action == "sendto" {
			records = nil
			cfg.SendLANOnly = true
		}
		target, ok := chooseTarget(cfg, records, local, preferred)
		if !ok || target.DeviceID != phone.DeviceID || !target.LANOnly {
			t.Fatalf("%s selected wrong device", action)
		}
		var res sender.PushResult
		want := "phone-new/share/sample"
		if action == "clipboard" {
			res, err = s.SendText(ctx, target, "text", protocol.SyncSourceClipboard)
			want = "phone-new/clipboard/text"
		} else {
			res, err = s.SendFiles(ctx, target, []string{path}, protocol.SyncSourceShare)
		}
		if err != nil || res.Mode != protocol.ModeLAN {
			t.Fatalf("%s: %v %s", action, err, res.Mode)
		}
		select {
		case got := <-inbox:
			if got != want {
				t.Fatal(got)
			}
		case <-ctx.Done():
			t.Fatal("missing delivery")
		}
	}
	if requests.Load() != 0 {
		t.Fatalf("unexpected relay requests: %d", requests.Load())
	}
}
