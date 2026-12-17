package sender

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOpenSelectedFileRechecksIdentity(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "item")
	if err := os.WriteFile(name, []byte("one"), 0600); err != nil {
		t.Fatal(err)
	}
	expected, err := relaySourceInfo(name)
	if err != nil {
		t.Fatal(err)
	}
	f, err := openSelectedFile(name, expected)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err = os.Rename(name, name+".old"); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(name, []byte("two"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Chtimes(name, expected.ModTime(), expected.ModTime()); err != nil {
		t.Fatal(err)
	}
	if f, err = openSelectedFile(name, expected); err == nil {
		f.Close()
		t.Fatal("replacement accepted")
	}
}
