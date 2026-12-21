package sender

import (
	"errors"
	"io"
	"net/http"
	"os"
	"sync/atomic"
	"testing"
)

func TestWindowsTrackedCommitPersistence(t *testing.T) {
	f := trackedSample(t, 0, []byte("original"))
	g := f
	g.Index = 1
	var pushed atomic.Int32
	s, p := trackedLoopback(t, receiptPing, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		if pushed.Add(1) != 1 || string(data) != "original" {
			t.Error("changed or extra payload")
		}
		io.WriteString(w, `{"ok":true,"bytes":8,"mode":"lan"}`)
	})
	disk := errors.New("cannot persist commit")
	_, err := s.SendTrackedLAN(t.Context(), p, trackedBatch, 2, []TrackedFile{f, g}, func(i int, state string) error {
		if i != 0 {
			t.Error("advanced past failed ledger write")
		}
		if state == "pending" {
			if err := os.WriteFile(f.Path, []byte("tampered"), 0600); err == nil {
				t.Error("lost source lease")
			}
			return nil
		}
		return disk
	})
	if !errors.Is(err, disk) || pushed.Load() != 1 {
		t.Fatalf("pushes=%d err=%v", pushed.Load(), err)
	}
}
