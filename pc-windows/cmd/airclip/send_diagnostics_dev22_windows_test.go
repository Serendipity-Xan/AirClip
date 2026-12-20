package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/relay"
	"airclip/pc-windows/internal/sender"
)

// One explicit click, then a fault at an independent boundary. Reconnection
// alone must never consume the old click. A new click gets its own trace.
func TestDev22PublicFirstFailure(t *testing.T) {
	for _, tc := range []struct {
		name, stage, source, first string
		want                       error
		permits, pushes            int32
	}{
		{"pushDown", "preflight", "push", "unreachable", errSendServer, 0, 0},
		{"policy", "policy", "http_503", "failed", errSendSync, 0, 0},
		{"server", "online", "http_503", "unreachable", errSendServer, 0, 0},
		{"disconnected", "online", "after_roster", "unreachable", errSendServer, 0, 0},
		{"revoked", "online", "after_roster", "changed", errSendChanged, 0, 0},
		{"permit", "permit", "http_403", "permit_denied", sender.ErrOnlineUnavailable, 1, 0},
		{"init", "handshake", "http_503", "failed", nil, 1, 0},
		{"receipt", "upload", "relay", "unconfirmed", sender.ErrDeliveryUnconfirmed, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSendFixture(t, true)
			q := f.queue()
			var dropped, recovered atomic.Bool
			var clicks, permits, pushes atomic.Int32
			current := q.status
			q.status = func() relay.Status {
				s := current()
				s.Connected = !dropped.Load()
				s.LastError = "private-network-error"
				return s
			}
			q.prompt = func(q *windowsSends, _ *sendSelection) error {
				o := q.waiting()
				if o == nil || !o.CanWAN || o.CanStore || o.Unknown {
					t.Fatal("expected online-only prompt")
				}
				if clicks.Add(1) == 1 && tc.name == "pushDown" {
					dropped.Store(true)
				}
				return q.chooseRoute(o.ID, explicitWAN)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fault := ""
				if clicks.Load() != 0 && !recovered.Load() {
					fault = tc.name
				}
				switch r.URL.Path {
				case "/api/v1/routes":
					if fault == "policy" {
						http.Error(w, "private-server-message", 503)
						return
					}
					io.WriteString(w, `{"version":2,"routes":{},"policies":{}}`)
				case "/api/v1/devices":
					switch fault {
					case "server":
						http.Error(w, "private-server-message", 503)
						return
					case "disconnected":
						dropped.Store(true)
					case "revoked":
						if _, err := f.store.Update(func(c *config.Config) { c.HiddenDeviceIDs = []string{"phone"} }); err != nil {
							t.Error(err)
						}
					}
					io.WriteString(w, `{"ok":true,"devices":[{"device_id":"phone","online":true}]}`)
				case "/api/v1/relay/authorize":
					n := permits.Add(1)
					if n > clicks.Load() || r.Header.Get("X-AirClip-Storage") != "online" {
						t.Error("unexpected permit")
					}
					if fault == "permit" {
						http.Error(w, "private-denial", 403)
						return
					}
					fmt.Fprintf(w, `{"ok":true,"online_only":true,"permit":"%064x"}`, n)
				case "/api/v1/relay/control":
				case "/api/v2/relay/init":
					if fault == "init" {
						http.Error(w, "private-init-error", 503)
						return
					}
					io.WriteString(w, `{"ok":true,"mode":"legacy"}`)
				case "/api/v1/relay/push":
					pushes.Add(1)
					b, err := io.ReadAll(r.Body)
					if err != nil || string(b) != "sample" || r.Header.Get("X-AirClip-Permit") != fmt.Sprintf("%064x", permits.Load()) {
						t.Error("unexpected body or permit")
					}
					if fault == "receipt" {
						io.WriteString(w, `{`)
						return
					}
					io.WriteString(w, `{"ok":true,"mode":"stream","bytes":6,"delivered":true}`)
				default:
					t.Error("unexpected request")
				}
			}))
			defer srv.Close()
			c, err := f.store.Update(func(c *config.Config) { c.ServerURL = srv.URL })
			if err != nil {
				t.Fatal(err)
			}
			content := clipboard.Content{Kind: clipboard.ContentFiles, Files: sampleSelection(t)}
			var out bytes.Buffer
			original := log.Writer()
			defer log.SetOutput(original)
			log.SetOutput(&out)
			_, err = q.send(t.Context(), c, "phone", content, time.Time{})
			log.SetOutput(original)
			if err == nil || tc.want != nil && !errors.Is(err, tc.want) || clicks.Load() != 1 || permits.Load() != tc.permits || pushes.Load() != tc.pushes {
				t.Fatalf("first result=%s clicks=%d permits=%d pushes=%d", sendFault(err), clicks.Load(), permits.Load(), pushes.Load())
			}
			for _, secret := range []string{"private-", srv.URL, c.Token, "sample.bin", "phone", fmt.Sprintf("%064x", 1)} {
				if strings.Contains(out.String(), secret) {
					t.Fatal("diagnostics leaked a private value")
				}
			}
			want := fmt.Sprintf("first=%s/%s permit_started=%t body_started=%t", tc.stage, tc.first, tc.permits > 0, tc.pushes > 0)
			if !strings.Contains(out.String(), "stage="+tc.stage+" source="+tc.source+" ") || !strings.Contains(out.String(), want) {
				t.Fatalf("missing diagnostic %s: %s", want, out.String())
			}
			t.Logf("%s source=%s permits=%d pushes=%d", want, tc.source, permits.Load(), pushes.Load())
			if tc.name == "revoked" || tc.name == "receipt" {
				return // No further submission with revoked authority or uncertain delivery.
			}
			recovered.Store(true)
			dropped.Store(false)
			res, err := q.send(t.Context(), c, "phone", content, time.Time{})
			if err != nil || res.Count != 1 || clicks.Load() != 2 || permits.Load() != tc.permits+1 || pushes.Load() != 1 {
				t.Fatal("freshly confirmed recovery did not deliver exactly once")
			}
		})
	}
}

func TestDev22PublicTLSError(t *testing.T) {
	f := newSendFixture(t, true)
	q := f.queue()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("TLS failure reached HTTP") }))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	defer srv.Close()
	c, err := f.store.Update(func(c *config.Config) { c.ServerURL = srv.URL })
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	original := log.Writer()
	defer log.SetOutput(original)
	log.SetOutput(&out)
	ctx, cancel := context.WithTimeout(t.Context(), sendQueryBudget)
	defer cancel()
	_, err = q.publicState(ctx, &sendSelection{auth: c, peer: "phone", trace: newSendTrace("phone")}, explicitWAN)
	log.SetOutput(original)
	if !errors.Is(err, errSendServer) || !strings.Contains(out.String(), "stage=policy source=tls_handshake ") || strings.Contains(out.String(), srv.URL) {
		t.Fatalf("misclassified TLS failure: %s", sendFault(err))
	}
}
