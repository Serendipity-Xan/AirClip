package lan

import (
	"os"
	"path/filepath"
	"testing"

	"airclip/pc-windows/internal/config"
)

func TestResumeMacRemovedPeerCannotReclaim(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	store, err := config.NewStore(path, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.Update(func(c *config.Config) {
		c.Token, c.DeviceID = "synthetic-group", "desk"
	}); err != nil {
		t.Fatal(err)
	}
	ledger, dir := t.TempDir(), t.TempDir()
	mux := newReceiptMux(t, store.Get, receiptFixture(dir), ledger)
	id := receiptCall(t, mux, receiptReq("multipart/init", ""), 200)["transfer_id"].(string)
	receiptCall(t, mux, receiptReq("multipart/"+id+"/0", "abc"), 200)
	for _, removed := range []bool{true, false} {
		if _, err := store.Update(func(c *config.Config) {
			c.MacRemovedDeviceIDs = map[string]bool{"phone": removed}
		}); err != nil {
			t.Fatal(err)
		}
		receiptCall(t, mux, receiptReq("receipt", ""), 409)
		receiptCall(t, mux, resumeReq(id), 409)
		receiptCall(t, mux, receiptReq("multipart/"+id+"/complete", ""), 409)
	}
	store, err = config.NewStore(path, "")
	if err != nil {
		t.Fatal(err)
	}
	mux = newReceiptMux(t, store.Get, receiptFixture(dir), ledger)
	receiptCall(t, mux, receiptReq("receipt", ""), 409)
	receiptCall(t, mux, receiptReq("push", "abc"), 409)
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatal("stale peer published a file", files, err)
	}
}
