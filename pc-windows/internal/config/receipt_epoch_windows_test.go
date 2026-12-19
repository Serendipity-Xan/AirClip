package config

import (
	"path/filepath"
	"testing"
)

func TestWindowsReceiptEpoch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	store, err := NewStore(path, "")
	if err != nil {
		t.Fatal(err)
	}
	start := store.Get()
	for i, token := range []string{start.Token, "synthetic-other-group", start.Token} {
		if _, err = store.Update(func(c *Config) { c.Token = token; c.ReceiptEpoch = 999 }); err != nil {
			t.Fatal(err)
		}
		store, err = NewStore(path, "")
		if err != nil {
			t.Fatal(err)
		}
		if store.Get().ReceiptEpoch != start.ReceiptEpoch+uint64(i) || store.Get().GroupGeneration != 0 {
			t.Fatal("receipt namespace lost on restart")
		}
	}
}
