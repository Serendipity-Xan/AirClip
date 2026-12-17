package main

import (
	"context"
	"encoding/base64"
	"html"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/qr"
)

func TestWindowsWebPairEffectiveAddress(t *testing.T) {
	store, err := config.NewStore(filepath.Join(t.TempDir(), "config.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	const lan = "127.0.0.1:18443"
	const server = "http://127.0.0.1:18080/synthetic"
	web := newWebPair(store, func() []string { return []string{lan} }, "test-fp")
	defer web.Close(context.Background())
	link, err := web.PairURL()
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(link)
	if err != nil || u.Hostname() != "127.0.0.1" || strings.Contains(link, store.Get().Token) {
		t.Fatal("expected a private loopback link")
	}
	client := &http.Client{Transport: &http.Transport{}, Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	get := func(link string, status int) string {
		t.Helper()
		r, err := client.Get(link)
		if err != nil {
			t.Fatal("loopback request failed")
		}
		defer r.Body.Close()
		data, err := io.ReadAll(r.Body)
		if err != nil || r.StatusCode != status || (status == 200 && r.Header.Get("Cache-Control") != "no-store") {
			t.Fatalf("unexpected response %d", r.StatusCode)
		}
		return html.UnescapeString(string(data))
	}
	if strings.Contains(get(u.Scheme+"://"+u.Host+u.Path, 403), store.Get().Token) {
		t.Fatal("unauthorized response included token")
	}
	get(strings.Replace(link, "/pair?", "/config?", 1), http.StatusForbidden)
	if again, err := web.PairURL(); err != nil || again != link {
		t.Fatal("did not reuse loopback listener")
	}
	for _, disconnect := range []bool{false, true, false} {
		if _, err := store.Update(func(c *config.Config) { c.ServerURL, c.Disconnect = server, disconnect }); err != nil {
			t.Fatal(err)
		}
		body := get(link, 200)
		if strings.Contains(body, u.Query().Get("k")) {
			t.Error("page unnecessarily echoed the private access key")
		}
		uri := qr.BuildPairURI(store.Network(), lan, "test-fp")
		png, err := qr.EncodePNG(uri, 300)
		if err != nil || !strings.Contains(body, uri) || !strings.Contains(body, base64.StdEncoding.EncodeToString(png)) || (disconnect && strings.Contains(body, server)) {
			t.Errorf("page, link or QR ignored effective address, disconnect=%v", disconnect)
		}
		if web.uri() != uri {
			t.Fatal("web and desktop pairing addresses diverged")
		}
		if store.Get().ServerURL != server {
			t.Fatal("pairing changed saved server")
		}
	}
	if err := web.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := web.PairURL(); err != http.ErrServerClosed {
		t.Fatal("pairing restarted after shutdown")
	}
}
