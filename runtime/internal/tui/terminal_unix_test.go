//go:build unix

package tui

import (
	"io"
	"os"
	"syscall"
	"testing"
	"time"
)

func TestFormatTerminalWrite(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		raw      bool
	}{
		{in: "a\nb", want: "a\nb"},
		{in: "a\nb", want: "a\r\nb", raw: true},
		{in: "a\r\nb", want: "a\r\nb", raw: true},
		{in: "\n\n", want: "\r\n\r\n", raw: true},
		{in: "plain", want: "plain", raw: true},
	} {
		if got := formatTerminalWrite(tc.in, tc.raw); got != tc.want {
			t.Fatalf("raw=%v %q: got %q, want %q", tc.raw, tc.in, got, tc.want)
		}
	}
}

// Raw mode turns off the terminal's own newline translation, so writes have to do it.
func TestOSTerminalIOWritesCRLFInRawMode(t *testing.T) {
	terminal, _, output := pipedTerminal(t)
	terminal.SetRawMode(true)
	terminal.Write("a\nb")
	terminal.SetRawMode(false)
	terminal.Write("c\nd")
	_ = terminal.stdout.Close()
	written, err := io.ReadAll(output)
	if err != nil || string(written) != "a\r\nbc\nd" {
		t.Fatalf("got %q err=%v", written, err)
	}
}

func TestOSTerminalIOHearsSIGWINCH(t *testing.T) {
	terminal, _, _ := pipedTerminal(t)
	resized := make(chan struct{}, 1)
	stop := terminal.OnResize(func() {
		select {
		case resized <- struct{}{}:
		default:
		}
	})
	defer stop()
	deadline := time.After(5 * time.Second)
	for {
		// Sent again and again: the watcher subscribes on its own goroutine.
		if err := syscall.Kill(os.Getpid(), syscall.SIGWINCH); err != nil {
			t.Fatal(err)
		}
		select {
		case <-resized:
			return
		case <-time.After(10 * time.Millisecond):
		case <-deadline:
			t.Fatal("no resize was reported")
		}
	}
}
