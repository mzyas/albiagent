package tui

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/tools"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

func TestARequestTooLongForItsCardCanBeReadInFull(t *testing.T) {
	numbered := func(n int, format string) string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf(format, i)
		}
		return strings.Join(out, "\n")
	}
	call := func(name string, input map[string]any) provider.ScriptStep {
		return provider.ScriptStep{ToolCalls: []provider.ScriptedToolCall{{Name: name, Input: input}}}
	}
	h := setupTuiHarness(t, []provider.ScriptStep{
		call("run_command", map[string]any{"command": "echo FIRST-MARKER\n" + numbered(30, "echo step %d") + "\necho LAST-MARKER"}),
		call("run_command", map[string]any{"command": "echo WIDE-START " + strings.Repeat("x", 2400) + " ; echo WIDE-END"}),
		call("edit_file", map[string]any{"path": "README.md", "old_string": numbered(12, "OLD-%d;"), "new_string": numbered(12, "NEW-%d;")}),
		call("remote_search", map[string]any{"query": strings.Repeat("q", 3000) + " ARGS-END"}),
		call("run_command", map[string]any{"command": "echo SHORT"}),
		{Text: "All answered."},
	}, nil)
	// A tool the approval box has no special layout for.
	if err := h.managed.Session.SetTools(append(tools.BuiltinTools(), &core.Tool{
		Name:        "remote_search",
		Description: "searches",
		Risk:        core.RiskExec,
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"query": map[string]any{"type": "string"}}},
		Run: func(context.Context, map[string]any, core.ToolContext) (types.ToolOutput, error) {
			return types.ToolOutput{Text: "ok"}, nil
		},
	})); err != nil {
		t.Fatal(err)
	}
	h.terminal.Resize(90, 24)

	var mu sync.Mutex
	var controller TuiController
	doneCh := make(chan error, 1)
	ctx := t.Context()
	go func() {
		doneCh <- RunTui(ctx, TuiOptions{
			Manager:          h.manager,
			Secrets:          h.secrets,
			InitialSessionID: h.managed.ID,
			Terminal:         h.terminal,
			OnReady: func(c TuiController) {
				mu.Lock()
				controller = c
				mu.Unlock()
			},
		})
	}()
	waitUntil(t, "controller ready", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return controller != nil
	})
	screen := func() string { return screenOf(h.terminal.Output()) }
	h.terminal.EmitData("go\r")
	for _, markers := range [][]string{
		{"echo FIRST-MARKER", "echo step 29", "echo LAST-MARKER"},
		{"WIDE-START", "WIDE-END"},
		{"- OLD-0;", "- OLD-11;", "+ NEW-0;", "+ NEW-11;"},
		{"ARGS-END"},
	} {
		last := markers[len(markers)-1]
		waitUntil(t, "the card of the request with "+last, func() bool {
			return h.managed.Session.PendingApprovals() == 1 && strings.Contains(screen(), "needs you") && strings.Contains(screen(), "v shows the whole request")
		})
		if !strings.Contains(screen(), "[a] Allow") || strings.Contains(screen(), last) {
			t.Fatalf("%s: the card has no keys, or nothing to leave out:\n%s", last, screen())
		}
		h.terminal.EmitData("v")
		waitUntil(t, "the whole request", func() bool { return strings.Contains(screen(), "more lines below") })
		read := screen()
		for range 10 {
			before := screen()
			h.terminal.EmitData("\x1b[6~")
			time.Sleep(20 * time.Millisecond)
			if screen() != before {
				read += screen()
			}
		}
		for _, m := range markers {
			if !strings.Contains(read, m) {
				t.Fatalf("%q cannot be read:\n%s", m, read)
			}
		}
		if !strings.Contains(screen(), "[d] Deny") {
			t.Fatalf("no keys next to the whole request:\n%s", screen())
		}
		h.terminal.EmitData("d")
	}

	waitUntil(t, "short request", func() bool {
		return strings.Contains(screen(), "echo SHORT") && strings.Contains(screen(), "[a] Allow")
	})
	if strings.Contains(screen(), "whole request") {
		t.Fatalf("a request that fits is all in its card:\n%s", screen())
	}
	h.terminal.EmitData("d")
	waitUntil(t, "turn finished", func() bool { return strings.Contains(screen(), "All answered.") })

	h.terminal.EmitData("/exit\r")
	select {
	case err := <-doneCh:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("TUI did not exit")
	}
}
