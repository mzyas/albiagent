//go:build unix

package tools

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestAbortingACommandAlsoKillsWhatIgnoresSIGTERM(t *testing.T) {
	// A grandchild that holds the output pipes and ignores SIGTERM, and says which process it is.
	const stubborn = "(trap '' TERM; exec sleep 30) & echo $! > pid"
	for situation, command := range map[string]string{
		"the shell waits for it": stubborn + "; wait",
		"the shell has exited":   stubborn,
	} {
		root := t.TempDir()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = executeShellCommand(ctx, root, command, time.Minute, DefaultMaxCommandBytes, nil)
		}()
		pid := 0
		for deadline := time.Now().Add(5 * time.Second); pid == 0 && time.Now().Before(deadline); {
			time.Sleep(20 * time.Millisecond)
			raw, _ := os.ReadFile(filepath.Join(root, "pid"))
			pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		}
		if pid == 0 {
			t.Fatal("the command did not start")
		}
		time.Sleep(200 * time.Millisecond)
		cancel()
		<-done
		alive := func() bool { return syscall.Kill(pid, 0) == nil }
		for deadline := time.Now().Add(2 * time.Second); alive() && time.Now().Before(deadline); {
			time.Sleep(20 * time.Millisecond)
		}
		if alive() {
			t.Errorf("%s: process %d survived", situation, pid)
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}
