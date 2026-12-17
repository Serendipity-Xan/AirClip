package main

import (
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"airclip/pc-windows/internal/config"
)

func TestMacNetworkMigration(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "config.json")
	c := config.DefaultConfig()
	c.ServerURL = "http://127.0.0.1:1/old"
	c.SendLANOnly = false
	// Existing configs without a migration marker must not connect on upgrade.
	boot := func() {
		t.Helper()
		init, _ := json.Marshal(command{Op: "init", Dir: filepath.Join(home, "inbox")})
		if err := run(home, strings.NewReader(string(init)+"\n"), &bridge{out: json.NewEncoder(io.Discard)}); err != nil {
			t.Fatal(err)
		}
		var err error
		c, err = config.LoadFromPath(path, "")
		if err != nil {
			t.Fatal(err)
		}
	}
	legacy := c
	boot()
	if c.ServerURL != "" || !c.SendLANOnly || !c.MacNetworkInitialized || c.RelayMaxThreads != 6 {
		t.Fatal("unsafe fresh install")
	}
	if err := config.SaveToPath(path, legacy); err != nil {
		t.Fatal(err)
	}
	boot()
	if c.ServerURL != "" || !c.SendLANOnly {
		t.Fatal("unsafe upgrade")
	}
	const endpoint = "http://127.0.0.1:1/new"
	c.ServerURL, c.SendLANOnly, c.Disconnect = endpoint, false, true
	if err := config.SaveToPath(path, c); err != nil {
		t.Fatal(err)
	}
	boot()
	if c.ServerURL != endpoint || c.SendLANOnly || !c.Disconnect {
		t.Fatal("saved connection settings lost on restart")
	}
}
