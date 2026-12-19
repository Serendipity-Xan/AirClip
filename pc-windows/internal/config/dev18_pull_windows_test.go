package config

import (
	"path/filepath"
	"testing"
)

func TestDev18IndependentPullBinding(t *testing.T) {
	for _, change := range []string{"hide", "remove", "group", "self", "replace-pin", "edit-on-disk"} {
		t.Run(change, func(t *testing.T) {
			const a, b = "android-long-a-111111", "android-long-b-111111"
			path := filepath.Join(t.TempDir(), "synthetic.json")
			store, err := NewStore(path, "")
			if err != nil {
				t.Fatal(err)
			}
			update := func(fn func(*Config)) Config {
				c, e := store.Update(fn)
				if e != nil {
					t.Fatal(e)
				}
				return c
			}
			c := update(func(c *Config) { c.DefaultTargetID = b; c.Routes = map[string]Route{a: {Fingerprint: "pin-a"}} })
			if c.DefaultPullID != "" {
				t.Fatal("send default migrated")
			}
			update(func(c *Config) { c.SetPullSource(a, "pin-a") })
			store, err = NewStore(path, "")
			if err != nil {
				t.Fatal(err)
			}
			c = store.Get()
			if c.DefaultPullID != a || c.DefaultTargetID != b || c.PullFingerprint != "pin-a" {
				t.Fatal("lost independent preference")
			}
			c = update(func(c *Config) {
				switch change {
				case "hide":
					c.HiddenDeviceIDs = []string{a}
				case "remove":
					c.RemoveWindowsPeer(a)
				case "group":
					c.Token = "other-synthetic-group"
				case "self":
					c.DeviceID = "other-local-device"
				case "replace-pin":
					c.Routes[a] = Route{Fingerprint: "pin-b"}
				case "edit-on-disk":
					c.DefaultPullID = b
				}
			})
			if c.DefaultPullID != "" || c.PullFingerprint != "" || c.PullBinding != "" || c.WindowsConfirm != 0 {
				t.Fatal("retained obsolete source or requested send confirmation")
			}
			if change == "hide" {
				update(func(c *Config) { c.HiddenDeviceIDs = nil })
			}
			c, err = LoadFromPath(path, "")
			if err != nil || c.DefaultPullID != "" {
				t.Fatal("source resurrected", err)
			}
		})
	}
}
