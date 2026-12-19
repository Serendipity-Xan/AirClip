package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/lan"
	"airclip/pc-windows/internal/phoneclip"
	"airclip/pc-windows/internal/protocol"
)

// Spawned by LivePullInteropTest. Both endpoints use synthetic content and
// process-local pairing. Only an ephemeral loopback address is accepted.
func TestWindowsLiveInterop(t *testing.T) {
	addr := os.Getenv("AIRCLIP_PULL_LOOPBACK")
	if !strings.HasPrefix(addr, "127.0.0.1:") {
		t.Skip("requires JVM live peer")
	}
	store, err := config.NewStore(filepath.Join(t.TempDir(), "settings.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := store.Update(func(c *config.Config) {
		c.Token = "synthetic-local-clipboard"
		c.DeviceID = "win"
		c.ServerURL = ""
		c.DefaultTargetID = "other"
	})
	if err != nil {
		t.Fatal(err)
	}
	peer := protocol.DeviceInfo{DeviceID: "phone", Platform: "android", LANCertFP: os.Getenv("AIRCLIP_PULL_FP"), LANAddrs: []string{addr}, LANOnly: true}
	var captures, checks atomic.Int32
	path := filepath.Join(t.TempDir(), "回传 + %.bin")
	if err := os.WriteFile(path, []byte{0, 9, 250, 10}, 0600); err != nil {
		t.Fatal(err)
	}
	p := windowsPull{store: store, read: func() (clipboard.Content, error) {
		captures.Add(1)
		return clipboard.Content{Kind: clipboard.ContentFiles, Files: []string{path}}, nil
	}}
	srv := httptest.NewTLSServer(lan.LiveClipboardHandler(store.Network, p.verifiedLAN(func() []protocol.DeviceInfo { return []protocol.DeviceInfo{peer} }, nil)))
	defer srv.Close()
	fmt.Println("LISTEN", strings.TrimPrefix(srv.URL, "https://"), lan.CertFingerprintDER(srv.Certificate().Raw))
	one := make([]byte, 1)
	if _, err := io.ReadFull(os.Stdin, one); err != nil || one[0] != 2 {
		t.Fatal("peer not ready")
	}
	var got bytes.Buffer
	result, err := phoneclip.PullLive(t.Context(), store.Network, cfg, peer, phoneclip.LiveOptions{BeforeRead: func() error { checks.Add(1); return nil }, Stage: func(name string, n int64, r io.Reader) error {
		if name != "合成 + %.bin" || n != 4 {
			return fmt.Errorf("bad Android metadata")
		}
		_, e := got.ReadFrom(r)
		return e
	}})
	if err != nil || result.Kind != "files" || !result.Valid(store.Network()) || !bytes.Equal(got.Bytes(), []byte{0, 42, 255, 10}) {
		t.Fatal("Android file read failed", err)
	}
	if checks.Load() != 3 {
		t.Fatal("missing pending or confirmation")
	}
	fmt.Println("READY")
	if _, err := io.ReadFull(os.Stdin, one); err != nil || one[0] != 1 {
		t.Error("missing JVM confirmation")
	}
	if captures.Load() != 1 {
		t.Error("unexpected read count")
	}
}
