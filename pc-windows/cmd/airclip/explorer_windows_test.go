package main

import (
	"fmt"
	"golang.org/x/sys/windows"
	"os"
	"slices"
	"testing"
	"time"
)

func TestExplorerHandoff(t *testing.T) {
	name, _ := windows.UTF16PtrFromString(fmt.Sprintf(`\\.\pipe\AirClip.Test.%d`, os.Getpid()))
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
