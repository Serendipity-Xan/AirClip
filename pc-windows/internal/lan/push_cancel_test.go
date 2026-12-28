package lan

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/receiver"
	"airclip/pc-windows/internal/transfer"
)

// Observe reads below TLS: entering Ingest or even checkedBody.Read doesn't
// prove that Task.Wait let the handler reach the next socket read.
type pushListener struct {
	net.Listener
	probe *pushProbe
}

func (l pushListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	if l.probe.returned.Load() {
		return c, nil
	}
	return pushConn{c, l.probe}, nil
}

type pushConn struct {
	net.Conn
	probe *pushProbe
}

func (c pushConn) Read(buf []byte) (int, error) {
	p := c.probe
	if p.returned.Load() {
		p.log("post-handler socket read")
	} else if job := p.bound.Load(); job != nil && job.task.View().Bytes == int64(len("partial")) {
		p.log("next socket read after partial")
		p.once.Do(func() { close(p.blocked) })
	}
	return c.Conn.Read(buf)
}

type pushWriter struct {
	http.ResponseWriter
	probe *pushProbe
}

func (w pushWriter) SetReadDeadline(d time.Time) error {
	if w.probe.when == "unsupported" {
		w.probe.log("SetReadDeadline: unsupported")
		return http.ErrNotSupported
	}
	err := http.NewResponseController(w.ResponseWriter).SetReadDeadline(d)
	w.probe.log("SetReadDeadline: %v", err)
	if err == nil && !d.After(time.Now()) {
		w.probe.expired.Store(true)
	}
	return err
}

type pushProbe struct {
	*receiver.Aggregator
	log               func(string, ...any)
	when              string
	once              sync.Once
	bound             atomic.Pointer[checkedBody]
	expired, returned atomic.Bool
	blocked           chan struct{}
	reads             int
	ingestErr         error
}

func (p *pushProbe) OnClipboardSent(string, string, int, error) {}
func (p *pushProbe) OnIncoming(m protocol.TransferMeta, _ string) *transfer.Task {
	t := transfer.Incoming(m)
	p.log("task: %s", t.State())
	if p.when == "before-bind" {
		p.log("cancel before Bind")
		if err := t.Control(transfer.Cancelled); err != nil {
			p.log("cancel: %v", err)
			return nil
		}
	}
	return t
}

func (p *pushProbe) Ingest(m protocol.TransferMeta, r io.Reader) (int64, error) {
	b := r.(*checkedBody)
	p.log("Task.Bind complete: %v", b.ctx.Err())
	p.bound.Store(b)
	if p.when == "before-read" || p.when == "unsupported" {
		// Model Stop winning the race with ctx.Done deterministically. Let the
		// guard take its stop arm before cancelling, without closing done twice
		// or changing the deferred join in handlePush.
		select {
		case b.guard.done <- struct{}{}:
		case <-b.ctx.Done():
			return 0, b.ctx.Err()
		case <-time.After(3 * time.Second):
			return 0, errors.New("guard failed to start")
		}
		<-b.guard.stopped
		p.log("guard stopped without deadline")
		p.log("cancel")
		if err := b.task.Control(transfer.Cancelled); err != nil {
			return 0, err
		}
	}
	if p.when != "blocked-read" {
		if err := p.checkDone(); err != nil {
			return 0, err
		}
	}
	n, err := p.Aggregator.Ingest(m, r)
	p.log("ingest bytes=%d err=%T timeout=%t", n, err, os.IsTimeout(err))
	p.ingestErr = err
	return n, err
}

func (p *pushProbe) checkDone() error {
	b := p.bound.Load()
	select {
	case <-b.ctx.Done():
		p.log("ctx.Done: %v", b.ctx.Err())
		return nil
	default:
		return errors.New("bound context not cancelled")
	}
}

type pushBody struct {
	io.ReadCloser
	probe *pushProbe
}

func (b pushBody) Read(buf []byte) (int, error) {
	b.probe.reads++
	b.probe.log("request body read #%d", b.probe.reads)
	return b.ReadCloser.Read(buf)
}

func TestCancelLANPushRead(t *testing.T) {
	for _, when := range []string{"before-bind", "before-read", "blocked-read", "unsupported"} {
		t.Run(when, func(t *testing.T) {
			cfg := config.Config{Token: "synthetic-group", DeviceID: "desk", ReceiveDir: t.TempDir()}
			get := func() config.Config { return cfg }
			cache, err := receiver.NewCacheManager(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			log := func(format string, args ...any) {
				t.Logf("+%v "+format, append([]any{time.Since(start)}, args...)...)
			}
			p := &pushProbe{
				Aggregator: receiver.NewAggregator(receiver.AggregatorOptions{Cache: cache, GetConfig: get}),
				log:        log,
				when:       when,
				blocked:    make(chan struct{}),
			}
			defer p.Close()
			s := &Server{getConfig: get, ingestor: p}
			s.SetClipboardProvider(func(string, bool) protocol.ClipboardSnapshot {
				return protocol.ClipboardSnapshot{Kind: "text", Body: []byte("synthetic")}
			})
			server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" {
					s.handleClipboardPull(w, r)
					return
				}
				r.Body = pushBody{r.Body, p}
				s.handlePush(pushWriter{w, p}, r)
				log("handler returned: reads=%d deadline=%t", p.reads, p.expired.Load())
				p.returned.Store(true)
			}))
			server.Listener = pushListener{server.Listener, p}
			server.StartTLS()
			defer server.Close()
			client := server.Client()
			client.Timeout = 8 * time.Second
			request := func(method, path string, body io.Reader) *http.Request {
				r, err := http.NewRequestWithContext(t.Context(), method, server.URL+"/api/v1/lan/"+path, body)
				if err != nil {
					t.Fatal(err)
				}
				r.Header.Set("Authorization", "Bearer "+cfg.Token)
				r.Header.Set(protocol.HeaderFromID, "phone")
				return r
			}
			r, w := io.Pipe()
			req := request("POST", "push", r)
			req.Header.Set(protocol.HeaderKind, protocol.KindFile)
			req.Header.Set(protocol.HeaderBatchID, randomHex(16))
			req.Header.Set(protocol.HeaderSize, "2048")
			done := make(chan struct{})
			defer func() { w.Close(); <-done }()
			var code int
			var closing bool
			go func() {
				res, err := client.Do(req)
				elapsed := time.Since(start)
				if res != nil {
					code = res.StatusCode
					closing = res.Close
					res.Body.Close()
				}
				t.Logf("+%v client.Do: HTTP %d err=%T timeout=%t", elapsed, code, err, os.IsTimeout(err))
				close(done)
			}()
			if _, err := w.Write([]byte("partial")); err != nil {
				t.Fatal(err)
			}
			if when == "blocked-read" {
				select {
				case <-p.blocked:
				case <-time.After(3 * time.Second):
					t.Fatal("never blocked in next socket read")
				}
				log("cancel")
				if err := p.bound.Load().task.Control(transfer.Cancelled); err != nil {
					t.Fatal(err)
				}
				if err := p.checkDone(); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-done:
				if code != http.StatusInternalServerError {
					t.Fatalf("unexpected HTTP %d", code)
				}
			case <-time.After(3 * time.Second):
				t.Fatalf("client stalled: handler returned=%t deadline=%t", p.returned.Load(), p.expired.Load())
			}
			if !p.returned.Load() || p.bound.Load() == nil || p.bound.Load().task.State() != transfer.Cancelled {
				t.Fatal("handler did not interrupt cancelled upload")
			}
			if when == "unsupported" {
				if !closing {
					t.Fatal("deadline unavailable but connection reusable")
				}
			} else if !p.expired.Load() {
				t.Fatal("missing read deadline")
			}
			if when == "blocked-read" {
				if p.reads < 2 || !os.IsTimeout(p.ingestErr) {
					t.Fatal("deadline did not interrupt next read")
				}
			} else if p.reads != 0 || !errors.Is(p.ingestErr, transfer.ErrCancelled) {
				t.Fatal("expected Task.Wait to reject before body read")
			}
			for _, dir := range []string{cfg.ReceiveDir, cache.Root()} {
				if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
					t.Fatal("partial data left behind")
				}
			}
			res, err := client.Do(request("GET", "clipboard", nil))
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			data, err := io.ReadAll(res.Body)
			if err != nil || res.StatusCode != 200 || string(data) != "synthetic" {
				t.Fatal("clipboard pull failed")
			}
		})
	}
}
