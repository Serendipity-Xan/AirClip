package sender

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

const (
	v2Init = "/api/v2/relay/init"
	v2Base = "/api/v2/relay/example"
)

type relayTransportFunc func(*http.Request) (*http.Response, error)

func (f relayTransportFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		defer r.Body.Close()
	}
	return f(r)
}

func relayResponse(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

func relayState(next int, done bool) *http.Response {
	return relayResponse(200, fmt.Sprintf(`{"ok":true,"transfer_id":"example","mode":"stream","chunk_size":524288,"next":%d,"done":%t}`, next, done))
}

func relayTestSender(t *testing.T, workers int, handle func(*http.Request) *http.Response) (*Sender, protocol.DeviceInfo) {
	t.Helper()
	cfg := config.Config{DeviceID: "pc", ServerURL: "https://relay.invalid", Token: "test", RelayMaxThreads: workers}
	s := New(func() config.Config { return cfg })
	s.disableP2P = true
	s.relayClient.Transport = relayTransportFunc(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Bearer test" {
			t.Error("missing authorization")
		}
		if r.URL.Path == "/api/v1/relay/control" {
			return relayResponse(200, `{"state":"running"}`), nil
		}
		resp := handle(r)
		if resp == nil {
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			return relayResponse(400, "unexpected"), nil
		}
		return resp, nil
	})
	return s, protocol.DeviceInfo{DeviceID: "phone", Online: true}
}

func relayProgress(batch string) transfer.View {
	for _, v := range transfer.Snapshot() {
		if v.Batch == batch {
			return v
		}
	}
	return transfer.View{}
}

func TestRelayV2WindowHashesAndProgress(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	data := bytes.Repeat([]byte("abc"), (17*MultipartChunkSize)/3+1)
	var batch string
	var active, admitted atomic.Int32
	var mu sync.Mutex
	seen := map[int]bool{}
	wave := make(chan struct{})
	s, peer := relayTestSender(t, 3, func(r *http.Request) *http.Response {
		switch r.URL.Path {
		case v2Init:
			batch = r.Header.Get(protocol.HeaderBatchID)
			if batch == "" || r.Method != "POST" || r.ContentLength != 0 || r.Header.Get(protocol.HeaderSize) != strconv.Itoa(len(data)) || r.Header.Get(protocol.HeaderToID) != "phone" {
				t.Error("incorrect initialization metadata")
			}
			return relayState(0, false)
		case v2Base + "/status":
			v := relayProgress(batch)
			if v.State != transfer.Running || r.URL.Query().Get("after") != strconv.Itoa(int(admitted.Load())) || v.Bytes != int64(admitted.Load())*MultipartChunkSize {
				t.Errorf("progress ahead of acknowledgement: %+v", v)
			}
			mu.Lock()
			defer mu.Unlock()
			if admitted.Load() == 0 && len(seen) == 16 {
				admitted.Store(16)
				return relayState(16, false)
			}
			if len(seen) != 18 {
				t.Errorf("unexpected window size %d", len(seen))
			}
			return relayState(18, true)
		}
		if r.Method != "PUT" {
			return nil
		}
		if n := active.Add(1); n > 3 {
			t.Error("worker budget exceeded")
		}
		defer active.Add(-1)
		idx, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, v2Base+"/chunk/"))
		if err != nil || idx < 0 || idx >= 18 || idx >= int(admitted.Load())+16 {
			t.Error("outside receiver window", idx)
			return relayResponse(400, "bad index")
		}
		mu.Lock()
		if seen[idx] {
			t.Errorf("duplicate PUT %d", idx)
		}
		seen[idx] = true
		if len(seen) == 3 {
			close(wave)
		}
		mu.Unlock()
		select {
		case <-wave:
		case <-ctx.Done():
			t.Error("parallel requests did not overlap")
		}
		chunk, _ := io.ReadAll(r.Body)
		want := data[idx*MultipartChunkSize:min((idx+1)*MultipartChunkSize,len(data))]
		if !bytes.Equal(chunk, want) || r.ContentLength != int64(len(want)) || r.Header.Get("X-AirClip-SHA256") != fmt.Sprintf("%x", sha256.Sum256(want)) {
			t.Error("invalid chunk or hash", idx)
		}
		return relayResponse(200, fmt.Sprintf(`{"ok":true,"next":%d,"done":false}`, admitted.Load()))
	})
	res, err := s.SendImageBytes(ctx, peer, "sample.png", data, protocol.SyncSourceShare)
	if err != nil || res.TransferID != "example" || res.BatchID != batch || res.Bytes != int64(len(data)) || res.Count != 1 {
		t.Fatalf("result %+v, %v", res, err)
	}
}

func TestRelayV2KeepStoredChunksAcrossRetry(t *testing.T) {
	var first, last atomic.Int32
	s, peer := relayTestSender(t, 1, func(r *http.Request) *http.Response {
		switch r.URL.Path {
		case v2Init, v2Base + "/status":
			return relayState(0, false)
		case v2Base + "/chunk/0":
			first.Add(1)
			return relayState(0, false)
		case v2Base + "/chunk/1":
			if last.Add(1) == 1 {
				return relayResponse(503, "busy")
			}
			return relayState(2, true)
		}
		return nil
	})
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	_, err := s.SendImageBytes(ctx, peer, "x", make([]byte, MultipartChunkSize+1), protocol.SyncSourceShare)
	if err != nil || first.Load() != 1 || last.Load() != 2 {
		t.Fatal("unexpected PUT replay", err, first.Load(), last.Load())
	}
}

func TestRelayV2ResumeAfterLostResponse(t *testing.T) {
	var first, last, statuses atomic.Int32
	s, peer := relayTestSender(t, 1, func(r *http.Request) *http.Response {
		switch r.URL.Path {
		case v2Init:
			return relayState(0,false)
		case v2Base + "/chunk/0":
			first.Add(1)
			return relayResponse(503, "busy")
		case v2Base + "/status":
			if statuses.Add(1) == 1 {
				return relayState(1,false)
			}
			return relayState(2,true)
		case v2Base + "/chunk/1":
			last.Add(1)
			return relayResponse(408, "lost final reply")
		}
		return nil
	})
	_, err := s.SendImageBytes(t.Context(), peer, "x", make([]byte,MultipartChunkSize+1), protocol.SyncSourceShare)
	if err != nil || first.Load()!=1 || last.Load()!=1 || statuses.Load()!=2 {
		t.Fatal("retried acknowledged data", err, first.Load(), last.Load(), statuses.Load())
	}
}

func TestRelayV2FallbackOnlyAtNegotiation(t *testing.T) {
	for _, tc := range []struct { name string; code int; body string; inits, pushes int }{
		{"missing",404,"404 page not found",1,2},
		{"method",405,"method not allowed",1,2},
		{"legacy",200,`{"ok":true,"mode":"legacy"}`,2,2},
		{"device missing",404,`{"code":"TARGET_NOT_FOUND","error":"unknown"}`,2,0},
		{"invalid done",200,`{"ok":true,"transfer_id":"example","mode":"stream","chunk_size":524288,"next":0,"done":true}`,2,0},
		{"gone after init",200,"",2,0},
	} {
		t.Run(tc.name,func(t *testing.T) {
			var inits,pushes atomic.Int32
			s,peer := relayTestSender(t,1,func(r *http.Request)*http.Response {
				switch r.URL.Path {
				case v2Init:
					inits.Add(1)
					if tc.code==200 && tc.body=="" {return relayState(0,false)}
					return relayResponse(tc.code,tc.body)
				case v2Base+"/chunk/0",v2Base:
					return relayResponse(404,"404 page not found")
				case "/api/v1/relay/push":
					pushes.Add(1)
					return relayResponse(200,`{"ok":true,"mode":"stream","bytes":1}`)
				}
				return nil
			})
			for range 2 {
				_,err := s.SendImageBytes(t.Context(),peer,"x",[]byte("x"),protocol.SyncSourceShare)
				if (err==nil) != (tc.pushes>0) {t.Fatal("unexpected result",err)}
			}
			if int(inits.Load())!=tc.inits || int(pushes.Load())!=tc.pushes {t.Fatal(inits.Load(),pushes.Load())}
		})
	}
}

func TestRelayV2ReplacedFile(t *testing.T) {
	path:=filepath.Join(t.TempDir(),"test.bin")
	if err:=os.WriteFile(path,[]byte("a"),0600); err!=nil {t.Fatal(err)}
	info,err:=os.Stat(path)
	if err!=nil {t.Fatal(err)}
	var discarded atomic.Bool
	s,peer := relayTestSender(t,1,func(r *http.Request)*http.Response {
		if r.URL.Path==v2Init {
			if os.Rename(path,path+".old")!=nil || os.WriteFile(path,[]byte("b"),0600)!=nil || os.Chtimes(path,info.ModTime(),info.ModTime())!=nil {t.Error("replace failed")}
			return relayState(0,false)
		}
		if r.Method=="DELETE" {discarded.Store(true);return relayResponse(200,"{}")}
		return nil
	})
	_,err=s.SendFiles(t.Context(),peer,[]string{path},protocol.SyncSourceShare)
	if !errors.Is(err,errSourceChanged)|| !discarded.Load() {t.Fatal("source replaced",err,discarded.Load())}
}
