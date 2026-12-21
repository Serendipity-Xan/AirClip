package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/png"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
)

// Runs the actual Kotlin responder and Go desktop helper over a disposable
// Go server. Only the OS clipboard source and AppKit sink are synthetic.
func TestDesktopToAndroid(t *testing.T) {
	cp := os.Getenv("AIRCLIP_ANDROID_TEST_CP")
	if cp == "" {
		t.Skip("set AIRCLIP_ANDROID_TEST_CP to Android JVM test runtime classpath")
	}
	s := newMacRelayServer(t)
	a, out := testEngine(t)
	registerPhone(t, s, "and-default")
	isolatedPeer(t, a, s.token, s.base, "and-chosen", config.Relay)
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 21, 8))); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tmp := t.TempDir()
	cmd := exec.CommandContext(ctx, "java", "-XX:-UsePerfData", "-Duser.home="+tmp, "-Djava.io.tmpdir="+tmp, "-Dfile.encoding=UTF-8", "-cp", cp, "com.airclip.airclip.DesktopPullPeer", s.base)
	cmd.Stdin = strings.NewReader(s.token + "\n" + base64.StdEncoding.EncodeToString(img.Bytes()) + "\n")
	var log bytes.Buffer
	cmd.Stderr = &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		if cmd.ProcessState == nil {
			_ = cmd.Wait()
		}
		if t.Failed() {
			t.Log(strings.ReplaceAll(log.String(), s.token, "[redacted]"))
		}
	}()
	networkEventually(t, "JVM Android peer online", func() bool { a.peerMu.Lock(); defer a.peerMu.Unlock(); return a.netState.devices["and-chosen"].Online })
	for i, tc := range []struct {
		kind string
		body []byte
	}{{"text", []byte("手机 + text\n")}, {"image", img.Bytes()}, {"error", nil}} {
		a.peerMu.Lock()
		req := command{Op: "pullPhone", ID: fmt.Sprint(i), Target: "and-chosen", PullKey: a.pullChoices["and-chosen"].key, Session: a.netState.session, GroupEpoch: a.groupEpoch}
		a.peerMu.Unlock()
		a.pullPhone(req)
		var e event
		for e["event"] != "phoneClipboard" {
			select {
			case e = <-out:
				if e["event"] == "error" || e["event"] == "read" {
					t.Fatalf("unexpected event %v", e["event"])
				}
			case <-ctx.Done():
				t.Fatal("timed out waiting for clipboard response")
			}
		}
		if e["id"] != req.ID || e["target"] != req.Target || e["kind"] != tc.kind {
			t.Fatalf("response %d kind=%v message=%v", i, e["kind"], e["message"])
		}
		if tc.body == nil {
			if e["body"] != nil {
				t.Fatal("unfocused phone returned content")
			}
		} else if e["body"] != base64.StdEncoding.EncodeToString(tc.body) {
			t.Fatal("content mismatch")
		}
		t.Logf("Kotlin -> Go %s, %d bytes", tc.kind, len(tc.body))
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}
