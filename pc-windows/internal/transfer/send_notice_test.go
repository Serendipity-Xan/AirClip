package transfer

import (
	"slices"
	"testing"
)

func TestSendNoticeTaskScope(t *testing.T) {
	a := Begin(t.Name(), 0, 1, "a", "peer", 1, true)
	b := Begin(t.Name(), 0, 1, "b", "peer", 1, true)
	defer a.Release()
	defer b.Release()
	var got []bool
	a.ObserveReconnect(func(retrying bool) {
		_ = a.View() // callbacks must not hold the registry lock
		got = append(got, retrying)
	})
	b.ReportReconnect(true)
	b.Finish(true)
	a.Note("等待局域网恢复，下一项尚未发送")
	a.Control(Paused)
	a.Control(Running)
	a.ReportReconnect(false)
	if len(got) != 0 {
		t.Fatal(got)
	}
	for _, v := range []bool{true, true, false, false, true} {
		a.ReportReconnect(v)
	}
	a.Finish(false)
	a.ReportReconnect(false)
	if !slices.Equal(got, []bool{true, false, true}) {
		t.Fatal(got)
	}
}
