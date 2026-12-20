package main

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func takeNotice(t *testing.T, d *desktop) sendNoticeTarget {
	t.Helper()
	// Exercise the same JSON shape as the snapshot bridge.
	data, err := json.Marshal(objectMap{"page": d.takePage()})
	if err != nil {
		t.Fatal(err)
	}
	var snapshot struct {
		Page struct{ SendNotice *sendNoticeTarget }
	}
	if err := json.Unmarshal(data, &snapshot); err != nil || snapshot.Page.SendNotice == nil {
		t.Fatal("not a structured send notice")
	}
	return *snapshot.Page.SendNotice
}

func TestWindowsSendNoticeNavigation(t *testing.T) {
	ctx := context.Background()
	d := &desktop{active: true} // No process, OS integration or real configuration.
	for _, want := range []sendNoticeTarget{
		{Group: 3, Batch: "batch", DeliveryID: "delivery"},
		{WaitID: "1"}, {DraftID: "draft"}, {DeliveryID: "delivery"},
		{Group: 42, History: []string{"first", "second"}},
		{Batch: "picker"}, // IDs never become ordinary page commands.
	} {
		d.open(ctx, "picker")
		d.openSendNotice(ctx, want)
		if got := takeNotice(t, d); !reflect.DeepEqual(got, want) || d.takePage() != "" {
			t.Fatal("notice lost or repeated")
		}
	}
	history := []string{"chosen"}
	d.openSendNotice(ctx, sendNoticeTarget{Batch: "old"})
	d.openSendNotice(ctx, sendNoticeTarget{History: history})
	history[0] = "other"
	if got := takeNotice(t, d); !reflect.DeepEqual(got, sendNoticeTarget{History: []string{"chosen"}}) {
		t.Fatal("stale click or mutated filter")
	}
	d.openSendNotice(ctx, sendNoticeTarget{Batch: "old"})
	d.open(ctx, "live")
	if d.takePage() != "live" || d.takePage() != "" {
		t.Fatal("taskbar must open all transfers without a leftover filter")
	}
}

func TestWindowsSendNoticeNavigationInvalid(t *testing.T) {
	d := &desktop{active: true}
	for _, target := range []sendNoticeTarget{
		{}, {Batch: " "}, {DraftID: "\xff"}, {DeliveryID: "abc\x00"},
		{History: []string{"valid", ""}}, {WaitID: strings.Repeat("x", 257)},
		{History: strings.Fields(strings.Repeat("x ", 257))},
	} {
		d.openSendNotice(context.Background(), target)
		if !reflect.DeepEqual(takeNotice(t, d), sendNoticeTarget{}) {
			t.Fatal("invalid filter passed to desktop")
		}
	}
}

func TestTaskbarWakeKeepsLatestNavigation(t *testing.T) {
	ctx := context.Background()
	d := &desktop{active: true, wakeLive: make(chan struct{}, 1)}
	d.open(ctx, "home")
	if len(d.wakeLive) != 0 {
		t.Fatal("unexpected taskbar wake")
	}
	for range 20 {
		d.open(ctx, "live")
	}
	if len(d.wakeLive) != 1 {
		t.Fatal("repeated clicks must coalesce without blocking")
	}
	d.openSendNotice(ctx, sendNoticeTarget{Batch: "newer"})
	<-d.wakeLive
	if got := takeNotice(t, d); got.Batch != "newer" || d.takePage() != "" {
		t.Fatal("wake must not replay a stale live request")
	}
	d.open(ctx, "live")
	if len(d.wakeLive) != 1 || d.takePage() != "live" || d.takePage() != "" {
		t.Fatal("next click must wake again and navigate once")
	}
}

func TestWindowsSendNoticeNavigationConcurrent(t *testing.T) {
	d := &desktop{active: true}
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() { d.openSendNotice(context.Background(), sendNoticeTarget{Batch: "batch"}) })
		wg.Go(func() { d.open(context.Background(), "live") })
		wg.Go(func() { d.takePage() })
	}
	wg.Wait()
	d.open(context.Background(), "live")
	if d.takePage() != "live" || d.takePage() != "" {
		t.Fatal("stale navigation request")
	}
}
