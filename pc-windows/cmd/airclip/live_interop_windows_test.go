package main

import (
	"airclip/pc-windows/internal/relay"
	"bytes"
	"fmt"
	"io"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
	var hints []string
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
	result, err := phoneclip.PullLive(t.Context(), store.Network, cfg, peer, phoneclip.LiveOptions{ProgressState: func(state string) {
		if state != "sent" {
			hints = append(hints, state)
		}
	}, BeforeRead: func() error { checks.Add(1); return nil }, Stage: func(name string, n int64, r io.Reader) error {
		if name != "合成 + %.bin" || n != 4 {
			return fmt.Errorf("bad Android metadata")
		}
		_, e := got.ReadFrom(r)
		return e
	}})
	if err != nil || result.Kind != "files" || !result.Valid(store.Network()) || !bytes.Equal(got.Bytes(), []byte{0, 42, 255, 10}) {
		t.Fatal("Android file read failed", err)
	}
	if checks.Load() != 3 || strings.Join(hints, ",") != "confirm" {
		t.Fatal("missing pending or confirmation", hints)
	}
	fmt.Println("READY")
	if _, err := io.ReadFull(os.Stdin, one); err != nil || one[0] != 1 {
		t.Error("missing JVM confirmation")
	}
	if captures.Load() != 1 {
		t.Error("unexpected read count")
	}
}

// Exercise the desktop click and permit against a real relay with a
// missing push row, including the original Dev20 1 KiB reproduction.
func TestWindowsLiveInteropSend(t *testing.T) {
	endpoint, err := netip.ParseAddrPort(os.Getenv("AIRCLIP_CONSENT_TEST"))
	if err != nil || !endpoint.Addr().IsLoopback() || endpoint.Port() == 0 {
		t.Skip("requires loopback JVM peer")
	}
	on := os.Getenv("AIRCLIP_CASE_ONLINE") == "true"
	target := "receiver"
	if !on {
		target = "offline"
	}
	f := newSendFixture(t, on)
	f.target.DeviceID = target
	c, err := f.store.Update(func(c *config.Config) {
		c.Token = os.Getenv("AIRCLIP_CONSENT_GROUP")
		c.ServerURL = "http://" + endpoint.String()
		c.DeviceID = "pc"
	})
	if err != nil || c.Token == "" {
		t.Fatal("invalid fixture")
	}
	c, err = f.store.Update(func(c *config.Config) { c.Routes = map[string]config.Route{target: {Mask: config.Relay}} })
	if err != nil || c.Allowed(target) != config.Relay {
		t.Fatal("expected relay only")
	}
	q, notices := testNotices(t, f)
	old := q.status
	var clicked atomic.Bool
	q.status = func() relay.Status {
		st := old()
		if clicked.Load() {
			st.Devices = nil
		}
		return st
	}
	q.prompt = func(q *windowsSends, w *sendSelection) error {
		o := q.waiting()
		if o == nil || o.Unknown || o.Online != on || clicked.Swap(true) {
			t.Fatal("unexpected offer")
		}
		v := channelModel(*o)
		d := channelDialog{q: q, w: w, view: v, pressedID: v.id, pressedButton: channelConfirm, confirm: channelConfirm, cancel: channelCancel}
		if !d.release(channelConfirm) {
			t.Fatal("confirmation failed")
		}
		return nil
	}
	content := clipboard.Content{Kind: clipboard.ContentText, Text: "synthetic text"}
	if os.Getenv("AIRCLIP_CASE_KIND") == "file" {
		path := filepath.Join(t.TempDir(), "synthetic.bin")
		if err := os.WriteFile(path, bytes.Repeat([]byte("test"), 256), 0600); err != nil {
			t.Fatal(err)
		}
		content = clipboard.Content{Kind: clipboard.ContentFiles, Files: []string{path}}
	}
	result, err := q.send(t.Context(), c, target, content, time.Time{})
	drainNotices(q.notices)
	if err != nil || result.Count != 1 || !clicked.Load() || len(*notices) == 0 {
		t.Fatal("unexpected send outcome", err)
	}
	if on && result.Mode != protocol.ModeStream || !on && result.Mode != protocol.ModeOffline {
		t.Fatal("wrong mode")
	}
}

// JVM drives both versions of the actual relay, with no OS clipboard access.
func TestWindowsLiveInteropRelay(t *testing.T) {
	endpoint, err := netip.ParseAddrPort(os.Getenv("AIRCLIP_CONSENT_TEST"))
	if err != nil || !endpoint.Addr().IsLoopback() || endpoint.Port() == 0 {
		t.Skip("requires loopback JVM peer")
	}
	c := config.Config{DeviceID: "pc", Token: os.Getenv("AIRCLIP_CONSENT_GROUP"), ServerURL: "http://" + endpoint.String(), Routes: map[string]config.Route{"receiver": {Mask: config.Relay}}}
	if c.Token == "" {
		t.Fatal("missing synthetic group")
	}
	p := protocol.DeviceInfo{DeviceID: "receiver", Platform: "android", Online: true}
	var hints []string
	result, err := phoneclip.PullLive(t.Context(), func() config.Config { return c }, c, p, phoneclip.LiveOptions{RelayOnly: true, ProgressState: func(state string) {
		if state != "sent" {
			hints = append(hints, state)
		}
	}})
	want := ""
	if os.Getenv("AIRCLIP_CONSENT_EXTENDED") == "true" {
		want = "locked,open,confirm"
		if os.Getenv("AIRCLIP_CONSENT_COMPAT") == "1" {
			want = "pending" // Dev21 relay drops optional hints.
		}
	}
	if err != nil || !result.Valid(c) || result.Via != config.Relay || string(result.Body) != "synthetic live reply" || strings.Join(hints, ",") != want {
		t.Fatal("invalid relay round", err, hints)
	}
}
