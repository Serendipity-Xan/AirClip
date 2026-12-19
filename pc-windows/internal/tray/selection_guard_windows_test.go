package tray

import (
	"slices"
	"testing"
	"time"
)

// All HWNDs, handles, paths and timestamps here are synthetic. No real
// Explorer, clipboard, keyboard or WinEvent hooks are used by these tests.
func TestShortcutSelectionReads(t *testing.T) {
	pair := []string{"a", "b"}
	for _, tc := range []struct {
		name                   string
		first, second          []string
		switchView, laterInput int
		want                   bool
	}{
		{"single", pair[:1], pair[:1], 0, 0, true},
		{"multi", pair, pair, 0, 0, true},
		{"empty", nil, nil, 0, 0, false},
		{"empty-then-selected", nil, pair, 0, 0, false},
		{"cleared", pair, nil, 0, 0, false},
		{"one-replaced", pair, []string{"a", "c"}, 0, 0, false},
		{"order-changed", pair, []string{"b", "a"}, 0, 0, false},
		{"partial", pair, pair[:1], 0, 0, false},
		{"tab-before-read", pair, pair, 1, 0, false},
		{"tab-during-read", pair, pair, 2, 0, false},
		{"tab-after-read", pair, pair, 3, 0, false},
		{"both-late-reads-agree", pair, pair, 0, 1, false},
		{"input-during-first-read", pair, pair, 0, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			views, inputs, reads := 0, 0, 0
			got := checkedSelection(11, func() uintptr {
				views++
				if views == tc.switchView {
					return 12
				}
				return 11
			}, func() []string {
				reads++
				if reads == 1 {
					return tc.first
				}
				return tc.second
			}, func() bool { inputs++; return inputs != tc.laterInput })
			if tc.want {
				if reads != 2 || !slices.Equal(got, tc.first) {
					t.Fatal("stable selection lost")
				}
			} else if got != nil {
				t.Fatal("unsafe selection returned")
			}
			if (tc.switchView == 1 || tc.laterInput == 1) && reads != 0 {
				t.Fatal("read after invalidation")
			}
		})
	}
	// Simulate a provider mutating its backing storage between enumerations.
	items := []string{"before"}
	calls := 0
	if checkedSelection(4, func() uintptr { return 4 }, func() []string {
		calls++
		if calls == 2 {
			items[0] = "after"
		}
		return items
	}, func() bool { return true }) != nil {
		t.Fatal("first enumeration was not pinned")
	}
}

func TestShortcutSelectionFocusChain(t *testing.T) {
	for _, name := range []string{"folder", "desktop", "address", "rename", "wrong-root", "other-pid", "hidden-tab", "nested-views", "cycle"} {
		t.Run(name, func(t *testing.T) {
			o := selectionOrigin{window: 1, focus: 4, pid: 5, thread: 6, desktop: name == "desktop"}
			nodes := map[uintptr]selectionWindow{
				4: {3, 5, "DirectUIHWND", true},
				3: {2, 5, "SHELLDLL_DefView", true},
				2: {1, 5, "ShellTabWindowClass", true},
			}
			switch name {
			case "desktop":
				nodes[4] = selectionWindow{3, 5, "SysListView32", true}
				nodes[3] = selectionWindow{1, 5, "SHELLDLL_DefView", true}
			case "address":
				nodes[4] = selectionWindow{2, 5, "ComboBoxEx32", true}
			case "rename":
				nodes[4] = selectionWindow{3, 5, "Edit", true}
			case "wrong-root":
				nodes[2] = selectionWindow{8, 5, "ShellTabWindowClass", true}
			case "other-pid":
				nodes[3] = selectionWindow{2, 7, "SHELLDLL_DefView", true}
			case "hidden-tab":
				nodes[2] = selectionWindow{1, 5, "ShellTabWindowClass", false}
			case "nested-views":
				nodes[2] = selectionWindow{1, 5, "SHELLDLL_DefView", true}
			case "cycle":
				nodes[4] = selectionWindow{4, 5, "DirectUIHWND", true}
			}
			got := bindSelectionView(o, func(h uintptr) selectionWindow { return nodes[h] })
			if name == "folder" || name == "desktop" {
				o.view = 3
				if got != o {
					t.Fatal("valid view rejected")
				}
			} else if got != (selectionOrigin{}) {
				t.Fatal("unrelated view accepted")
			}
		})
	}
}

func TestShortcutSelectionClockWrap(t *testing.T) {
	for _, tt := range []struct {
		input, key uint32
		ok         bool
	}{
		{601, 600, false}, {600, 600, true}, {599, 600, true}, {0xfffffff0, 5, true}, {5, 0xfffffff0, false},
	} {
		if inputPrecedesShortcut(tt.input, tt.key) != tt.ok {
			t.Errorf("incorrect input ordering %v", tt)
		}
	}
}

func TestShortcutSelectionOriginAndTransientEvents(t *testing.T) {
	origin := selectionOrigin{window: 1, view: 2, focus: 3, pid: 4, thread: 5}
	r := selectionRequest{origin: origin, hooks: [2]uintptr{9, 10}}
	r.invalidate(8)
	if !r.valid(origin, 0) || r.valid(origin, selectionTimeout) {
		t.Fatal("unexpected validity window")
	}
	for _, edit := range []func(*selectionOrigin){
		func(o *selectionOrigin) { o.window++ }, func(o *selectionOrigin) { o.view++ },
		func(o *selectionOrigin) { o.focus++ }, func(o *selectionOrigin) { o.pid++ },
		func(o *selectionOrigin) { o.thread++ }, func(o *selectionOrigin) { o.desktop = true },
	} {
		other := origin
		edit(&other)
		if r.valid(other, 0) {
			t.Fatal("different origin accepted")
		}
	}
	for i, hook := range r.hooks {
		changed := r
		changed.invalidate(hook)
		if changed.valid(origin, 0) {
			t.Fatal("A -> B -> A was accepted")
		}
		missing := r
		missing.hooks[i] = 0
		if missing.valid(origin, 0) {
			t.Fatal("incomplete event monitoring accepted")
		}
	}
}

func TestShortcutSelectionDispatch(t *testing.T) {
	oldShell, oldOrigin, oldDetach := verifiedShellWindow, currentSelectionOrigin, detachSelectionHook
	t.Cleanup(func() {
		verifiedShellWindow, currentSelectionOrigin, detachSelectionHook = oldShell, oldOrigin, oldDetach
	})
	origin := selectionOrigin{window: 1, view: 2, focus: 3, pid: 4, thread: 5}
	for _, name := range []string{"valid", "empty", "focus-change", "invalid-shell", "selection-event", "capture", "timeout", "late", "config-change", "shutdown", "detach-failed"} {
		t.Run(name, func(t *testing.T) {
			a := NewApp(Callbacks{})
			r := &selectionRequest{origin: origin, started: time.Now(), hooks: [2]uintptr{9, 10}}
			a.shortcuts.selection = r
			verifiedShellWindow = func(h uintptr) bool { return h == 1 && name != "invalid-shell" }
			currentSelectionOrigin = func(uintptr) selectionOrigin {
				if name == "focus-change" {
					return selectionOrigin{}
				}
				return origin
			}
			var detached []uintptr
			detachSelectionHook = func(h uintptr) bool {
				detached = append(detached, h)
				return !(name == "detach-failed" && h == 9 && len(detached) == 1)
			}
			paths := []string{"one", "two"}
			switch name {
			case "empty":
				paths = nil
			case "selection-event":
				r.invalidate(10)
			case "capture":
				a.shortcuts.capture = true
			case "timeout":
				r.started = r.started.Add(-selectionTimeout)
			case "late":
				a.stopSelection()
				a.shortcuts.selection = &selectionRequest{}
			case "config-change":
				a.commitShortcutStage(&shortcutStage{})
			case "shutdown":
				a.cleanupShortcutsOnUIThread()
			}
			if a.acceptSelection(r, paths) != (name == "valid") {
				t.Fatal("wrong dispatch decision")
			}
			if name == "detach-failed" {
				if a.shortcuts.selection != r || !r.changed || r.hooks != [2]uintptr{9, 0} || !a.stopSelection() {
					t.Fatal("unhook failure lost retry state")
				}
			}
			if name == "late" && a.shortcuts.selection == nil {
				t.Fatal("old result canceled a later request")
			}
			if len(detached) < 2 || detached[0] != 9 || detached[1] != 10 {
				t.Fatal("hooks leaked")
			}
			if a.acceptSelection(r, paths) {
				t.Fatal("unexpected or duplicate dispatch")
			}
		})
	}
}
