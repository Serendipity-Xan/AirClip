package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The helper deliberately exits without running defers. It models a process
// interrupted while staging, and immediately after publishing a hard link.
func TestPullFileSubprocessHelper(t *testing.T) {
	inbox := os.Getenv("AIRCLIP_PULL_HELPER_INBOX")
	mode := os.Getenv("AIRCLIP_PULL_HELPER_MODE")
	if inbox == "" || mode == "" {
		return
	}
	private := filepath.Join(filepath.Dir(inbox), "private")
	f := pullFile{dir: inbox, private: private}
	switch mode {
	case "interrupted-write":
		_ = f.stage("sample.bin", 10, io.MultiReader(strings.NewReader("partial"), failReader{}))
	case "after-link":
		if err := f.stage("sample.bin", 7, strings.NewReader("payload")); err != nil {
			os.Exit(2)
		}
		if _, err := f.publish(context.Background(), inbox); err != nil {
			os.Exit(3)
		}
	default:
		os.Exit(4)
	}
	os.Exit(0)
}

type failReader struct{}

func (failReader) Read([]byte) (int, error) { return 0, errors.New("synthetic interruption") }

func runPullFileHelper(t *testing.T, inbox, mode string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestPullFileSubprocessHelper$")
	cmd.Env = append(os.Environ(), "AIRCLIP_PULL_HELPER_INBOX="+inbox, "AIRCLIP_PULL_HELPER_MODE="+mode)
	if err := cmd.Run(); err != nil {
		t.Fatalf("helper %s: %v", mode, err)
	}
}

func partFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".airclip-pull-") && strings.HasSuffix(entry.Name(), ".part") {
			got = append(got, entry.Name())
		}
	}
	return got
}

func TestPullFileInterruptedSubprocessLeavesNoPublishedFile(t *testing.T) {
	inbox := t.TempDir()
	runPullFileHelper(t, inbox, "interrupted-write")
	if _, err := os.Stat(filepath.Join(inbox, "sample.bin")); !os.IsNotExist(err) {
		t.Fatalf("interrupted write published a file: %v", err)
	}
	parts := partFiles(t, inbox)
	if len(parts) != 1 {
		t.Fatalf("parts=%v, want exactly one owned-looking residue for inspection", parts)
	}
	data, err := os.ReadFile(filepath.Join(inbox, parts[0]))
	if err != nil || string(data) != "partial" {
		t.Fatalf("unexpected interrupted residue: %q, %v", data, err)
	}
}

func TestPullFileAfterLinkSubprocessKeepsFinalAndDigest(t *testing.T) {
	inbox := t.TempDir()
	runPullFileHelper(t, inbox, "after-link")
	data, err := os.ReadFile(filepath.Join(inbox, "sample.bin"))
	want := []byte("payload")
	if err != nil || !bytes.Equal(data, want) || sha256.Sum256(data) != sha256.Sum256(want) {
		t.Fatalf("final=%q err=%v sha256=%x", data, err, sha256.Sum256(data))
	}
	if parts := partFiles(t, inbox); len(parts) != 1 {
		t.Fatalf("parts=%v, want one staging file before cleanup", parts)
	}
}

func TestPullFileNormalCleanupDigestAndCollision(t *testing.T) {
	inbox, private := t.TempDir(), t.TempDir()
	want := []byte("synthetic payload")
	for i := 0; i < 2; i++ {
		f := pullFile{dir: inbox, private: private}
		if err := f.stage("sample.bin", int64(len(want)), bytes.NewReader(want)); err != nil {
			t.Fatal(err)
		}
		path, err := f.publish(context.Background(), inbox)
		if err != nil {
			t.Fatal(err)
		}
		f.cleanup()
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, want) || sha256.Sum256(got) != sha256.Sum256(want) {
			t.Fatalf("path=%q got=%q err=%v sha256=%x", path, got, err, sha256.Sum256(got))
		}
		if len(partFiles(t, inbox)) != 0 {
			t.Fatal("normal cleanup left a staging part")
		}
	}
	for _, name := range []string{"sample.bin", "sample (1).bin"} {
		if _, err := os.Stat(filepath.Join(inbox, name)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPullFileHardLinkFailureAndReplacementSafety(t *testing.T) {
	inbox, private := t.TempDir(), t.TempDir()
	f := pullFile{dir: inbox, private: private}
	if err := f.stage("sample.bin", 4, strings.NewReader("data")); err != nil {
		t.Fatal(err)
	}
	bad := "bad\x00name"
	f.name = bad
	if path, err := f.publish(context.Background(), inbox); path != "" || !errors.Is(err, errPullSave) {
		t.Fatalf("hard-link failure path=%q err=%v", path, err)
	}
	f.cleanup()
	f.cleanup()
	if len(partFiles(t, inbox)) != 0 {
		t.Fatal("cleanup did not remove owned staging file")
	}

	g := pullFile{dir: inbox, private: private}
	if err := g.stage("replace.bin", 3, strings.NewReader("old")); err != nil {
		t.Fatal(err)
	}
	if err := g.root.Remove(g.tmp); err != nil {
		t.Fatal(err)
	}
	replacement, err := g.root.OpenFile(g.tmp, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := replacement.Close(); err != nil {
		t.Fatal(err)
	}
	g.cleanup()
	if _, err := os.Stat(filepath.Join(inbox, g.tmp)); err != nil {
		t.Fatalf("replacement was removed: %v", err)
	}
}
