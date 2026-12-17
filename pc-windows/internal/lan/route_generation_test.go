package lan

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"airclip/pc-windows/internal/config"
)

func TestPeerRouteRejectsStaleAuthentication(t *testing.T) {
	for _, mode := range []string{"group", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			s, err := config.NewStore(filepath.Join(t.TempDir(), "config.json"), "")
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := s.Update(func(c *config.Config) { c.DeviceID = "pc" })
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "group" {
				for _, token := range []string{"other", cfg.Token} {
					if _, err := s.Update(func(c *config.Config) { c.Token = token }); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				cancel()
			}
			// authenticate returned the snapshot from before the request body was read.
			srv := Server{getConfig: func() config.Config { return cfg }, store: s}
			s.OnChange(func(config.Config) { t.Error("stale request wrote settings") })
			body := `{"device":"phone","target":"pc","policy":{"mask":4,"source":"phone","b":1}}`
			req := httptest.NewRequest(http.MethodPost, PeerRoutePath, strings.NewReader(body)).WithContext(ctx)
			req.Header.Set("Authorization", "Bearer "+cfg.Token)
			w := httptest.NewRecorder()
			srv.handlePeerRoute(w, req)
			if w.Code == http.StatusOK || len(s.Get().Routes) != 0 || strings.Contains(w.Body.String(), `"policy"`) {
				t.Fatal(w.Code, w.Body, s.Get().Routes)
			}
		})
	}
}

func TestPeerRouteFirstExchangeAndListenerGroupChange(t *testing.T) {
	s, err := config.NewStore(filepath.Join(t.TempDir(), "config.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := s.Update(func(c *config.Config) { c.DeviceID, c.SendLANOnly = "pc", true })
	if err != nil {
		t.Fatal(err)
	}
	srv := Server{getConfig: s.Get, store: s}
	request := func(id string) *httptest.ResponseRecorder {
		body := `{"device":"` + id + `","target":"pc"}`
		req := httptest.NewRequest(http.MethodPost, PeerRoutePath, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+cfg.Token)
		w := httptest.NewRecorder()
		srv.handlePeerRoute(w, req)
		return w
	}
	if w := request("phone"); w.Code != http.StatusOK || s.Get().Routes["phone"].Mask != config.Local {
		t.Fatal("first Android sync without policy", w.Code, w.Body)
	}
	s.OnChange(func(c config.Config) {
		if c.Token == cfg.Token {
			_, err := s.Update(func(v *config.Config) {
				v.Token = "other"
				v.Routes = map[string]config.Route{"second": {Mask: config.Relay}}
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	})
	if w := request("second"); w.Code == http.StatusOK || strings.Contains(w.Body.String(), `"policy"`) {
		t.Fatal("reply outlived authenticated group", w.Code, w.Body)
	}
}
