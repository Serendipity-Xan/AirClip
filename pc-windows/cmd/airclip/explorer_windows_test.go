package main

import (
	"fmt"
	"golang.org/x/sys/windows"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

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
