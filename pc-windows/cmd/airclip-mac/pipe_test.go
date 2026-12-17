package main

import (
	"bufio"
	"io"
	"strings"
	"testing"
)

func TestPipeFramingAndMemory(t *testing.T) {
	text := strings.Repeat("苹果", 1<<16)
	r := bufio.NewReaderSize(strings.NewReader(`{"op":"send","text":"`+text+`"}`+"\n"+`{"op":"send","auto":1}`+"\n"+`{"op":"refresh"}`+"\n"), 65536)
	for _, op := range []string{"send", "", "refresh"} {
		cmd, err := readCommand(r, 1<<20)
		if err != nil || cmd.Op != op || (op == "send" && cmd.Text != text) || r.Size() != 65536 {
			t.Fatal("bad command boundary or buffer retained")
		}
	}
	if _, err := readCommand(r, 1<<20); err != io.EOF {
		t.Fatal("missing clean EOF")
	}
	for _, test := range []struct {
		line string
		want error
	}{{"truncated", io.ErrUnexpectedEOF}, {text, bufio.ErrTooLong}} {
		if _, err := readCommand(bufio.NewReader(strings.NewReader(test.line)), 64); err != test.want {
			t.Fatalf("bad framing error: %v", err)
		}
	}
}
