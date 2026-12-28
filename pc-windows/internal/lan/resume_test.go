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
	"time"

	"airclip/pc-windows/internal/clipboard"
	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/receiver"
	"airclip/pc-windows/internal/transfer"
)

func resumeReq(id string) *http.Request {
	r := receiptReq("receipt", "")
	r.Method = "POST"
	r.URL.Path = "/api/v1/lan/multipart/" + id + "/resume"
	return r
}

type delayedChunk struct {
	io.ReadCloser
	entered, release chan struct{}
}

func (d *delayedChunk) Read(p []byte) (int, error) {
	if d.entered != nil {
		close(d.entered)
		d.entered = nil
		<-d.release
	}
	return d.ReadCloser.Read(p)
}

func TestResumeTLS(t *testing.T) {
	dir := t.TempDir()
	mux := newReceiptMux(t, func() config.Config { return config.Config{DeviceID: "desk", Token: "synthetic-group"} }, receiptFixture(dir), t.TempDir())
	entered, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Delay") == "1" {
			r.Body = &delayedChunk{r.Body, entered, release}
		}
		mux.ServeHTTP(w, r)
	}))
	defer srv.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	const chunk = minLANMultipartChunkSize
	data := strings.Repeat("a", 4*chunk) + "z"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(data)))
	type reply struct {
		status int
		fields map[string]any
	}
	call := func(method, path, body string, delay bool) reply {
		req, err := http.NewRequest(method, srv.URL+"/api/v1/lan/"+path, strings.NewReader(body))
		if err != nil {
			t.Error(err)
			return reply{}
		}
		h := receiptReq("receipt", "").Header
		h.Set(protocol.HeaderSize, fmt.Sprint(len(data)))
		h.Set(digestHeader, digest)
		if path == "multipart/init" {
			h.Set(protocol.HeaderChunkSize, fmt.Sprint(chunk))
			h.Set(protocol.HeaderFilename, "part.bin")
			h.Set(protocol.HeaderKind, "file")
		}
		if delay {
			h.Set("Delay", "1")
		}
		req.Header = h
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Error(err)
			return reply{}
		}
		defer res.Body.Close()
		out := reply{status: res.StatusCode}
		if err := json.NewDecoder(io.LimitReader(res.Body, 65536)).Decode(&out.fields); err != nil {
			t.Error(err)
		}
		return out
	}
	must := func(method, path, body string, want int) map[string]any {
		t.Helper()
		out := call(method, path, body, false)
		if out.status != want {
			t.Fatalf("%s: %+v", path, out)
		}
		return out.fields
	}
	if must("GET", "ping", "", 200)["resume_version"] != float64(1) {
		t.Fatal("no resume capability")
	}
	id := must("POST", "multipart/init", "", 200)["transfer_id"].(string)
	base := "multipart/" + id + "/"
	for _, i := range []int{3, 0, 1} {
		must("PUT", base+fmt.Sprint(i), data[i*chunk:(i+1)*chunk], 200)
	}
	if v := must("GET", "receipt", "", 200); v["received"] != "0b" || v["state"] != "partial" || v["transfer_id"] != id || v["chunk_count"] != float64(5) || v["chunk_size"] != float64(chunk) || v["bytes"] != float64(len(data)) || v["sha256"] != digest {
		t.Fatal(v)
	}
	stale := make(chan reply, 1)
	go func() { stale <- call("PUT", base+"4", "x", true) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("old PUT did not enter")
	}
	rotations := make(chan reply, 2)
	for i := 0; i < 2; i++ {
		go func() { rotations <- call("POST", base+"resume", "", false) }()
	}
	a, b := <-rotations, <-rotations
	if b.status == 200 {
		a, b = b, a
	}
	if a.status != 200 || b.status != 409 || a.fields["received"] != "0b" {
		t.Fatal(a, b)
	}
	fresh := must("GET", "receipt", "", 200)["transfer_id"].(string)
	if fresh == id || fresh != a.fields["transfer_id"] {
		t.Fatal("unexpected rotation")
	}
	close(release)
	if old := <-stale; old.status != 409 {
		t.Fatal(old)
	}
	must("POST", base+"complete", "", 404)
	must("PUT", base+"4", "x", 404)
	base = "multipart/" + fresh + "/"
	must("PUT", base+"2", data[2*chunk:3*chunk], 200)
	must("PUT", base+"4", "z", 200)
	v := must("POST", base+"resume", "", 200)
	if v["received"] != "1f" {
		t.Fatal(v)
	}
	base = "multipart/" + v["transfer_id"].(string) + "/"
	must("POST", base+"complete", "", 200)
	must("POST", base+"resume", "", 409)
	if must("GET", "receipt", "", 200)["state"] != "delivered" {
		t.Fatal("missing confirmation")
	}
	if got, err := os.ReadFile(filepath.Join(dir, "part.bin")); err != nil || string(got) != data {
		t.Fatal("publication mismatch", err)
	}
	t.Logf("TLS: bitmap=0b -> 1f, total=%d resumed=%d", len(data), chunk+1)
}

type publishingSink struct {
	receiptFixture
	entered, release chan struct{}
}

func (s publishingSink) Ingest(m protocol.TransferMeta, r io.Reader) (int64, error) {
	close(s.entered)
	<-s.release
	return s.receiptFixture.Ingest(m, r)
}
func TestResumeCompleteWins(t *testing.T) {
	sink := publishingSink{receiptFixture(t.TempDir()), make(chan struct{}), make(chan struct{})}
	get := func() config.Config { return config.Config{Token: "synthetic-group", DeviceID: "desk"} }
	mux := newReceiptMux(t, get, sink, t.TempDir())
	id := receiptCall(t, mux, receiptReq("multipart/init", ""), 200)["transfer_id"].(string)
	base := "multipart/" + id + "/"
	receiptCall(t, mux, receiptReq(base+"0", "abc"), 200)
	done := make(chan int, 1)
	go func() { w := httptest.NewRecorder(); mux.ServeHTTP(w, receiptReq(base+"complete", "")); done <- w.Code }()
	select {
	case <-sink.entered:
	case code := <-done:
		t.Fatal("unexpected completion", code)
	case <-time.After(3 * time.Second):
		close(sink.release)
		t.Fatal("commit not entered")
	}
	func() {
		defer close(sink.release)
		receiptCall(t, mux, resumeReq(id), 409)
		if receiptCall(t, mux, receiptReq("receipt", ""), 200)["state"] != "unknown" {
			t.Error("commit still in progress")
		}
	}()
	if code := <-done; code != 200 {
		t.Fatal(code)
	}
	if receiptCall(t, mux, receiptReq("receipt", ""), 200)["state"] != "delivered" {
		t.Error("commit not confirmed")
	}
}

func TestResumeGuards(t *testing.T) {
	cfg := config.Config{Token: "synthetic-group", DeviceID: "desk"}
	get := func() config.Config { return cfg }
	dir, ledger := t.TempDir(), t.TempDir()
	s := &Server{getConfig: get, ingestor: receiptFixture(dir), mpSessions: make(map[string]*lanMultipartSession), mpIdleTimeout: time.Minute}
	if err := s.EnableLANReceipts(ledger); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/lan/receipt", s.handleReceipt)
	mux.HandleFunc("/api/v1/lan/multipart/init", s.handleMultipartInit)
	mux.HandleFunc("/api/v1/lan/multipart/", s.handleMultipartSubroute)
	id := receiptCall(t, mux, receiptReq("multipart/init", ""), 200)["transfer_id"].(string)
	sess := s.mpSessions[id]
	defer sess.abortAndRemove()
	start := sess.lastActivity
	query := func(state string) {
		t.Helper()
		if got := receiptCall(t, mux, receiptReq("receipt", ""), 200)["state"]; got != state {
			t.Fatalf("got %v want %s", got, state)
		}
	}
	query("partial")
	if start != sess.lastActivity {
		t.Fatal("GET refreshed timeout")
	}
	for k, v := range map[string]string{protocol.HeaderBatchTotal: "2", protocol.HeaderSize: "4", digestHeader: strings.Repeat("a", 64)} {
		r := resumeReq(id)
		r.Header.Set(k, v)
		receiptCall(t, mux, r, 409)
	}
	cfg.HiddenDeviceIDs = []string{"phone"}
	receiptCall(t, mux, resumeReq(id), 409)
	cfg.HiddenDeviceIDs = nil
	sess.task.Control(transfer.Paused)
	query("unknown")
	receiptCall(t, mux, resumeReq(id), 409)
	if sess.task.State() != transfer.Paused {
		t.Fatal("pause overridden")
	}
	sess.task.Control(transfer.Running)
	sess.lastActivity = time.Now().Add(-time.Hour)
	query("unknown")
	receiptCall(t, mux, resumeReq(id), 409)
	sess.lastActivity = start
	sess.task.Control(transfer.Cancelled)
	query("unknown")
	receiptCall(t, mux, resumeReq(id), 409)
	restarted := newReceiptMux(t, get, receiptFixture(dir), ledger)
	if receiptCall(t, restarted, receiptReq("receipt", ""), 200)["state"] != "unknown" {
		t.Fatal("revived after restart")
	}
	receiptCall(t, restarted, resumeReq(id), 409)
	receiptCall(t, restarted, receiptReq("multipart/init", ""), 409)
}

type resumeObserver struct {
	*digestProbe
	incoming []string
}

func (o *resumeObserver) OnIncoming(m protocol.TransferMeta, group string) *transfer.Task {
	if group != "synthetic-group" {
		return nil
	}
	o.incoming = append(o.incoming, m.TransferID)
	return transfer.Incoming(m)
}
func (*resumeObserver) OnClipboardSent(string, string, int, error) {}

func TestResumeObserverAndStaging(t *testing.T) {
	for _, mode := range []string{"healthy", "changed", "truncated"} {
		t.Run(mode, func(t *testing.T) {
			cache, err := receiver.NewCacheManager(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			dir, ledger := t.TempDir(), t.TempDir()
			get := func() config.Config {
				return config.Config{DeviceID: "desk", Token: "synthetic-group", ReceiveDir: dir}
			}
			o := &resumeObserver{digestProbe: &digestProbe{}}
			var published []string
			o.Aggregator = receiver.NewAggregator(receiver.AggregatorOptions{
				GetConfig: get, Cache: cache, Clipboard: o, EchoGuard: clipboard.NewEchoGuard(0),
				OnPublished: func(m protocol.TransferMeta, path, text string) {
					published = append(published, m.TransferID)
				},
			})
			defer o.Close()
			s, mux := newReceiptServerMux(t, get, o, ledger)
			id := receiptCall(t, mux, receiptReq("multipart/init", ""), 200)["transfer_id"].(string)
			receiptCall(t, mux, receiptReq("multipart/"+id+"/0", "abc"), 200)
			staging := s.mpSessions[id].file
			if mode == "truncated" {
				if err := staging.Truncate(2); err != nil {
					t.Fatal(err)
				}
				receiptCall(t, mux, resumeReq(id), 409)
				if receiptCall(t, mux, receiptReq("receipt", ""), 200)["state"] != "unknown" {
					t.Fatal("truncated file was advertised for recovery")
				}
				return
			}
			rotated := receiptCall(t, mux, resumeReq(id), 200)["transfer_id"].(string)
			if len(o.incoming) != 1 || o.incoming[0] != id || id == rotated {
				t.Fatal("lost the original observer task or reused a wire ID")
			}
			want, state, count := 200, "delivered", 1
			if mode == "changed" {
				if _, err := staging.WriteAt([]byte("x"), 0); err != nil {
					t.Fatal(err)
				}
				want, state, count = 409, "unknown", 0
			}
			receiptCall(t, mux, receiptReq("multipart/"+rotated+"/complete", ""), want)
			if len(published) != count || count == 1 && published[0] != id {
				t.Fatal("unexpected publication", published)
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != count {
				t.Fatal(files, err)
			}
			reopened := newReceiptMux(t, get, o, ledger)
			if receiptCall(t, reopened, receiptReq("receipt", ""), 200)["state"] != state {
				t.Fatal("bad receipt after restart")
			}
			receiptCall(t, reopened, receiptReq("multipart/init", ""), 409)
		})
	}
}
