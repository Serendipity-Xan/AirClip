package api

import (
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"airclip/server/internal/protocol"
)

func TestStoragePermitScopeExpiryAndLimit(t *testing.T) {
	var permits storagePermits
	req := httptest.NewRequest("POST", "/", nil)
	req.Header.Set("Authorization", "Bearer group-a")
	meta := protocol.TransferMeta{FromDeviceID: "a", ToDeviceID: "b", BatchID: "item", BatchTotal: 1}
	scope := storageScopeFor(req, meta)
	ticket := permits.issue(scope, allowStorage)
	req.Header.Set("Authorization", "Bearer group-b")
	if permits.consume(ticket, storageScopeFor(req, meta)) != noPermit || permits.consume(ticket, scope) != noPermit {
		t.Fatal("cross-group attempt must fail and exhaust the ticket")
	}
	for i := 0; i < maxStoragePermits; i++ {
		ticket = permits.issue(scope, allowStorage)
		if len(ticket) != 64 {
			t.Fatal("unexpected ticket length")
		}
	}
	if permits.issue(scope, allowStorage) != "" {
		t.Fatal("issued past capacity")
	}
	permits.pending[ticket] = storagePermit{scope: scope, permission: allowStorage, expires: time.Now().Add(-time.Second)}
	fresh := permits.issue(scope, allowStorage)
	if fresh == "" || len(permits.pending) != maxStoragePermits {
		t.Fatal("expired ticket did not free capacity")
	}
	permits.pending[fresh] = storagePermit{scope: scope, permission: allowStorage, expires: time.Now()}
	if permits.consume(fresh, scope) != noPermit {
		t.Fatal("accepted expired ticket")
	}
}

func TestStoragePermitConcurrentConsumption(t *testing.T) {
	var permits storagePermits
	scope := storageScope{index: 1, total: 2}
	ticket := permits.issue(scope, allowStorage)
	var wg sync.WaitGroup
	var count atomic.Int32
	for range 32 {
		wg.Go(func() {
			if permits.consume(ticket, scope) == allowStorage {
				count.Add(1)
			}
		})
	}
	wg.Wait()
	if count.Load() != 1 {
		t.Fatalf("consumed %d times", count.Load())
	}
}
