package tray

import (
	"airclip/pc-windows/internal/transfer"
	"bytes"
	"testing"
)

func TestTaskbarTotalByBytes(t *testing.T) {
	vs := []transfer.View{{Batch: "s", ID: "s:0", State: transfer.Done, Size: 100, Bytes: 100, Sending: true}, {Batch: "r", ID: "r:0", State: transfer.Paused, Size: 900, Bytes: 450, Total: 2}}
	rows, p := progressRows(vs, "")
	if p != 55 || len(rows) != 1 || !rows[0].group || rows[0].percent != 50 || !rows[0].paused {
		t.Fatal(p, rows)
	}
	rows, p = progressRows(vs, "r")
	if p != 55 || len(rows) != 1 || rows[0].group || rows[0].ids[0] != "r:0" {
		t.Fatal(p, rows)
	}
	if bytes.Equal(progressIcon(0), progressIcon(55)) || bytes.Equal(progressIcon(55), progressIcon(100)) {
		t.Fatal("ring did not update")
	}
}
