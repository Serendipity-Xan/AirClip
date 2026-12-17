package relay_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/relay"
	"airclip/pc-windows/internal/sender"
)

type verifyRelay struct {
	digest   [32]byte
	count    atomic.Int32
	wantV2   bool
	received chan struct{}
}

func (v *verifyRelay) Ingest(m protocol.TransferMeta, body io.Reader) (int64, error) {
	h := sha256.New()
	n, err := io.Copy(h, body)
	if err == nil && (!bytes.Equal(h.Sum(nil), v.digest[:]) || n != m.Size || (m.RelayV == 2) != v.wantV2) {
		err = fmt.Errorf("invalid v2 delivery (%d/%d)", n, m.Size)
	}
	if err == nil {
		v.count.Add(1)
		select {
		case v.received <- struct{}{}:
		default:
		}
	}
	return n, err
}

// The real server runs with an ephemeral data directory and local-only listener.
// Drop a PUT and a GET after the first window is in flight, then lose the final ACK reply.
func TestRelayEndToEnd(t *testing.T) {
	runRelay(t, true, true)
}

// Only the downstream response bodies are paced. This isolates the single
// download stream bottleneck without claiming to model any actual ISP.
func TestRelayConstrainedDownload(t *testing.T) {
	for _, v2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("v2=%v", v2), func(t *testing.T) { runRelay(t, v2, false) })
	}
}

// Count payload at the local proxy, excluding HTTP overhead. Concurrent retries
// may overlap. Attribute only the extension of a chunk's high-water mark to
// unique bytes, regardless of which request reads that range first.
type countedChunk struct {
	io.ReadCloser
	total, duplicate, prefix *atomic.Int64
	read                     int64
}

func (p *countedChunk) Read(b []byte) (int, error) {
	n, err := p.ReadCloser.Read(b)
	p.total.Add(int64(n))
	p.read += int64(n)
	for {
		old := p.prefix.Load()
		if old >= p.read {
			p.duplicate.Add(int64(n))
			break
		}
		if p.prefix.CompareAndSwap(old, p.read) {
			p.duplicate.Add(int64(n) - (p.read - old))
			break
		}
	}
	return n, err
}

type pacedBody struct{ io.ReadCloser }

func (p pacedBody) Read(b []byte) (int, error) {
	n, err := p.ReadCloser.Read(b)
	if n > 0 {
		time.Sleep(time.Duration(n) * time.Second / (4 << 20))
	}
	return n, err
}

func runRelay(t *testing.T, v2, interrupt bool) {
	exe := os.Getenv("AIRCLIP_RELAY_TEST")
	if exe == "" {
		t.Skip("set AIRCLIP_RELAY_TEST to locally built server")
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	root := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DeviceName = "receiver"
	cfg.SendLANOnly = false
	cmd := exec.CommandContext(ctx, exe, "-listen", addr, "-data-dir", filepath.Join(root, "data"), "-base-path", "/test")
	cmd.Env = append(os.Environ(), "AIRCLIP_TOKEN="+cfg.Token)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); cmd.Wait() }()
	u, _ := url.Parse("http://" + addr)
	proxy := httputil.NewSingleHostReverseProxy(u)
	var pu, ge, ack atomic.Bool
	var first atomic.Int32
	var upload, download, repeated, reread atomic.Int64
	var puts, gets [49]atomic.Int64
	count := func(path string, body io.ReadCloser, total, duplicate *atomic.Int64, prefix []atomic.Int64) io.ReadCloser {
		_, raw, _ := strings.Cut(path, "/chunk/")
		var index int
		if _, err := fmt.Sscanf(raw, "%d", &index); err != nil || index < 0 || index >= len(prefix) {
			t.Errorf("unexpected chunk %q", raw)
			return body
		}
		return &countedChunk{ReadCloser: body, total: total, duplicate: duplicate, prefix: &prefix[index]}
	}
	proxy.ModifyResponse = func(r *http.Response) error {
		if interrupt && r.Request.Method == "GET" && r.StatusCode == http.StatusOK && strings.Contains(r.Request.URL.Path, "/chunk/") {
			r.Body = count(r.Request.URL.Path, r.Body, &download, &reread, gets[:])
		}
		if !interrupt && r.Request.Method == "GET" && (strings.Contains(r.Request.URL.Path, "/pull/") || strings.Contains(r.Request.URL.Path, "/chunk/")) {
			r.Body = pacedBody{r.Body}
		}
		if interrupt && strings.HasSuffix(r.Request.URL.Path, "/ack") && r.Request.URL.Query().Get("next") == "49" && ack.CompareAndSwap(false, true) {
			r.Body.Close()
			return fmt.Errorf("test: lost final ACK")
		}
		return nil
	}
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !v2 && strings.HasSuffix(r.URL.Path, "/ws") {
			r.Header.Del("X-AirClip-Relay")
		}
		if !interrupt {
			proxy.ServeHTTP(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/chunk/0") && r.Method == "PUT" {
			first.Add(1)
		}
		if (strings.HasSuffix(r.URL.Path, "/chunk/25") && r.Method == "PUT" && pu.CompareAndSwap(false, true)) || (strings.HasSuffix(r.URL.Path, "/chunk/18") && r.Method == "GET" && ge.CompareAndSwap(false, true)) {
			http.Error(w, "synthetic network interruption", http.StatusServiceUnavailable)
			return
		}
		if r.Method == "PUT" && strings.Contains(r.URL.Path, "/chunk/") {
			r.Body = count(r.URL.Path, r.Body, &upload, &repeated, puts[:])
		}
		proxy.ServeHTTP(w, r)
	}))
	defer local.Close()
	cfg.ServerURL = local.URL + "/test"
	data := make([]byte, (24<<20)+13)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "sample.bin")
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	dst := &verifyRelay{digest: sha256.Sum256(data), wantV2: v2, received: make(chan struct{}, 1)}
	client := relay.NewClient(relay.Options{GetConfig: func() config.Config { return cfg }, GetLANAddrs: func() []string { return nil }, Ingestor: dst, Logf: t.Logf})
	client.Start(ctx)
	defer client.Close()
	for !client.Status().Connected {
		select {
		case <-ctx.Done():
			t.Fatal("receiver not connected")
		case <-time.After(25 * time.Millisecond):
		}
	}
	src := cfg
	src.DeviceID = config.GenerateDeviceID()
	src.DeviceName = "sender"
	if interrupt {
		checkRouteRoundTrip(t, ctx, src, cfg)
	}
	src.SetRoute(cfg.DeviceID, config.Relay, "")
	send := sender.New(func() config.Config { return src })
	start := time.Now()
	res, err := send.SendFiles(ctx, protocol.DeviceInfo{DeviceID: cfg.DeviceID, Name: cfg.DeviceName, Online: true}, []string{file}, protocol.SyncSourceShare)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-dst.received:
	case <-ctx.Done():
		t.Fatal("file not delivered")
	}
	elapsed := time.Since(start)
	if interrupt {
		for i := range puts {
			want := min(int64(512<<10), int64(len(data)-i*(512<<10)))
			if puts[i].Load() != want || gets[i].Load() != want {
				t.Errorf("incomplete chunk %d", i)
			}
		}
		t.Logf("stream V2 SHA256=%x PUT=%d GET=%d repeated PUT=%d repeated GET=%d", dst.digest, upload.Load(), download.Load(), repeated.Load(), reread.Load())
		if upload.Load()-repeated.Load() != int64(len(data)) || download.Load()-reread.Load() != int64(len(data)) {
			t.Error("unexpected unique bytes")
		}
	}
	if res.Mode != "stream" || res.Bytes != int64(len(data)) || dst.count.Load() != 1 || interrupt && (first.Load() != 1 || !ge.Load() || !pu.Load() || !ack.Load()) {
		t.Fatalf("result %+v count=%d first=%d get=%v put=%v ack=%v", res, dst.count.Load(), first.Load(), ge.Load(), pu.Load(), ack.Load())
	}
	t.Logf("v2=%v interruptions=%v %d verified bytes once in %v (%.2f MiB/s)", v2, interrupt, res.Bytes, elapsed, float64(res.Bytes)/(1<<20)/elapsed.Seconds())
}

func checkRouteRoundTrip(t *testing.T, ctx context.Context, a, b config.Config) {
	store := func(c config.Config) *config.Store {
		s, err := config.NewStore(filepath.Join(t.TempDir(), "config.json"), "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.Update(func(target *config.Config) { *target = c }); err != nil {
			t.Fatal(err)
		}
		return s
	}
	x, y := store(a), store(b)
	for _, mask := range []int{config.Local, config.Direct | config.Relay, config.Relay} {
		id := y.Get().DeviceID
		if _, err := x.Update(func(c *config.Config) { c.SetRoute(id, mask, "") }); err != nil {
			t.Fatal(err)
		}
		for _, s := range []*config.Store{x, y, y, x} {
			if err := s.SyncRoutes(ctx); err != nil {
				t.Fatal(err)
			}
		}
		if y.Get().Allowed(x.Get().DeviceID) != mask || x.Get().Routes[id].Pending() {
			t.Fatalf("route did not converge to %d", mask)
		}
		x, y = y, x
	}
	t.Log("route sync converged in both directions through the server")
}
