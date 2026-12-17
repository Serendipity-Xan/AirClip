package config

import (
	"path/filepath"
	"testing"
)

func TestAdmissionDoesNotCrossGroups(t *testing.T) {
	s, err := NewStore(filepath.Join(t.TempDir(), "settings.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	c := s.Get()
	id := GenerateToken()
	if !c.Accept("peer", id, 2, Local) {
		t.Fatal("first admission")
	}
	token := c.Token
	c, err = s.Update(func(next *Config) { next.SetRoute("peer", Relay, "") })
	if err != nil || !c.Accept("peer", id, 2, Local) {
		t.Fatal("current batch lost admission")
	}
	for _, v := range []string{GenerateToken(), token} {
		c, err = s.Update(func(next *Config) { next.Token = v })
		if err != nil || c.Accept("peer", id, 2, Local) {
			t.Fatalf("old admission reused after import: %v", err)
		}
	}
}
