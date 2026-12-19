package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unsafe"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"golang.org/x/sys/windows"
)

const draftTTL = 24 * time.Hour

var errDraftUnavailable = errors.New("原任务已过期、取消或设备设置已变化，请重新选择")
var errDraftSource = errors.New("源文件已更改或无法读取，整批未发送，请重新选择")
var errDraftSaved = errors.New("暂时联系不上设备，未发送。可在传输页点「继续等待」")
var errDraftDisk = errors.New("未发送，无法保存本机待发副本，请重新选择")

// This store only accepts pre-dispatch timeouts. It never retries a missing
// receipt, an in-flight transfer, a cancelled request or a clipboard pull.
type draftCard struct {
	ID, Target, Summary string
	DisplayID           string `json:",omitempty"`
	Expires             int64
}
type draftFile struct {
	Volume, High, Low uint32
	Size, Modified    int64
	Digest            string
}
type sendDraft struct {
	NoticeID                 string `json:",omitempty"`
	Card                     draftCard
	Group, Peer, Server, Pin string
	PeerVersion              uint64
	Disconnected             bool
	Mask                     int
	Content                  clipboard.Content
	Files                    []draftFile
}

func (d *sendDraft) valid(c config.Config) bool {
	return c.Token != "" && d.Group == groupKey(c) && d.Peer != "" && d.Peer != c.DeviceID && !c.Hidden(d.Peer) && !c.WindowsRemoved(d.Peer) && d.PeerVersion == c.WindowsPeerVersion(d.Peer) && c.ServerURL == d.Server && c.Disconnect == d.Disconnected && c.Routes[d.Peer].Conflict == 0 && c.Routes[d.Peer].Fingerprint == d.Pin && d.Mask != 0 && c.Allowed(d.Peer) == d.Mask
}

// Windows DPAPI user scope: never persist plaintext file names, screenshots,
// tokens, or an authorization to switch to a public transport.
func draftCrypt(raw []byte, seal bool) ([]byte, error) {
	if len(raw) == 0 || uint64(len(raw)) > 1<<32-1 {
		return nil, errDraftDisk
	}
	in := windows.DataBlob{Size: uint32(len(raw)), Data: &raw[0]}
	var out windows.DataBlob
	var err error
	if seal {
		err = windows.CryptProtectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	} else {
		err = windows.CryptUnprotectData(&in, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &out)
	}
	if err != nil {
		return nil, errDraftDisk
	}
	defer windows.LocalFree(windows.Handle(unsafe.Pointer(out.Data)))
	data := unsafe.Slice(out.Data, int(out.Size))
	defer clear(data)
	return slices.Clone(data), nil
}

func draftIdentity(path string, approved os.FileInfo) (draftFile, error) {
	var meta windows.ByHandleFileInformation
	f, err := os.Open(path)
	if err != nil {
		return draftFile{}, errDraftSource
	}
	defer f.Close()
	matches := func() bool {
		st, e := f.Stat()
		return e == nil && st.Mode().IsRegular() && os.SameFile(approved, st) && st.Size() == approved.Size() && st.ModTime().Equal(approved.ModTime())
	}
	if !matches() || windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &meta) != nil {
		return draftFile{}, errDraftSource
	}
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil || n != approved.Size() || !matches() {
		return draftFile{}, errDraftSource
	}
	return draftFile{meta.VolumeSerialNumber, meta.FileIndexHigh, meta.FileIndexLow, n, approved.ModTime().UnixNano(), hex.EncodeToString(h.Sum(nil))}, nil
}

type draftShelf struct {
	mu  sync.Mutex
	dir string
	now func() time.Time
	// Index contains metadata only, never a second plaintext copy of the payload.
	index map[string]sendDraft
}

func (s *draftShelf) path(id string) string { return filepath.Join(s.dir, id+".draft") }
func (s *draftShelf) read(id string) (sendDraft, error) {
	var d sendDraft
	data, err := os.ReadFile(s.path(id))
	if err != nil {
		return d, errDraftUnavailable
	}
	raw, err := draftCrypt(data, false)
	if err != nil {
		return d, err
	}
	defer clear(raw)
	if json.Unmarshal(raw, &d) != nil || d.Card.ID != id {
		return sendDraft{}, errDraftUnavailable
	}
	return d, nil
}
func (s *draftShelf) remember(d sendDraft) {
	d.Content = clipboard.Content{}
	d.Files = nil
	s.index[d.Card.ID] = d
}
func openDraftShelf(dir string, c config.Config) *draftShelf {
	s := &draftShelf{dir: dir, now: time.Now, index: map[string]sendDraft{}}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if !e.Type().IsRegular() {
			continue
		}
		if key, ok := strings.CutSuffix(e.Name(), ".draft.tmp"); ok && len(key) == 32 {
			if _, err := hex.DecodeString(key); err == nil {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
			continue
		}
		id, ok := strings.CutSuffix(e.Name(), ".draft")
		if !ok || len(id) != 32 {
			continue
		}
		if _, err := hex.DecodeString(id); err != nil {
			continue
		}
		d, err := s.read(id)
		if err != nil {
			if info, e := e.Info(); e == nil && s.now().Sub(info.ModTime()) >= draftTTL {
				_ = os.Remove(s.path(id))
			}
			continue
		}
		if !d.valid(c) || s.now().Unix() >= d.Card.Expires {
			_ = os.Remove(s.path(id))
			continue
		}
		s.remember(d)
	}
	return s
}
func (s *draftShelf) save(w *sendSelection, current func() config.Config) error {
	return s.saveAs(w, current, nil)
}
func (s *draftShelf) saveAs(w *sendSelection, current func() config.Config, saved *string) error {
	var key [16]byte
	if _, err := rand.Read(key[:]); err != nil {
		return errDraftDisk
	}
	c := w.auth
	expiry := w.expires
	if expiry.IsZero() {
		expiry = s.now().Add(draftTTL)
	}
	d := sendDraft{NoticeID: w.notice.id(), Card: draftCard{ID: hex.EncodeToString(key[:]), Target: w.offer.Target, Summary: w.summary(), DisplayID: w.displayID, Expires: expiry.Unix()}, Group: groupKey(c), Server: c.ServerURL, Peer: w.peer, PeerVersion: c.WindowsPeerVersion(w.peer), Pin: c.Routes[w.peer].Fingerprint, Disconnected: c.Disconnect, Mask: c.Allowed(w.peer), Content: w.content}
	if d.Card.Target == "" {
		d.Card.Target = "设备 · " + w.peer[max(0, len(w.peer)-6):]
	}
	for i, p := range w.content.Files {
		stamp, err := draftIdentity(p, w.approved[i])
		if err != nil {
			return err
		}
		d.Files = append(d.Files, stamp)
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return errDraftDisk
	}
	defer clear(raw)
	blob, err := draftCrypt(raw, true)
	if err != nil {
		return err
	}
	if os.MkdirAll(s.dir, 0700) != nil {
		return errDraftDisk
	}
	path := s.path(d.Card.ID)
	temp := path + ".tmp"
	defer os.Remove(temp)
	if os.WriteFile(temp, blob, 0600) != nil {
		return errDraftDisk
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := current()
	if !w.valid(now) || !d.valid(now) || s.now().Unix() >= d.Card.Expires {
		return errDraftUnavailable
	}
	if os.Rename(temp, path) != nil {
		return errDraftDisk
	}
	s.remember(d)
	if saved != nil {
		*saved = d.Card.ID
	}
	return nil
}
func (s *draftShelf) cards(c config.Config) []draftCard {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []draftCard
	for id, d := range s.index {
		if !d.valid(c) || s.now().Unix() >= d.Card.Expires {
			if err := os.Remove(s.path(id)); err == nil || errors.Is(err, os.ErrNotExist) {
				delete(s.index, id)
			}
			continue
		}
		out = append(out, d.Card)
	}
	slices.SortFunc(out, func(a, b draftCard) int {
		if a.Expires == b.Expires {
			return strings.Compare(a.ID, b.ID)
		}
		if a.Expires < b.Expires {
			return -1
		}
		return 1
	})
	return out
}
func (s *draftShelf) restore(id string, c config.Config) (*sendSelection, error) {
	s.mu.Lock()
	meta, ok := s.index[id]
	s.mu.Unlock()
	if !ok || !meta.valid(c) || s.now().Unix() >= meta.Card.Expires {
		return nil, errDraftUnavailable
	}
	d, err := s.read(id)
	if err != nil || !d.valid(c) || d.Card != meta.Card || meta.Peer != d.Peer {
		return nil, errDraftUnavailable
	}
	w := &sendSelection{noticeID: d.NoticeID, peer: d.Peer, auth: c, content: d.Content, expires: time.Unix(d.Card.Expires, 0), draftID: id, displayID: d.Card.displayKey()}
	switch d.Content.Kind {
	case clipboard.ContentFiles:
		if len(d.Files) != len(d.Content.Files) {
			return nil, errDraftSource
		}
		w.approved, err = clipboard.ApproveFiles(d.Content.Files)
		if err != nil {
			return nil, errDraftSource
		}
		for i, path := range d.Content.Files {
			stamp, err := draftIdentity(path, w.approved[i])
			if err != nil || stamp != d.Files[i] {
				return nil, errDraftSource
			}
		}
	case clipboard.ContentText, clipboard.ContentImage:
	default:
		return nil, errDraftUnavailable
	}
	w.deadline = time.Now().Add(sendWait)
	return w, nil
}
func (q *windowsSends) draftsList() []draftCard {
	if q == nil || q.drafts == nil {
		return nil
	}
	cards := q.drafts.cards(q.store.Network())
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.DeleteFunc(cards, func(card draftCard) bool { return card.ID == q.restoring })
}
func (q *windowsSends) draftAction(ctx context.Context, id string, resume bool) error {
	if q == nil || q.drafts == nil {
		return errDraftUnavailable
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.exiting || q.restoring == id || id == "" {
		return errDraftUnavailable
	}
	if !resume {
		return q.drafts.discard(id)
	}
	if q.pending != nil || q.restoring != "" {
		return errors.New("请先完成或取消当前发送等待")
	}
	q.restoring = id
	go func() {
		defer func() {
			q.mu.Lock()
			if q.restoring == id {
				q.restoring = ""
			}
			q.mu.Unlock()
		}()
		w, err := q.drafts.restore(id, q.store.Network())
		if err != nil {
			q.noticeError(err)
			return
		}
		_, _ = q.dispatch(ctx, w)
	}()
	return nil
}
func (s *draftShelf) discard(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.index[id]; !ok {
		return errDraftUnavailable
	}
	if err := os.Remove(s.path(id)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.New("无法移除本机待发副本")
	}
	delete(s.index, id)
	return nil
}
