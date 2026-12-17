package lan

import (
	"bufio"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

// Signal from inside Body.Read, after the handler has already passed Task.Wait.
type blockedLANBody struct {
	io.ReadCloser
	started chan struct{}
	result  chan error
}

func (b *blockedLANBody) Read(p []byte) (int, error) {
	if b.started == nil {
		return b.ReadCloser.Read(p)
	}
	close(b.started)
	b.started = nil
	n, err := b.ReadCloser.Read(p)
	b.result <- err
	return n, err
}

func TestLANLongPauseBlockedRead(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodPut} {
		for _, action := range []string{"resume", "stall", "cancel"} {
			t.Run(method+"/"+action, func(t *testing.T) {
				t.Parallel()
				testLANBlockedRead(t, method, action)
			})
		}
	}
}

func testLANBlockedRead(t *testing.T, method, action string) {
	cfg := config.DefaultConfig()
	in := &fakeIngestor{}
	s := &Server{getConfig: func() config.Config { return cfg }, ingestor: in, mpSessions: map[string]*lanMultipartSession{}}
	idle := defaultMultipartIdleTimeout
	if action != "resume" || os.Getenv("AIRCLIP_TEST_LONG_PAUSE") != "1" {
		idle = 300 * time.Millisecond
		if action == "cancel" {
			idle = 10 * time.Second
		}
	}
	s.mpIdleTimeout = idle
	batch := "pause-" + method + "-" + action
	const payload = "lan-resume"
	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set(protocol.HeaderFromID, "sender")
	req.Header.Set(protocol.HeaderToID, cfg.DeviceID)
	req.Header.Set(protocol.HeaderBatchID, batch)
	req.Header.Set(protocol.HeaderKind, protocol.KindFile)
	req.Header.Set(protocol.HeaderSize, fmt.Sprint(len(payload)))
	var sess *lanMultipartSession
	if method == http.MethodPut {
		cache := &fakeCachedIngestor{dir: t.TempDir()}
		s.ingestor = cache
		w := httptest.NewRecorder()
		s.handleMultipartInit(w, req)
		for _, session := range s.mpSessions {
			sess = session
		}
		if sess == nil {
			t.Fatal(w.Body.String())
		}
		defer sess.abortAndRemove()
	}
	started, result := make(chan struct{}), make(chan error, 1)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = &blockedLANBody{r.Body, started, result}
		if sess != nil {
			s.handleMultipartChunk(w, r, sess.id, 0)
		} else {
			s.handlePush(w, r)
		}
	}))
	defer server.Close()
	conn, err := tls.Dial("tcp", server.Listener.Addr().String(), server.Client().Transport.(*http.Transport).TLSClientConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	hold := idle + min(idle, 3*time.Second)
	if err := conn.SetDeadline(time.Now().Add(hold + 5*time.Second)); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(conn, "%s / HTTP/1.1\r\nHost: localhost\r\nContent-Length: %d\r\n", method, len(payload))
	if err := req.Header.Write(conn); err != nil {
		t.Fatal(err)
	}
	fmt.Fprint(conn, "\r\n")
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("handler did not start reading")
	}
	control := func(state string) {
		t.Helper()
		ctl := httptest.NewRequest("POST", "/api/v1/lan/control", nil)
		ctl.Header.Set(protocol.HeaderFromID, "sender")
		ctl.Header.Set("X-AirClip-Task", transfer.Key(batch, 0))
		ctl.Header.Set("X-AirClip-State", state)
		w := httptest.NewRecorder()
		transfer.LANControl(w, ctl)
		s.SweepMultipart() // Same ordering as the authenticated control endpoint.
		if w.Code != 200 {
			t.Fatalf("control returned %d", w.Code)
		}
	}
	defer transfer.Control([]string{transfer.Key(batch, 0)}, transfer.Cancelled)
	if action != "stall" {
		control(transfer.Paused)
	}
	if action == "cancel" {
		control(transfer.Cancelled)
	}
	if action != "resume" {
		select {
		case err := <-result:
			if !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatalf("expected deadline to unblock %s read, got %v", action, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s read still blocked", action)
		}
		return
	}
	tick := time.NewTicker(min(idle/3, 30*time.Second))
	defer tick.Stop()
	release := time.After(hold)
wait:
	for {
		select {
		case err := <-result:
			t.Fatalf("read ended during pause: %v", err)
		case <-tick.C:
			control(transfer.Paused)
		case <-release:
			break wait
		}
	}
	control(transfer.Running)
	if _, err := io.WriteString(conn, payload); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatal(resp.Status)
	}
	server.Close()
	got := in.lastBody
	if sess != nil {
		got, err = os.ReadFile(sess.filePath)
	}
	if err != nil || string(got) != payload {
		t.Fatalf("resumed bytes %q, err %v", got, err)
	}
}
