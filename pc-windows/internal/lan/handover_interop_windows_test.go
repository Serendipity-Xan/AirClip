package lan

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// Two TLS listeners, same receiver and certificate. The old path drops its
// first successful PUT response, then stays down for the rest of the test.
func serveLANHandover(t *testing.T, mux http.Handler) {
	var down atomic.Bool
	var inits, lookups, completes, puts, bytes atomic.Int64
	var seen sync.Map
	handler := func(old bool) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if old && down.Load() {
				panic(http.ErrAbortHandler)
			}
			switch {
			case strings.HasSuffix(r.URL.Path, "/init"):
				inits.Add(1)
			case strings.HasSuffix(r.URL.Path, "/receipt"):
				if !old {
					lookups.Add(1)
				}
			case strings.HasSuffix(r.URL.Path, "/complete"):
				if old {
					t.Error("stale completion")
				}
				completes.Add(1)
			case r.Method == "PUT":
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, r)
				if rec.Code != 200 {
					t.Errorf("PUT status %d", rec.Code)
					w.WriteHeader(rec.Code)
					return
				}
				if _, prior := seen.LoadOrStore(r.URL.Path, true); prior {
					t.Error("acknowledged part was replayed")
				}
				puts.Add(1)
				bytes.Add(r.ContentLength)
				if old && down.CompareAndSwap(false, true) {
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(rec.Code)
				_, _ = w.Write(rec.Body.Bytes())
				return
			}
			mux.ServeHTTP(w, r)
		})
	}
	old := httptest.NewTLSServer(handler(true))
	defer old.Close()
	next := httptest.NewTLSServer(handler(false))
	defer next.Close()
	fmt.Println(old.Listener.Addr().String(), next.Listener.Addr().String(), CertFingerprintDER(old.Certificate().Raw))
	_, _ = io.Copy(io.Discard, os.Stdin)
	if !down.Load() || inits.Load() != 1 || lookups.Load() < 1 || completes.Load() != 1 {
		t.Fatal("incomplete handover")
	}
	fmt.Println(puts.Load(), bytes.Load(), inits.Load(), completes.Load())
}
