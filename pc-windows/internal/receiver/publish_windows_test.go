package receiver

import (
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"os"
	"path/filepath"
	"testing"
)

func TestPublishWithoutClobber(t *testing.T) {
	dir := t.TempDir()
	a := &Aggregator{getConfig: func() config.Config { return config.Config{ReceiveDir: dir} }}
	original := filepath.Join(dir, "photo.jpg")
	os.WriteFile(original, []byte("first"), 0600)
	src := filepath.Join(t.TempDir(), "temp")
	os.WriteFile(src, []byte("second"), 0600)
	item := receivedItem{path: src, meta: protocol.TransferMeta{Filename: "photo.jpg"}}
	if e := a.publish(&item); e != nil {
		t.Fatal(e)
	}
	b, _ := os.ReadFile(original)
	d, _ := os.ReadFile(item.path)
	if string(b) != "first" || string(d) != "second" || filepath.Base(item.path) != "photo (1).jpg" {
		t.Fatal(item.path)
	}
}
