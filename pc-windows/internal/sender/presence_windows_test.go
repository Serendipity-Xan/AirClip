package sender

import (
	"airclip/pc-windows/internal/config"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDev18ServerPresenceRequiresExplicitState(t *testing.T) {
	for _, tc := range []struct {
		body          string
		known, online bool
	}{
		{`{"ok":true,"devices":[{"device_id":"A","online":false}]}`, true, false},
		{`{"ok":true,"devices":[{"device_id":"A","online":true}]}`, true, true},
		{`{"ok":false,"devices":[{"device_id":"A","online":false}]}`, false, false},
		{`{"ok":true,"devices":[{"device_id":"A"}]}`, false, false},
		{`{"ok":true,"devices":[{"device_id":"A","online":null}]}`, false, false},
		{`{"ok":true,"devices":[{"device_id":"B","online":false}]}`, false, false},
		{`{"ok":true,"devices":[{"device_id":"A","online":false},{"device_id":"A","online":true}]}`, false, false},
		{`{"ok":true,"devices":[{"device_id":"A","online":false,"lan_cert_fp":"changed"}]}`, false, false},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.Path != "/api/v1/devices" || r.Header.Get("Authorization") != "Bearer synthetic" {
				t.Error("unexpected request")
			}
			fmt.Fprint(w, tc.body)
		}))
		client := New(func() config.Config {
			return config.Config{ServerURL: server.URL, Token: "synthetic", Routes: map[string]config.Route{"A": {Fingerprint: "pin"}}}
		})
		online, err := client.CheckPresence(t.Context(), "A")
		server.Close()
		if (err == nil) != tc.known || online != tc.online {
			t.Fatal(tc.body, online, err)
		}
	}
}
