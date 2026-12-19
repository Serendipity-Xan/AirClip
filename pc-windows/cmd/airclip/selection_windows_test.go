package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/relay"
)

func TestSendTargetBook(t *testing.T) {
	f := newSendFixture(t, false)
	c, err := f.store.Update(func(c *config.Config) { c.DefaultTargetID = ""; c.Routes = nil })
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "book.json")
	q := f.queue()
	q.book = openPeerBook(path, c)
	peers := []protocol.DeviceInfo{{DeviceID: "phone-abcdef", Name: "Same", Online: true}}
	q.status = func() relay.Status { return relay.Status{Connected: true, Devices: peers} }
	selectID := func(want string, force bool) {
		t.Helper()
		got, err := q.selectPeer(t.Context(), f.store.Network(), force)
		if err != nil || got != want {
			t.Fatalf("got %q %v, want %q", got, err, want)
		}
	}
	selectID("phone-abcdef", false)
	if f.store.Get().DefaultTargetID != "" {
		t.Fatal("auto-pinned only peer")
	}
	peers = []protocol.DeviceInfo{{DeviceID: "a-abcdef", Name: "Same", Online: true}}
	q.pick = func(_ string, rows []pickerRow, _ bool) (string, bool) {
		if len(rows) != 2 || rows[0].Number != 1 || rows[0].Online || !rows[1].Online || rows[1].Number != 2 || rows[0].Label == rows[1].Label {
			t.Fatal(rows)
		}
		return rows[0].ID, false
	}
	selectID("phone-abcdef", false)
	q.book = openPeerBook(path, c)
	selectID("phone-abcdef", false)
	if f.store.Get().DefaultTargetID != "" {
		t.Fatal("one-off became default")
	}
	q.pick = func(_ string, r []pickerRow, _ bool) (string, bool) { return r[0].ID, true }
	selectID("phone-abcdef", false)
	q.pick = func(_ string, r []pickerRow, _ bool) (string, bool) { return r[1].ID, false }
	selectID("a-abcdef", false) // offline default, explicitly choose the other row
	selectID("a-abcdef", true)
	selectID("a-abcdef", false)
	if f.store.Network().DefaultTargetID != "phone-abcdef" {
		t.Fatal("temporary selection changed default")
	}
	f.store.OnChange(q.book.changed)
	if err := setDesktopPreference(f.store, command{Action: "hide", ID: "phone-abcdef", Flag: true}); err != nil {
		t.Fatal(err)
	}
	q.book = openPeerBook(path, f.store.Network())
	q.pick = func(_ string, r []pickerRow, _ bool) (string, bool) { return "", false }
	if _, err := q.selectPeer(t.Context(), f.store.Network(), false); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	q.pick = func(_ string, r []pickerRow, _ bool) (string, bool) {
		if len(r) != 1 || r[0].Number != 2 {
			t.Fatal(r)
		}
		return r[0].ID, false
	}
	selectID("a-abcdef", false)
	q.pick = nil
	q.book = openPeerBook(path, f.store.Network())
	selectID("a-abcdef", false)
}
func TestSendTargetRevokedInPicker(t *testing.T) {
	f := newSendFixture(t, false)
	q := f.queue()
	q.pick = func(_ string, r []pickerRow, _ bool) (string, bool) {
		switchPullGroup(t, f.store, true)
		return r[0].ID, true
	}
	if _, err := q.selectPeer(t.Context(), f.store.Network(), true); !errors.Is(err, errSendChanged) {
		t.Fatal(err)
	}
	if f.store.Network().DefaultTargetID != "other" {
		t.Fatal("stale picker overwrote preference")
	}
}
func TestSendOnlineWaitWithoutConsent(t *testing.T) {
	f := newSendFixture(t, true)
	q := f.queue()
	_, err := f.store.Update(func(c *config.Config) { c.Routes["phone"] = config.Route{Mask: config.Direct | config.Relay} })
	if err != nil {
		t.Fatal(err)
	}
	done := beginSend(t, q, nil, 500*time.Millisecond)
	key := offerForTest(t, q, "")
	if o := q.waiting(); o == nil || o.Seconds != 0 || o.CanStore || !o.CanWAN {
		t.Fatal(o)
	}
	if q.decide(key, true) == nil || q.decide(key, false) != nil {
		t.Fatal("wrong choice accepted")
	}
	awaitOutcome(t, done, context.Canceled)
	if f.offers.Load()+f.auth.Load()+f.pushes.Load() != 0 {
		t.Fatal("public route attempted before approval")
	}
}
