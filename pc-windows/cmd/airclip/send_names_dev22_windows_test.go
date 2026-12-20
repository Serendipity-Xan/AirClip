package main

import (
	"path/filepath"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/relay"
)

func TestDev22DuplicateSuffix(t *testing.T) {
	peers := []protocol.DeviceInfo{
		{DeviceID: "phone-a-012345", Name: "小米 15", Platform: "android"},
		{DeviceID: "phone-b-012345", Name: "小米 15", Platform: "android"},
	}
	for i, want := range []string{"…a-0123", "…b-0123"} {
		if got := confirmationHint(peers[i], peers, nil); got != want {
			t.Fatalf("ambiguous confirmation hint %q, want %q", got, want)
		}
	}
	if got := confirmationHint(peers[0], peers, map[string]string{peers[1].DeviceID: "工作手机"}); got != peers[0].Hint() {
		t.Fatal("unnecessary offset after rename")
	}
}

func TestDev22SendNames(t *testing.T) {
	const a, b = "phone-a-012345", "phone-b-678901"
	f := newSendFixture(t, true)
	q := f.queue()
	path := filepath.Join(t.TempDir(), "order.json")
	remote := []protocol.DeviceInfo{
		{DeviceID: a, Name: "小米 15", Platform: "android", Online: true},
		{DeviceID: b, Name: "小米 15", Platform: "android", Online: true},
	}
	q.status = func() relay.Status { return relay.Status{Connected: true, Devices: remote} }
	for _, tc := range []struct{ alias, want string }{{"", "小米 15"}, {"旧备注", "旧备注"}, {"新备注", "新备注"}, {"", "工作手机"}} {
		c, err := f.store.Update(func(c *config.Config) {
			c.DefaultTargetID = b
			c.Routes = map[string]config.Route{a: {Mask: config.Relay, Name: "Xiaomi 24129PN74C"}, b: {Mask: config.Relay}}
			c.Aliases = map[string]string{a: tc.alias}
		})
		if err != nil {
			t.Fatal(err)
		}
		q.book = openPeerBook(path, c)
		q.pick = func(_ string, rows []pickerRow, _ bool) (string, bool) {
			p := newPickerSnapshot(rows, true)
			if len(p.rows) != 2 || p.rows[0].ID != a || p.rows[0].name != tc.want || p.rows[1].name != "小米 15" {
				t.Fatal("picker name or order differs from roster")
			}
			if tc.want == "小米 15" && (p.rows[0].hint != "012345" || p.rows[1].hint != "678901") {
				t.Fatal("duplicate names need distinct short IDs")
			}
			return p.result(0, false)
		}
		id, err := q.selectPeer(t.Context(), c, true)
		if err != nil || id != a || f.store.Network().DefaultTargetID != b {
			t.Fatal("picker should keep the full identity and original default")
		}
		w := &sendSelection{auth: c, peer: id}
		peer, _ := q.probe(t.Context(), w)
		q.pending = w
		q.publish(w, peer, false)
		q.pending = nil
		v := channelModel(w.offer)
		if peer.DeviceID != a || v.peer != tc.want || v.hint != "…012345" {
			t.Fatal("confirmation must use the same display name and short ID")
		}
		remote[0].Name = "工作手机" // next registration under the same identity
	}
}
