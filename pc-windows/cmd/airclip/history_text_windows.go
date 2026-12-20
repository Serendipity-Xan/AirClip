package main

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"airclip/pc-windows/internal/clipboard"
)

var errBodyCleanup = errors.New("部分本机文字文件未能清理，请检查文件权限，将自动重试")

var historyKey = regexp.MustCompile(`^[A-Z2-7]{26}$`)
var errHistoryWrite = errors.New("本机历史未保存，请检查可用空间和文件权限")
var errHistoryGone = errors.New("文字已移除、到期或不可读取，请刷新历史")

func (h *journal) textDir() string { return h.path + ".texts" }

// Body files are private to this journal. File transfers, clipboard pulls and
// automatic sync never supply a body. Keep the preview protected on disk too.
func (h *journal) appendLocked(e entry, text string) {
	if text != "" {
		e.Size = int64(len(text))
		e.TextID = rand.Text()
		if err := h.putText(&e, text); err != nil {
			h.warnLocked()
			return
		}
	}
	next := append(h.entries, e)
	if err := h.replaceLocked(next); err != nil {
		h.deleteText(e)
		h.warnLocked()
	}
}

func (h *journal) putText(e *entry, text string) error {
	if !historyKey.MatchString(e.TextID) || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return errHistoryWrite
	}
	if err := os.MkdirAll(h.textDir(), 0700); err != nil {
		return err
	}
	preview := text
	for n, i := 0, 0; i < len(text); n++ {
		if n == 80 {
			preview = text[:i] + "…"
			break
		}
		_, size := utf8.DecodeRuneInString(text[i:])
		i += size
	}
	var err error
	e.SealedPreview, err = draftCrypt([]byte(preview), true)
	if err != nil {
		return err
	}
	e.preview = preview
	// Bind protected bytes to their local row. Equal-length swapped files must fail closed.
	sealed, err := draftCrypt([]byte(e.TextID+text), true)
	if err != nil {
		return err
	}
	path := filepath.Join(h.textDir(), e.TextID)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if _, err = f.Write(sealed); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}

// Called with a valid index on startup and after a cleanup failure.
// Orphans can remain after an interrupted index replacement or removal.
func (h *journal) sweepOrphans() {
	files, err := os.ReadDir(h.textDir())
	h.cleanupPending = err != nil && !errors.Is(err, os.ErrNotExist)
	if err != nil {
		return
	}
	keep := make(map[string]bool, len(h.entries))
	for _, e := range h.entries {
		keep[e.TextID] = true
	}
	for _, f := range files {
		if f.Type().IsRegular() && !keep[f.Name()] {
			h.deleteText(entry{TextID: f.Name()})
		}
	}
}

func (h *journal) deleteText(e entry) {
	if !historyKey.MatchString(e.TextID) {
		return
	}
	path := filepath.Join(h.textDir(), e.TextID)
	// A user-selected inbox or a replaced file may overlap the text folder.
	// A valid-looking basename alone does not prove the file belongs to us.
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil || !info.Mode().IsRegular() {
		h.cleanupPending = true
		return
	}
	// Avoid loading an unrelated large file during an orphan scan. Allow
	// for DPAPI overhead and UTF-8 expansion of a 128 MiB UTF-16 clipboard.
	if info.Size() > 193<<20 || e.Size > 0 && info.Size()-e.Size > 1<<20 {
		return
	}
	sealed, err := os.ReadFile(path)
	if err != nil {
		h.cleanupPending = true
		return
	}
	plain, err := draftCrypt(sealed, false)
	defer clear(plain)
	if err != nil || len(plain) <= len(e.TextID) || string(plain[:len(e.TextID)]) != e.TextID {
		return
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		h.cleanupPending = true
	}
}

func (h *journal) warnLocked() { h.warning = errHistoryWrite.Error() }
func (h *journal) status() (int64, string) {
	h.Lock()
	defer h.Unlock()
	if h.cleanupPending && h.warning == "" {
		return h.version, errBodyCleanup.Error()
	}
	return h.version, h.warning
}

// Expiration removes only journal data, never files saved by the recipient.
func (h *journal) expireLocked(now time.Time) {
	var expired []entry
	due := func(e entry) bool { return h.expired(e, now) }
	for _, e := range h.entries {
		if due(e) {
			expired = append(expired, e)
		}
	}
	if len(expired) == 0 {
		return
	}
	if h.replaceLocked(slices.DeleteFunc(slices.Clone(h.entries), due)) != nil {
		// Force the WebView to drop newly expired previews even if the
		// persistent index is temporarily unwritable.
		for i, e := range h.entries {
			if due(e) {
				h.entries[i].expiredOnDiskError = true
				h.entries[i].preview = ""
				h.deleteText(e)
			}
		}
		h.version++
		h.warnLocked()
		return
	}
	for _, e := range expired {
		h.deleteText(e)
	}
}
func (h *journal) expire(now time.Time) { h.Lock(); defer h.Unlock(); h.expireLocked(now) }

func (h *journal) textAction(id string, remove bool, p *desktopPhonePull) error {
	h.Lock()
	defer h.Unlock()
	if !historyKey.MatchString(id) {
		return errHistoryGone
	}
	for i, e := range h.entries {
		if e.TextID != id {
			continue
		}
		if h.expired(e, time.Now()) {
			return errHistoryGone
		}
		if remove {
			if h.replaceLocked(slices.Delete(slices.Clone(h.entries), i, i+1)) != nil {
				return errHistoryWrite
			}
			h.deleteText(e)
			if h.cleanupPending {
				return errBodyCleanup
			}
			return nil
		}
		revision := p.writer.Sequence()
		data, err := os.ReadFile(filepath.Join(h.textDir(), id))
		if err != nil {
			return errHistoryGone
		}
		body, err := draftCrypt(data, false)
		if err != nil || len(body) <= len(id) || string(body[:len(id)]) != id || int64(len(body)-len(id)) != e.Size {
			return errHistoryGone
		}
		defer clear(body)
		if h.expired(e, time.Now()) {
			return errHistoryGone
		}
		text := string(body[len(id):])
		p.guard.Suppress(clipboard.HashText(text))
		return p.writer.WriteTextIfCurrent(text, revision)
	}
	return errHistoryGone
}
