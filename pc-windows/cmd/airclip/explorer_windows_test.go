package main

import (
	"fmt"
	"golang.org/x/sys/windows"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestWebLaunchHandoff(t *testing.T) {
	for _, page := range []string{"::airclip-web-pair::", "::airclip-web-config::"} {
		for _, ready := range []int{1, 3, 0} {
			t.Run(fmt.Sprintf("%s/ready-%d", page, ready), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					attempts, alerts := 0, 0
					forwardLaunch(page, func(paths []string) bool {
						if !slices.Equal(paths, []string{page}) {
							t.Fatalf("wrong page: %v", paths)
						}
						attempts++
						return attempts == ready
					}, func(title, body string, isError bool) {
						if title == "" || body == "" || !isError {
							t.Fatal("missing connection error")
						}
						alerts++
					})
					if ready == 0 {
						if attempts < 2 || attempts > 20 || alerts != 1 {
							t.Fatalf("unavailable tray: attempts=%d alerts=%d", attempts, alerts)
						}
					} else if attempts != ready || alerts != 0 {
						t.Fatalf("ready at %d: attempts=%d alerts=%d", ready, attempts, alerts)
					}
				})
			})
		}
	}
}

var pipeAttempt atomic.Uint64

func TestExplorerHandoff(t *testing.T) {
	// The server lives for the test process. A repeated run must not send
	// the next batch to a listener from a previous invocation in that PID.
	name, _ := windows.UTF16PtrFromString(fmt.Sprintf(`\\.\pipe\AirClip.Test.%d.%d`, os.Getpid(), pipeAttempt.Add(1)))
	ready := make(chan struct{})
	batches := make(chan []string, 2)
	go serveExplorer(name, ready, func(_ string, paths []string) { batches <- paths })
	select {
	case <-ready:
	case <-time.After(2 * time.Second):
		t.Fatal("pipe unavailable")
	}
	for _, paths := range [][]string{{"A 图.png", "two.txt"}, {"B.zip"}} {
		if !forwardToPipe(name, paths) {
			t.Fatal("handoff failed")
		}
		select {
		case got := <-batches:
			if !slices.Equal(got, paths) {
				t.Fatal(got)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("request lost")
		}
	}
}
