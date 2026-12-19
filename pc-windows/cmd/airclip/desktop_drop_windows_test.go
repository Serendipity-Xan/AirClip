package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"airclip/pc-windows/internal/config"
	"airclip/pc-windows/internal/protocol"
)

func TestDev18StartupFrame(t *testing.T) {
	for _, tc := range []struct {
		dark       bool
		argb, root string
	}{
		{true, "FF121318", `<html lang="zh-CN" data-startup="native">`},
		{false, "FFFFFFFF", `<html lang="zh-CN" data-startup="native" class="light">`},
	} {
		page := startupDocument("test", tc.dark)
		if startupARGB(tc.dark) != tc.argb || !strings.Contains(page, tc.root) || !strings.Contains(page, "call('firstFrame')") {
			t.Fatalf("initial theme %t", tc.dark)
		}
	}
	for _, tc := range []struct {
		ms   int
		want uintptr
	}{{0, 0}, {299, 0}, {300, 0}, {301, 1}, {375, 127}, {450, 255}, {9000, 255}} {
		if got := startupAlpha(time.Duration(tc.ms) * time.Millisecond); got != tc.want {
			t.Errorf("%dms: alpha=%d", tc.ms, got)
		}
	}
}

func TestDev18DropPositionBridge(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "fixture.json")
	if err := config.SaveToPath(path, config.Config{DeviceID: "fixture", DeviceName: "PC", Token: "test"}); err != nil {
		t.Fatal(err)
	}
	store, err := config.NewStore(path, "")
	if err != nil {
		t.Fatal(err)
	}
	var visible bool
	var last config.DropPosition
	var saves, hides int
	store.OnChange(func(config.Config) { saves++ })
	desk := &desktop{}
	desk.dropPreview.show = func(p config.DropPosition, on bool) {
		visible, last = on, p
		if !on {
			hides++
		}
	}
	handle := desktopHandler(context.Background(), desk, store, root, root, &journal{}, func() []protocol.DeviceInfo { return nil }, nil, nil, nil, nil, nil, func() bool { return false }, nil, nil)
	run := func(state, edge string, n int) any {
		t.Helper()
		r, err := handle(command{Action: "dropPreview", State: state, Value: edge, Mask: n})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	initial := config.DropPosition{Edge: "top", Percent: 50}
	if run("begin", "", 0) != initial || !visible {
		t.Fatal("missing initial preview")
	}
	for _, v := range []int{0, 5, 76, 100} {
		run("move", "top", v)
	}
	if saves != 0 || last.Percent != 100 || !visible {
		t.Fatal("live slider must not rewrite config per tick")
	}
	run("save", "", 0)
	for _, edge := range []string{"left", "bottom", "right", "top"} {
		run("step", edge, 84)
		if last.Edge != edge || last.Percent != 50 || store.Get().DropPosition != last {
			t.Fatal("not centered on switch", last)
		}
		run("step", edge, 0)
		if last.Percent != 0 || store.Get().DropPosition != last {
			t.Fatal("zero lost")
		}
	}
	for _, p := range []config.DropPosition{{Edge: "other", Percent: 0}, {Edge: "left", Percent: -1}, {Edge: "top", Percent: 101}} {
		if _, err := handle(command{Action: "dropPreview", State: "step", Value: p.Edge, Mask: p.Percent}); err == nil {
			t.Fatal("accepted", p)
		}
	}
	run("move", "top", 27)
	run("end", "", 0) // EOF may precede the slider's final change event.
	run("end", "", 0)
	if visible || hides != 1 || saves != 10 {
		t.Fatal(visible, hides, saves)
	}
	if _, err := handle(command{Action: "dropPreview", State: "move", Value: "bottom"}); err == nil || visible {
		t.Fatal("late move reactivated preview")
	}
	want := config.DropPosition{Edge: "top", Percent: 27}
	cfg, err := config.LoadFromPath(store.Path(), "")
	if err != nil || cfg.DropPosition != want {
		t.Fatal(err, cfg.DropPosition)
	}
	v, err := handle(command{Action: "snapshot"})
	if err != nil || v.(objectMap)["dropPosition"] != want {
		t.Fatal("snapshot lost saved position", err)
	}
}
