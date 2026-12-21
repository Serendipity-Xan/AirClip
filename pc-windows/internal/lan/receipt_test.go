//go:build windows || darwin

package lan

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/receiver"
)

type receiptFixture string

func receiptReq(path, body string) *http.Request {
	method := "POST"
	if path == "receipt" || path == "ping" {
		method = "GET"
	}
	if strings.HasPrefix(path, "multipart/") && !strings.HasSuffix(path, "init") && !strings.HasSuffix(path, "complete") {
		method = "PUT"
	}
	r := httptest.NewRequest(method, "/api/v1/lan/"+path, strings.NewReader(body))
	h := r.Header
	h.Set("Authorization", "Bearer synthetic-group")
	h.Set(receiptHeader, "1")
	h.Set(digestHeader, fmt.Sprintf("%x", sha256.Sum256([]byte("abc"))))
	h.Set(protocol.HeaderFromID, "phone")
	h.Set(protocol.HeaderToID, "desk")
	h.Set(protocol.HeaderBatchID, "b_0123456789abcdef0123456789abcdef")
	h.Set(protocol.HeaderBatchTotal, "1")
	h.Set(protocol.HeaderBatchIndex, "0")
	h.Set(protocol.HeaderSize, "3")
	if path == "push" || path == "multipart/init" {
		h.Set(protocol.HeaderFilename, "sample.bin")
		h.Set(protocol.HeaderKind, "file")
	}
	return r
}

func receiptCall(t *testing.T, mux http.Handler, r *http.Request, want int) map[string]any {
	t.Helper()
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("%s: want %d, got %d: %s", r.URL.Path, want, w.Code, w.Body)
	}
	var result map[string]any
	if want != 404 && json.Unmarshal(w.Body.Bytes(), &result) != nil {
		t.Fatal(w.Body)
	}
	return result
}

func TestReceiptAccess(t *testing.T) {
	c := config.Config{DeviceID: "desk", Token: "synthetic-group"}
	get := func() config.Config { return c }
	ledger, dir := t.TempDir(), t.TempDir()
	old := newReceiptMux(t, get, receiptFixture(dir), "")
	if _, ok := receiptCall(t, old, receiptReq("ping", ""), 200)["receipt_version"]; ok {
		t.Fatal("default capability")
	}
	receiptCall(t, old, receiptReq("receipt", ""), 404)
	mux := newReceiptMux(t, get, receiptFixture(dir), ledger)
	if receiptCall(t, mux, receiptReq("ping", ""), 200)["receipt_version"] != float64(1) {
		t.Fatal("missing capability")
	}
	for k, v := range map[string]string{protocol.HeaderToID: "other", protocol.HeaderBatchID: "b_ABC", protocol.HeaderBatchIndex: "", protocol.HeaderSize: "-1", receiptHeader: "", digestHeader: strings.Repeat("A", 64), protocol.HeaderKind: "text"} {
		r := receiptReq("push", "abc")
		r.Header.Set(k, v)
		receiptCall(t, mux, r, 400)
	}
	if files, _ := os.ReadDir(ledger); len(files) != 0 {
		t.Fatal("invalid request reserved item")
	}
	receiptCall(t, mux, receiptReq("push", "abc"), 200)
	r := receiptReq("receipt", "")
	r.Header.Del("Authorization")
	receiptCall(t, mux, r, 401)
	for k, v := range map[string]string{protocol.HeaderBatchTotal: "2", protocol.HeaderSize: "4", digestHeader: strings.Repeat("a", 64)} {
		r := receiptReq("receipt", "")
		r.Header.Set(k, v)
		receiptCall(t, mux, r, 409)
	}
	c.HiddenDeviceIDs = []string{"phone"}
	receiptCall(t, mux, receiptReq("receipt", ""), 409)
	c.HiddenDeviceIDs = nil
	c.Routes = map[string]config.Route{"phone": {Mask: config.Local, Conflict: 1}}
	receiptCall(t, mux, receiptReq("receipt", ""), 409)
	c.SetRoute("phone", config.Direct, "")
	receiptCall(t, mux, receiptReq("receipt", ""), 409)
	c.Routes = nil
	c.GroupGeneration++
	if receiptCall(t, mux, receiptReq("receipt", ""), 200)["state"] != "delivered" {
		t.Fatal("lost result")
	}
	c.ReceiptEpoch++
	if receiptCall(t, mux, receiptReq("receipt", ""), 200)["state"] != "unknown" {
		t.Fatal("revived after group change")
	}
}

type uncertainSink struct{ receiptFixture }

func (s uncertainSink) Ingest(m protocol.TransferMeta, r io.Reader) (int64, error) {
	n, err := s.receiptFixture.Ingest(m, r)
	if err != nil {
		return n, err
	}
	return n, io.ErrUnexpectedEOF // published, interrupted before confirmation
}
func TestReceiptConcurrentClaim(t *testing.T) {
	get := func() config.Config { return config.Config{DeviceID: "desk", Token: "synthetic-group"} }
	ledger, dir := t.TempDir(), t.TempDir()
	mux := newReceiptMux(t, get, receiptFixture(dir), ledger)
	results := make(chan int, 8)
	for i := 0; i < cap(results); i++ {
		go func(i int) {
			r := receiptReq("push", "abc")
			r.Header.Set(protocol.HeaderFilename, fmt.Sprintf("%d.bin", i))
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, r)
			results <- w.Code
		}(i)
	}
	counts := map[int]int{}
	for i := 0; i < cap(results); i++ {
		counts[<-results]++
	}
	if counts[200] != 1 || counts[409] != 7 {
		t.Fatal(counts)
	}
	if files, _ := os.ReadDir(dir); len(files) != 1 {
		t.Fatal(files)
	}
}

func TestReceiptCrashAfterPublish(t *testing.T) {
	get := func() config.Config { return config.Config{DeviceID: "desk", Token: "synthetic-group"} }
	ledger, dir := t.TempDir(), t.TempDir()
	mux := newReceiptMux(t, get, uncertainSink{receiptFixture(dir)}, ledger)
	receiptCall(t, mux, receiptReq("push", "abc"), 500)
	mux = newReceiptMux(t, get, receiptFixture(dir), ledger)
	if receiptCall(t, mux, receiptReq("receipt", ""), 200)["state"] != "unknown" {
		t.Fatal("false confirmation")
	}
	for _, legacy := range []bool{true, false} {
		r := receiptReq("push", "abc")
		r.Header.Set(protocol.HeaderFilename, "copy.bin")
		if legacy {
			r.Header.Del(receiptHeader)
			r.Header.Del(digestHeader)
		}
		receiptCall(t, mux, r, 409)
	}
	if files, _ := os.ReadDir(dir); len(files) != 1 {
		t.Fatal(files)
	}
}

// Preserve the same final-publication fault injection on the opt-in path.
func (p *digestProbe) IngestLANReceiptFile(m protocol.TransferMeta, path string, size int64, sum [32]byte, check func() error) error {
	p.verified = sum
	if p.commit != nil {
		p.commit()
	}
	return p.Aggregator.IngestLANReceiptFile(m, path, size, sum, check)
}

func TestReceiptPublish(t *testing.T) {
	for _, mode := range []string{"push", "multipart"} {
		for _, tc := range []string{"ok", "wrong-sha", "revoked"} {
			t.Run(mode+"/"+tc, func(t *testing.T) {
				dir, ledger := t.TempDir(), t.TempDir()
				if err := os.WriteFile(filepath.Join(dir, "sample.bin"), []byte("old"), 0600); err != nil {
					t.Fatal(err)
				}
				c := config.Config{Token: "synthetic-group", DeviceID: "desk", ReceiveDir: dir}
				get := func() config.Config { return c }
				cache, err := receiver.NewCacheManager(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				p := &digestProbe{}
				p.Aggregator = receiver.NewAggregator(receiver.AggregatorOptions{Cache: cache, Clipboard: p, EchoGuard: clipboard.NewEchoGuard(0), GetConfig: func() config.Config { return config.Config{ReceiveDir: dir} }})
				defer p.Close()
				payload, want, state := "abc", 200, "delivered"
				if tc == "wrong-sha" {
					payload, want, state = "abd", 409, "unknown"
				}
				if tc == "revoked" {
					p.commit = func() { c.SetRoute("phone", config.Direct, "") }
					want, state = 409, "unknown"
				}
				mux := newReceiptMux(t, get, p, ledger)
				if mode == "push" {
					receiptCall(t, mux, receiptReq("push", payload), want)
				} else {
					id := receiptCall(t, mux, receiptReq("multipart/init", ""), 200)["transfer_id"].(string)
					base := "multipart/" + id + "/"
					receiptCall(t, mux, receiptReq(base+"0", payload), 200)
					receiptCall(t, mux, receiptReq(base+"complete", ""), want)
				}
				c.Routes = nil
				mux = newReceiptMux(t, get, p, ledger)
				if receiptCall(t, mux, receiptReq("receipt", ""), 200)["state"] != state {
					t.Fatal("incorrect confirmation")
				}
				receiptCall(t, mux, receiptReq("push", "abc"), 409)
				receiptCall(t, mux, receiptReq("multipart/init", ""), 409)
				if old, _ := os.ReadFile(filepath.Join(dir, "sample.bin")); string(old) != "old" {
					t.Fatal("overwrote existing file")
				}
				files, _ := os.ReadDir(dir)
				if tc == "ok" {
					if data, _ := os.ReadFile(filepath.Join(dir, "sample (1).bin")); string(data) != "abc" || len(files) != 2 {
						t.Fatal(files)
					}
				} else if len(files) != 1 {
					t.Fatal("unverified publication")
				}
			})
		}
	}
}

func (dir receiptFixture) Ingest(meta protocol.TransferMeta, r io.Reader) (int64, error) {
	f, e := os.OpenFile(filepath.Join(string(dir), meta.Filename), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return 0, e
	}
	n, e := io.Copy(f, r)
	if err := f.Close(); e == nil {
		e = err
	}
	return n, e
}

func newReceiptMux(t *testing.T, cfg func() config.Config, sink TransferIngestor, dir string) *http.ServeMux {
	t.Helper()
	_, mux := newReceiptServerMux(t, cfg, sink, dir)
	return mux
}

func newReceiptServerMux(t *testing.T, cfg func() config.Config, sink TransferIngestor, dir string) (*Server, *http.ServeMux) {
	t.Helper()
	s := &Server{getConfig: cfg, ingestor: sink, mpSessions: make(map[string]*lanMultipartSession), mpIdleTimeout: defaultMultipartIdleTimeout}
	s.chunkBufPool.New = func() any { b := make([]byte, defaultLANMultipartChunkSize); return &b }
	t.Cleanup(func() {
		for _, sess := range s.mpSessions {
			sess.abortAndRemove()
		}
	})
	if dir != "" {
		if err := s.EnableLANReceipts(dir); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.receipts.Load().shutdown)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/lan/push", s.handlePush)
	mux.HandleFunc("/api/v1/lan/ping", s.handlePing)
	mux.HandleFunc("/api/v1/lan/receipt", s.handleReceipt)
	mux.HandleFunc("POST /api/v1/lan/control", s.handleLANControl)
	mux.HandleFunc("/api/v1/lan/multipart/init", s.handleMultipartInit)
	mux.HandleFunc("/api/v1/lan/multipart/", s.handleMultipartSubroute)
	return s, mux
}

func TestReceiptRestartSeven(t *testing.T) {
	dir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DeviceID = "desk"
	cfg.Token = "synthetic-group"
	ledger := t.TempDir()
	start := func() *httptest.Server {
		mux := newReceiptMux(t, func() config.Config { return cfg }, receiptFixture(dir), ledger)
		return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/lan/push" && r.Header.Get(protocol.HeaderBatchIndex) == "6" {
				result := httptest.NewRecorder()
				mux.ServeHTTP(result, r)
				if result.Code != 200 {
					t.Error(result.Code)
				}
				panic(http.ErrAbortHandler)
			}
			mux.ServeHTTP(w, r)
		}))
	}
	req := func(url string, i int) *http.Request {
		r, _ := http.NewRequest("POST", url+"/api/v1/lan/push", strings.NewReader(fmt.Sprint(i)))
		h := r.Header
		h.Set("Authorization", "Bearer "+cfg.Token)
		h.Set(protocol.HeaderFromID, "phone")
		h.Set(protocol.HeaderToID, cfg.DeviceID)
		h.Set(protocol.HeaderBatchID, "b_12345678901234567890123456789012")
		h.Set(protocol.HeaderBatchIndex, fmt.Sprint(i))
		h.Set(protocol.HeaderBatchTotal, "10")
		h.Set(protocol.HeaderFilename, fmt.Sprintf("item%d.bin", i))
		h.Set(protocol.HeaderKind, "file")
		h.Set(protocol.HeaderSize, "1")
		h.Set(receiptHeader, "1")
		h.Set(digestHeader, fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprint(i)))))
		return r
	}
	a := start()
	defer a.Close()
	acked := 0
	for i := 0; i < 10; i++ {
		res, e := a.Client().Do(req(a.URL, i))
		if e != nil {
			if i != 6 {
				t.Fatal(e)
			}
			break
		}
		res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatal(res.StatusCode)
		}
		acked++
	}
	a.Close()
	files, _ := os.ReadDir(dir)
	if acked != 6 || len(files) != 7 {
		t.Fatal(acked, len(files))
	}
	t.Log("acknowledged=6 published=7 unattempted=3")
	b := start()
	defer b.Close()
	q := req(b.URL, 6)
	q.Method = "GET"
	q.URL.Path = "/api/v1/lan/receipt"
	q.Body = nil
	q.ContentLength = 0
	q.GetBody = nil
	q.Header.Del(protocol.HeaderFilename)
	q.Header.Del(protocol.HeaderKind)
	res, e := b.Client().Do(q)
	if e != nil {
		t.Fatal(e)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("fresh receiver + client: item 7 lookup HTTP %d, delivery unconfirmed", res.StatusCode)
	}
	var result map[string]any
	if err := json.NewDecoder(res.Body).Decode(&result); err != nil || result["state"] != "delivered" || result["ok"] != true || result["bytes"] != float64(1) || result["batch_id"] != q.Header.Get(protocol.HeaderBatchID) || result["batch_index"] != float64(6) || result["batch_total"] != float64(10) || result["from_id"] != "phone" || result["to_id"] != "desk" || result["sha256"] != q.Header.Get(digestHeader) {
		t.Fatal(result, err)
	}
}
