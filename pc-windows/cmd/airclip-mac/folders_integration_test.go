package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestArchiveExcludesApplicationData(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "AirClip")
	session := filepath.Join(home, "staging", "run-current")
	if err := os.MkdirAll(session, 0700); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(home, "config.json")
	if err := os.WriteFile(private, []byte("dummy"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "hello.txt"), []byte("hello"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{private, session, home} {
		files, cleanup, err := prepareFilesIn(t.Context(), []string{path}, session)
		cleanup()
		if err == nil || files != nil {
			t.Fatal("archived private data")
		}
	}
	files, cleanup, err := prepareFilesIn(t.Context(), []string{base}, session)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	prefix := filepath.Base(base) + "/"
	checkFolderZIP(t, files[0], map[string]string{prefix: "", prefix + "hello.txt": "hello"})
}

// Exercise folder preparation, the actual LAN batch and both history streams.
// Only the test opens the ZIP. A peer sees an ordinary, portable file.
func TestLANFolderAndRegularFile(t *testing.T) {
	left, _, out, in, _, peer := pairedEngines(t)
	left.stage = filepath.Join(t.TempDir(), "staging", "run-current")
	if err := os.MkdirAll(left.stage, 0700); err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	dir := filepath.Join(base, "资料")
	plain := filepath.Join(base, "说明.txt")
	nested := filepath.Join(dir, "子目录", "内容.txt")
	if err := os.MkdirAll(filepath.Join(dir, "子目录", "空"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nested, []byte("第一版"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plain, []byte("单独发送"), 0600); err != nil {
		t.Fatal(err)
	}
	left.send(command{Op: "send", Target: peer.DeviceID, Kind: "files", Paths: []string{dir, plain}})
	_, sent := out.completed(t, "send", 2)
	published, received := in.completed(t, "receive", 2)
	paths, ok := published["paths"].([]any)
	if !ok || len(paths) != 2 || paths[0] == paths[1] {
		t.Fatalf("unexpected mixed batch: %v", published)
	}
	sources := make(map[string]string)
	for _, item := range sent {
		sources[item["name"].(string)] = item["path"].(string)
	}
	if sources["资料.zip"] != dir || sources["说明.txt"] != plain {
		t.Fatalf("sender history lost the original selection: %v", sources)
	}
	for i, name := range []string{"资料.zip", "说明.txt"} {
		path := paths[i].(string)
		if filepath.Base(path) != name || (received[0]["path"] != path && received[1]["path"] != path) {
			t.Fatalf("receiver history or batch order mismatch: %v %v", paths, received)
		}
	}
	if b, err := os.ReadFile(paths[1].(string)); err != nil || string(b) != "单独发送" {
		t.Fatalf("ordinary file mismatch: %q %v", b, err)
	}
	entries := map[string]string{"资料/": "", "资料/子目录/": "", "资料/子目录/空/": "", "资料/子目录/内容.txt": "第一版"}
	checkFolderZIP(t, paths[0].(string), entries)

	// Sending from history must build a fresh archive of the current folder.
	if err := os.WriteFile(nested, []byte("第二版"), 0600); err != nil {
		t.Fatal(err)
	}
	left.send(command{Op: "send", Target: peer.DeviceID, Kind: "files", Paths: []string{sources["资料.zip"]}})
	out.completed(t, "send", 1)
	_, again := in.completed(t, "receive", 1)
	entries["资料/子目录/内容.txt"] = "第二版"
	checkFolderZIP(t, again[0]["path"].(string), entries)
	left.workers.Wait()
	if items, err := os.ReadDir(left.stage); err != nil || len(items) != 0 {
		t.Fatal("temporary archive leaked")
	}
}
