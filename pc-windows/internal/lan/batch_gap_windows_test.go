package lan

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

// Two pinned TLS listeners share one receiver. Close the old path *after*
// acknowledging item six; an attempt to POST item seven there is a failure.
func serveBatchGap(t *testing.T, mux http.Handler) {
	var mu sync.Mutex
	var batch string
	count, polls := 0, 0
	serve := func(old bool) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			push := r.URL.Path == "/api/v1/lan/push"
			if old && count >= 6 {
				if push {
					t.Error("payload sent to stale address")
				}
				panic(http.ErrAbortHandler)
			}
			if count == 6 && r.URL.Path == "/api/v1/lan/control" && strings.HasPrefix(r.Header.Get("X-AirClip-Task"), "gap:") {
				id := r.Header.Get("X-AirClip-Task")
				polls++
				if polls == 1 {
					transfer.Apply([]string{id}, transfer.Paused, true)
				}
				if polls == 2 {
					transfer.Apply([]string{id}, transfer.Running, true)
				}
			}
			if push {
				if count > 0 && r.Header.Get(previousHeader) == "" || count < 99 && r.Header.Get(gapHeader) == "" || count == 6 && polls < 2 {
					t.Error("gap was not negotiated or resumed")
					w.WriteHeader(409)
					return
				}
				if count == 0 {
					batch = r.Header.Get(protocol.HeaderBatchID)
				}
				if batch == "" || r.Header.Get(protocol.HeaderBatchID) != batch || r.Header.Get(protocol.HeaderBatchIndex) != strconv.Itoa(count) || r.Header.Get(protocol.HeaderBatchTotal) != "100" || old != (count < 6) {
					t.Error("wrong batch/index/address")
					w.WriteHeader(409)
					return
				}
				count++
			}
			mux.ServeHTTP(w, r)
		})
	}
	a := httptest.NewTLSServer(serve(true))
	b := httptest.NewTLSServer(serve(false))
	fmt.Println(a.Listener.Addr().String(), b.Listener.Addr().String(), CertFingerprintDER(a.Certificate().Raw))
	_, _ = io.Copy(io.Discard, os.Stdin)
	a.Close()
	b.Close()
	if count != 100 {
		t.Fatalf("published %d", count)
	}
}
