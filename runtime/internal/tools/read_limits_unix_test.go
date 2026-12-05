//go:build unix

package tools

import (
	"context"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Opening a FIFO waits for a writer, and the file tools cannot be interrupted while they wait.
func TestFileToolsDoNotWaitOnAFIFO(t *testing.T) {
	cwd := makeTempWorkspace(t, nil)
	if err := syscall.Mkfifo(filepath.Join(cwd, "pipe"), 0o600); err != nil {
		t.Skipf("cannot create a FIFO here: %v", err)
	}
	tools := BuiltinTools()
	for _, name := range []string{"read_file", "edit_file"} {
		input := map[string]any{"path": "pipe"}
		if name == "edit_file" {
			input["old_string"], input["new_string"] = "a", "b"
		}
		done := make(chan error, 1)
		go func() {
			_, err := callCodingTool(t, context.Background(), tools, name, input, cwd)
			done <- err
		}()
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), "not a regular file") {
				t.Fatalf("%s on a FIFO: expected a clear refusal, got %v", name, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s is still waiting for a writer on a FIFO", name)
		}
	}
}
