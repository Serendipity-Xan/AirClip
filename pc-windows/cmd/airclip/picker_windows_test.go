package main

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf16"
)

func TestPickerStableNumberAndOfflineID(t *testing.T) {
	rows := []pickerRow{
		{ID: "online-b", Label: "手机 · B", Number: 9, Online: true},
		{ID: "offline-a", Label: "手机 · A", Number: 1},
	}
	p := newPickerSnapshot(rows, true)
	rows[0], rows[1] = rows[1], rows[0]
	for _, tc := range []struct {
		key  uintptr
		id   string
		line string
	}{
		{'1', "offline-a", "Ctrl+1     离线     手机 · A"},
		{'9', "online-b", "Ctrl+9     在线     手机 · B"},
		{0x61, "offline-a", "Ctrl+1     离线     手机 · A"},
	} {
		i := p.shortcut(tc.key, 0, true, false)
		id, remember := p.result(i, true)
		if id != tc.id || !remember || !strings.Contains(p.line(i), tc.line) {
			t.Errorf("key %x: row=%d id=%q remember=%v", tc.key, i, id, remember)
		}
	}
}

func TestPickerNoImplicitSelection(t *testing.T) {
	p := newPickerSnapshot([]pickerRow{{ID: "A", Number: 1}, {ID: "B", Number: 2}, {ID: "C", Number: 2}, {ID: "D", Number: 10}}, true)
	for _, tc := range []struct {
		key, flags  uintptr
		ctrl, other bool
	}{
		{'1', 0, false, false}, {'1', 0, true, true}, {'1', 1 << 30, true, false},
		{'0', 0, true, false}, {'2', 0, true, false}, {'3', 0, true, false},
		{0x1b, 0, true, false}, {0x0d, 0, true, false},
	} {
		if i := p.shortcut(tc.key, tc.flags, tc.ctrl, tc.other); i != -1 {
			t.Errorf("%+v unexpectedly chose row %d", tc, i)
		}
	}
	for _, i := range []int{-1, len(p.rows)} {
		if id, remember := p.result(i, true); id != "" || remember {
			t.Errorf("invalid row %d: %q %v", i, id, remember)
		}
	}
}

func TestPickerMoreRowsAndOptionalDefault(t *testing.T) {
	rows := make([]pickerRow, 24)
	for i := range rows {
		rows[i] = pickerRow{ID: fmt.Sprintf("fake-%d", i), Number: i + 1}
	}
	for _, allow := range []bool{true, false} {
		p := newPickerSnapshot(rows, allow)
		for _, checked := range []bool{false, true} {
			if id, remember := p.result(23, checked); id != "fake-23" || remember != (checked && allow) {
				t.Errorf("allow=%v checked=%v: %q %v", allow, checked, id, remember)
			}
		}
		data := pickerTemplate("测试", len(rows), allow)
		if data[8] != pickerTemplate("测试", 9, allow)[8] {
			t.Error("dialog grew beyond nine visible rows")
		}
		if strings.Contains(string(utf16.Decode(data)), pickerDefaultText) != allow || (data[4] == 3) != allow {
			t.Errorf("unexpected radio visibility: allow=%v", allow)
		}
	}
}

func TestPickerRejectsConcurrentRequest(t *testing.T) {
	pickerGate.Lock()
	defer pickerGate.Unlock()
	if id, remember := showPeerPicker("测试", []pickerRow{{ID: "fake", Number: 1}}, true); id != "" || remember {
		t.Errorf("concurrent request: %q %v", id, remember)
	}
}
