package tui

import (
	"io"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestDetectColorEnabled(t *testing.T) {
	for _, tc := range []struct {
		noColor, forceColor string
		want                bool
	}{
		{noColor: "1", forceColor: "1", want: false},
		{noColor: "", forceColor: "1", want: true}, // an empty NO_COLOR does not count
		{noColor: "", forceColor: "0", want: false},
	} {
		t.Setenv("NO_COLOR", tc.noColor)
		t.Setenv("FORCE_COLOR", tc.forceColor)
		t.Setenv("TERM", "dumb") // so that FORCE_COLOR=0 means no, whatever stdout is
		if got := DetectColorEnabled(); got != tc.want {
			t.Fatalf("NO_COLOR=%q FORCE_COLOR=%q: got %v", tc.noColor, tc.forceColor, got)
		}
	}
}

func TestSplitValidUTF8Prefix(t *testing.T) {
	for _, tc := range []struct {
		name, in, valid, rest string
		atEOF                 bool
	}{
		{name: "empty"},
		{name: "ascii", in: "abc", valid: "abc"},
		{name: "whole characters", in: "é中😀", valid: "é中😀"},
		{name: "one byte of two", in: "a\xc3", valid: "a", rest: "\xc3"},
		{name: "two bytes of three", in: "a\xe4\xb8", valid: "a", rest: "\xe4\xb8"},
		{name: "three bytes of four", in: "\xf0\x9f\x98", rest: "\xf0\x9f\x98"},
		{name: "partial at end of input", in: "a\xe4\xb8", valid: "a\xe4\xb8", atEOF: true},
		// Bytes that can never become a character are passed on, not held forever.
		{name: "invalid byte", in: "a\xff", valid: "a\xff"},
		{name: "stray continuation bytes", in: "\x80\x80\x80\x80", valid: "\x80\x80\x80\x80"},
	} {
		valid, rest := splitValidUTF8Prefix([]byte(tc.in), tc.atEOF)
		if string(valid) != tc.valid || string(rest) != tc.rest {
			t.Fatalf("%s: got %q + %q, want %q + %q", tc.name, valid, rest, tc.valid, tc.rest)
		}
	}
}

// pipedTerminal is an OSTerminalIO on pipes: the test types into input and reads the screen from output.
func pipedTerminal(t *testing.T) (terminal *OSTerminalIO, input, output *os.File) {
	t.Helper()
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, f := range []*os.File{inW, inR, outR, outW} {
			_ = f.Close()
		}
	})
	terminal = NewOSTerminalIO()
	terminal.stdin, terminal.stdout = inR, outW
	return terminal, inW, outR
}

func receive(t *testing.T, chunks <-chan string) string {
	t.Helper()
	select {
	case chunk := <-chunks:
		return chunk
	case <-time.After(5 * time.Second):
		t.Fatal("no input arrived")
		return ""
	}
}

// receiveText joins chunks until they are as long as want.
func receiveText(t *testing.T, chunks <-chan string, want string) {
	t.Helper()
	var got strings.Builder
	for got.Len() < len(want) {
		chunk := receive(t, chunks)
		if !utf8.ValidString(chunk) {
			t.Fatalf("a chunk cuts a character in two: %q", chunk)
		}
		got.WriteString(chunk)
	}
	if got.String() != want {
		t.Fatalf("got %q, want %q", got.String(), want)
	}
}

func TestOSTerminalIOWithoutATerminal(t *testing.T) {
	terminal, _, output := pipedTerminal(t)
	if terminal.IsTTY() || terminal.Columns() != 80 || terminal.Rows() != 24 {
		t.Fatalf("pipes: tty=%v size=%dx%d", terminal.IsTTY(), terminal.Columns(), terminal.Rows())
	}
	// Raw mode has nothing to change on a pipe, and entering or leaving it twice is harmless.
	for _, raw := range []bool{true, true, false, false} {
		terminal.SetRawMode(raw)
	}
	terminal.Write("")
	terminal.Write("one\ntwo")
	_ = terminal.stdout.Close()
	written, err := io.ReadAll(output)
	if err != nil || string(written) != "one\ntwo" {
		t.Fatalf("got %q err=%v", written, err)
	}
}

func TestOSTerminalIOInput(t *testing.T) {
	terminal, input, _ := pipedTerminal(t)
	first, second := make(chan string, 16), make(chan string, 16)
	terminal.Resume()
	stopFirst := terminal.OnData(func(chunk string) { first <- chunk })
	stopSecond := terminal.OnData(func(chunk string) { second <- chunk })
	defer stopSecond()
	send := func(s string) {
		t.Helper()
		if _, err := io.WriteString(input, s); err != nil {
			t.Fatal(err)
		}
	}

	// A character split between two reads is delivered whole.
	send("a\xe4\xb8")
	receiveText(t, first, "a")
	receiveText(t, second, "a")
	send("\xad")
	receiveText(t, first, "中")
	receiveText(t, second, "中")

	stopFirst()
	send("b")
	receiveText(t, second, "b")
	if len(first) != 0 {
		t.Fatalf("a removed listener still gets input: %q", <-first)
	}

	// What is left of a character when the input ends is passed on, not dropped.
	send("\xe4")
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	if got := receive(t, second); got != "\xe4" {
		t.Fatalf("got %q", got)
	}
}

func TestOSTerminalIOResizeListeners(t *testing.T) {
	terminal, _, _ := pipedTerminal(t)
	var first, second int
	stopFirst := terminal.OnResize(func() { first++ })
	stopSecond := terminal.OnResize(func() { second++ })
	watching := func() bool {
		terminal.resizeMu.Lock()
		defer terminal.resizeMu.Unlock()
		return terminal.resizeStop != nil
	}
	terminal.emitResize()
	stopFirst()
	stopFirst()
	if !watching() {
		t.Fatal("the watcher stopped while a listener was left")
	}
	terminal.emitResize()
	stopSecond()
	if watching() {
		t.Fatal("the watcher outlived its last listener")
	}
	terminal.emitResize()
	if first != 1 || second != 2 {
		t.Fatalf("got %d and %d calls", first, second)
	}
}
