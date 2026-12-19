package lan

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
	"golang.org/x/sys/windows"
)

const cancelPrefix = "cancelled:v1:"

var errCancelUnconfirmed = errors.New("无法确认 LAN 批次取消已保存，请检查本地存储后重试")

// Reuse the receipt epoch, not the process-local generation. Persist only a
// hash of the complete binding, never a display name, token or raw device ID.
func (b *receiptBook) cancelPath(c config.Config, m protocol.TransferMeta) string {
	if !receiptBatch.MatchString(m.BatchID) || m.FromDeviceID == "" {
		return ""
	}
	// The original batch ID cannot be reused by changing or omitting its total.
	key := sha256.Sum256([]byte(fmt.Sprintf("lan-cancel1:%x:%d:%q:%q:%q", sha256.Sum256([]byte(c.Token)), c.ReceiptEpoch, m.FromDeviceID, m.ToDeviceID, m.BatchID)))
	return filepath.Join(b.dir, fmt.Sprintf("cancel-%x", key))
}

// Serializes writes, probes and failed attempts. Lock order is gapMu ->
// transfer registry -> cancelMu (or gapMu -> cancelMu alone). No disk/record
// helper acquires either outer lock.
func (b *receiptBook) cancelled(path string) (int, error) {
	if path == "" {
		return 0, nil
	}
	b.cancelMu.Lock()
	defer b.cancelMu.Unlock()
	if _, failed := b.cancelFailed[path]; failed {
		return 0, errCancelUnconfirmed
	}
	return readBatchRecord(path, cancelPrefix)
}

func (b *receiptBook) rejectCancelled(w http.ResponseWriter, path string) bool {
	cancelled, err := b.cancelled(path)
	if err != nil {
		writeJSON(w, 500, protocol.ErrorResponse{Code: "CANCEL_UNCONFIRMED", Error: errCancelUnconfirmed.Error()})
		return true
	}
	if cancelled != 0 {
		writeJSON(w, 409, protocol.ErrorResponse{Code: "BATCH_CANCELLED"})
		return true
	}
	return false
}

func readBatchRecord(path, prefix string) (int, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		// A missing ledger is not the same as a missing record.
		if root, rootErr := os.Stat(filepath.Dir(path)); rootErr == nil && root.IsDir() {
			return 0, nil
		}
		return 0, errCancelUnconfirmed
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() <= int64(len(prefix)) || info.Size() > int64(len(prefix)+19) {
		return 0, errCancelUnconfirmed
	}
	data, err := os.ReadFile(path)
	raw, ok := strings.CutPrefix(string(data), prefix)
	total, parseErr := strconv.Atoi(raw)
	if err != nil || !ok || parseErr != nil || total < 2 || strconv.Itoa(total) != raw {
		return 0, errCancelUnconfirmed
	}
	return total, nil
}

func (e *lanReceipt) saveCancel(path string, total int) (err error) {
	b := e.receiptBook
	b.cancelMu.Lock()
	defer b.cancelMu.Unlock()
	if e.view != nil {
		defer func() { e.view.cancellation(err) }()
	}
	if found, _ := readBatchRecord(path, cancelPrefix); found == total {
		delete(b.cancelFailed, path)
		return nil
	}
	if err := writeBatchRecord(path, cancelPrefix, total); err != nil {
		if _, failed := b.cancelFailed[path]; !failed {
			log.Print("LAN 批次取消未能持久保存，请检查本地收据存储")
		}
		// Fail closed for this process even after the gap expires. Never
		// acknowledge durability without a successful write-through rename.
		b.cancelFailed[path] = struct{}{}
		return errCancelUnconfirmed
	}
	delete(b.cancelFailed, path)
	return nil
}

func writeBatchRecord(path, prefix string, total int) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".batch-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = syncRecord(f, prefix+strconv.Itoa(total)); err != nil {
		return err
	}
	src, err := windows.UTF16PtrFromString(f.Name())
	if err != nil {
		return err
	}
	dst, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(src, dst, windows.MOVEFILE_WRITE_THROUGH)
}

// An explicitly negotiated file can own a batch only when admitted alone.
// Once reserved, even a headerless sibling must wait until handoff or abort.
// Legacy files retain their concurrent admission behavior.
type activeFiles struct {
	count     int
	exclusive bool
}

// Reserve before task/session registration and release
// after publish or abort, including legacy push/multipart without gap headers.
// Caller holds gapMu; the release must be called without an mpMu or registry lock.
type fileAdmission struct {
	book *receiptBook
	path string // cleared under gapMu at most once
}

func (b *receiptBook) trackFile(path string, negotiated bool) *fileAdmission {
	files := b.active[path]
	files.exclusive = negotiated && files.count == 0
	files.count++
	b.active[path] = files
	return &fileAdmission{book: b, path: path}
}

func (a *fileAdmission) release() {
	a.book.gapMu.Lock()
	defer a.book.gapMu.Unlock()
	a.releaseLocked()
}

func (a *fileAdmission) releaseLocked() {
	if a.path == "" {
		return
	}
	files := a.book.active[a.path]
	if files.count == 1 {
		delete(a.book.active, a.path)
	} else {
		files.count--
		a.book.active[a.path] = files
	}
	a.path = ""
}

// Run only after task retirement, never under the transfer registry. Keep
// saved items in history without a delayed paste after the batch was stopped.
func (e *lanReceipt) releaseFile() {
	if e.cancelRequested.Load() && e.lastPublished != nil {
		if sink, ok := e.s.ingestor.(interface{ EndLANReceiptBatch(protocol.TransferMeta) }); ok {
			sink.EndLANReceiptBatch(*e.lastPublished)
		}
	}
	e.admission.release()
}

func (e *lanReceipt) batchTask(m protocol.TransferMeta) *transfer.Task {
	if !e.exclusive {
		return nil
	}
	e.task = transfer.IncomingLANBatch(m, e.check, func() error {
		e.cancelRequested.Store(true)
		return e.saveCancel(e.cancelPath, m.BatchTotal)
	})
	return e.task
}
