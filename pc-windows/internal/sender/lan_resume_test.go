//go:build windows || darwin

package sender

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
	"airclip/pc-windows/internal/transfer"
)

const resumePing = `{"ok":true,"device_id":"peer","receipt_version":1,"resume_version":1}`
const resumeRoot = "/api/v1/lan/multipart/"

func partialFixture(f TrackedFile, id, bits string, chunk int) string {
	return fmt.Sprintf(`{"ok":true,"state":"partial","from_id":"local","to_id":"peer","batch_id":"%s","batch_index":2,"batch_total":4,"bytes":%d,"sha256":"%s","transfer_id":"%s","chunk_size":%d,"chunk_count":%d,"received":"%s"}`, trackedBatch, f.Info.Size(), f.Digest, id, chunk, 1+(f.Info.Size()-1)/int64(chunk), bits)
}

func TestWindowsLANResumeMissing(t *testing.T) {
	const chunk = 3 << 20
	data := make([]byte, 4*chunk+1)
	for i := range data {
		data[i] = byte(1 + i/chunk)
	}
	f := trackedSample(t, 2, data)
	f.Resume = true
	for _, bits := range []string{"0b", "1f", "removal"} {
		t.Run(bits, func(t *testing.T) {
			var gets, rotations, commits atomic.Int32
			var sent atomic.Int64
			var task atomic.Pointer[transfer.Task]
			s, p := trackedLoopback(t, resumePing, func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/lan/receipt", "POST " + resumeRoot + "old/resume":
					h := r.Header
					if len(body) != 0 || r.URL.RawQuery != "" || h.Get(protocol.HeaderFromName) != "" || h.Get(protocol.HeaderFilename) != "" || h.Get(receiptHeader) != "1" || h.Get(digestHeader) != f.Digest || h.Get(protocol.HeaderFromID) != "local" || h.Get(protocol.HeaderToID) != "peer" || h.Get(protocol.HeaderBatchID) != trackedBatch || h.Get(protocol.HeaderBatchIndex) != "2" || h.Get(protocol.HeaderBatchTotal) != "4" || h.Get(protocol.HeaderSize) != strconv.Itoa(len(data)) {
						t.Error("invalid resume headers")
					}
					if r.Method == "GET" {
						n := gets.Add(1)
						body := partialFixture(f, "old", "03", chunk)
						if bits == "removal" {
							if h.Get("X-AirClip-Removal-Pause") != "" {
								t.Error("leaked pause on query")
							}
							body = strings.TrimSuffix(body, "}") + fmt.Sprintf(`,"removal_pause_id":"%032x"}`, n)
						}
						io.WriteString(w, body)
						return
					}
					if gets.Load() != 2 || rotations.Add(1) != 1 {
						t.Error("missing fresh GET or repeated resume")
					}
					bitmap := bits
					if bits == "removal" {
						bitmap = "0b"
						if h.Get("X-AirClip-Removal-Pause") != fmt.Sprintf("%032x", 2) {
							t.Error("rotation missing current pause")
						}
					}
					io.WriteString(w, partialFixture(f, "new", bitmap, chunk))
				case "PUT " + resumeRoot + "new/2", "PUT " + resumeRoot + "new/4":
					i, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, resumeRoot+"new/"))
					if bits == "1f" || !bytes.Equal(body, data[i*chunk:min(len(data), (i+1)*chunk)]) || task.Load().View().Bytes < 3*chunk {
						t.Error("incorrect missing bytes or progress")
					}
					sent.Add(int64(len(body)))
					fmt.Fprintf(w, `{"ok":true,"chunk_index":%d,"bytes":%d}`, i, len(body))
				case "POST " + resumeRoot + "new/complete":
					if task.Load().View().Bytes != f.Info.Size() || commits.Add(1) != 1 {
						t.Error("incomplete progress or replay")
					}
					fmt.Fprintf(w, `{"ok":true,"transfer_id":"new","mode":"lan","bytes":%d}`, len(data))
				default:
					t.Errorf("unexpected route %s", r.URL.Path)
				}
			})
			done, partial, err := s.InspectLANReceipt(t.Context(), p, trackedBatch, 2, 4, f.Info.Size(), f.Digest)
			if err != nil || done || partial == nil || partial.ReceivedBytes != 2*chunk || rotations.Load() != 0 {
				t.Fatalf("inspect: %v %v %v", done, partial, err)
			}
			fresh := New(s.getConfig)
			fresh.OnTask = func(v *transfer.Task, _, _ string) { task.Store(v) }
			marks := ""
			res, err := fresh.SendTrackedLAN(t.Context(), p, trackedBatch, 4, []TrackedFile{f}, func(i int, state string) error { marks += state; return nil })
			want := int64(chunk + 1)
			if bits == "1f" {
				want = 0
			}
			if err != nil || res.Count != 1 || res.Bytes != f.Info.Size() || res.TransferID != "new" || marks != "delivered" || sent.Load() != want || commits.Load() != 1 || rotations.Load() != 1 {
				t.Fatalf("marks=%s bytes=%d err=%v", marks, sent.Load(), err)
			}
		})
	}
}

func TestWindowsLANResumeBitmap(t *testing.T) {
	const chunk = 256 << 10
	f := trackedSample(t, 2, make([]byte, 8*chunk+1))
	for _, tc := range []struct {
		bits   string
		staged int64
	}{
		{"0000", 0}, {"0001", 1}, {"0101", chunk + 1}, {"ff01", 8*chunk + 1},
		{"ff02", -1}, {"FF01", -1}, {"000", -1}, {"00", -1}, {"000000", -1}, {"zz00", -1},
	} {
		s, p := trackedLoopback(t, resumePing, func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, partialFixture(f, "old", tc.bits, chunk))
		})
		ok, partial, err := s.InspectLANReceipt(t.Context(), p, trackedBatch, 2, 4, f.Info.Size(), f.Digest)
		if ok || (tc.staged < 0 && (partial != nil || err == nil)) || (tc.staged >= 0 && (err != nil || partial == nil || partial.ReceivedBytes != tc.staged)) {
			t.Fatalf("bitmap=%q partial=%v err=%v", tc.bits, partial, err)
		}
	}
	const maxSize = int64(chunk) * 65536
	for _, extra := range []int{0, 64 << 10} {
		s, p := trackedLoopback(t, resumePing, func(w http.ResponseWriter, r *http.Request) {
			body := partialFixture(f, "old", strings.Repeat("ff", 8192), chunk)
			body = strings.Replace(body, `"chunk_count":9`, `"chunk_count":65536`, 1)
			body = strings.Replace(body, strconv.FormatInt(f.Info.Size(), 10), strconv.FormatInt(maxSize, 10), 1)
			io.WriteString(w, body+strings.Repeat(" ", extra))
		})
		_, partial, err := s.InspectLANReceipt(t.Context(), p, trackedBatch, 2, 4, maxSize, f.Digest)
		if extra == 0 && (err != nil || partial == nil || partial.ReceivedBytes != maxSize) || extra > 0 && (err == nil || partial != nil) {
			t.Fatalf("limit test extra=%d err=%v", extra, err)
		}
	}
}

func TestWindowsLANResumeStops(t *testing.T) {
	const chunk = 256 << 10
	f := trackedSample(t, 2, make([]byte, chunk+1))
	f.Resume = true
	for _, mode := range []string{"old-peer", "unknown", "bad-id", "expired", "lost-rotate", "same-id", "lost-bits", "wrong-key", "revoked", "cancelled", "source", "lost-commit", "delivered"} {
		t.Run(mode, func(t *testing.T) {
			ping := resumePing
			if mode == "old-peer" {
				ping = receiptPing
			}
			var get, rotate, complete atomic.Int32
			var revoked atomic.Bool
			s, p := trackedLoopback(t, ping, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/lan/receipt":
					get.Add(1)
					body := partialFixture(f, "old", "01", chunk)
					switch mode {
					case "unknown":
						body = `{"ok":true,"state":"unknown"}`
					case "bad-id":
						body = partialFixture(f, "../bad", "01", chunk)
					case "delivered":
						body = strings.Replace(body, "partial", "delivered", 1)
					}
					io.WriteString(w, body)
				case "POST " + resumeRoot + "old/resume":
					rotate.Add(1)
					body := partialFixture(f, "new", "03", chunk)
					switch mode {
					case "expired":
						w.WriteHeader(404)
						return
					case "lost-rotate":
						panic(http.ErrAbortHandler)
					case "same-id":
						body = partialFixture(f, "old", "03", chunk)
					case "lost-bits":
						body = partialFixture(f, "new", "02", chunk)
					case "wrong-key":
						body = strings.Replace(body, "peer", "peer2", 1)
					case "revoked":
						revoked.Store(true)
					}
					io.WriteString(w, body)
				case "POST " + resumeRoot + "new/complete":
					complete.Add(1)
					panic(http.ErrAbortHandler)
				default:
					t.Error("unexpected fallback or upload")
				}
			})
			cfg := s.getConfig()
			s.getConfig = func() config.Config {
				c := cfg
				if revoked.Load() {
					c.ReceiptEpoch++
				}
				return c
			}
			file := f
			if mode == "source" {
				file.Digest = strings.Repeat("f", 64)
			}
			if mode == "cancelled" {
				s.OnTask = func(task *transfer.Task, _, _ string) { task.Control(transfer.Cancelled) }
			}
			marks := ""
			_, err := s.SendTrackedLAN(t.Context(), p, trackedBatch, 4, []TrackedFile{file}, func(i int, state string) error { marks += state; return nil })
			var wantGet, wantRotate, wantComplete int32 = 1, 1, 0
			wantMark := ""
			switch mode {
			case "cancelled", "source":
				wantGet, wantRotate = 0, 0
				if mode == "cancelled" {
					wantMark = "cancelled"
				}
			case "old-peer", "unknown", "bad-id", "delivered":
				wantRotate = 0
				if mode == "delivered" {
					wantMark = "delivered"
				}
			case "lost-commit":
				wantComplete = 1
			}
			if (err == nil) != (mode == "delivered") || get.Load() != wantGet || rotate.Load() != wantRotate || complete.Load() != wantComplete || marks != wantMark {
				t.Fatalf("get=%d post=%d complete=%d marks=%s err=%v", get.Load(), rotate.Load(), complete.Load(), marks, err)
			}
		})
	}
}
