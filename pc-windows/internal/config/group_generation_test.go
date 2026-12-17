package config

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestGroupGenerationTracksCommittedTokenChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	store, err := NewStore(path, "")
	if err != nil {
		t.Fatal(err)
	}
	original := store.Get()
	observed := 0
	store.OnChange(func(c Config) {
		observed++
		if !store.GroupLock.TryRLock() {
			t.Fatal("listener called under group lock")
		}
		defer store.GroupLock.RUnlock()
		if c.GroupGeneration != store.Get().GroupGeneration {
			t.Fatal("listener saw stale generation")
		}
	})
	// Concurrent snapshots depend on the store owning this field. Never trust
	// it from a caller that replaces the config wholesale.
	same, err := store.Update(func(c *Config) { c.GroupGeneration = 99; c.Token = " " + original.Token + " " })
	if err != nil || same.GroupGeneration != original.GroupGeneration {
		t.Fatal("unchanged group invalidated")
	}
	if err := os.Mkdir(path+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	failed, err := store.Update(func(c *Config) { c.Token = GenerateToken() })
	if err == nil || failed.GroupGeneration != original.GroupGeneration || store.Get().Token != original.Token || observed != 1 {
		t.Fatal("failed commit changed group state")
	}
	if err := os.Remove(path + ".tmp"); err != nil {
		t.Fatal(err)
	}
	for i, token := range []string{GenerateToken(), original.Token} {
		next, err := store.Update(func(c *Config) { c.Token = token })
		if err != nil || next.GroupGeneration != original.GroupGeneration+uint64(i+1) || observed != i+2 {
			t.Fatal("committed group change lost")
		}
	}
	data, err := os.ReadFile(path)
	if err != nil || bytes.Contains(bytes.ToLower(data), []byte("generation")) {
		t.Fatal("process-local generation written to disk")
	}
}
