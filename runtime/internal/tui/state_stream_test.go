package tui

import (
	"runtime"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/core"
)

func TestApplyEventStreamsOntoSnapshotDraft(t *testing.T) {
	s := &TuiChatState{}
	ApplySnapshot(s, core.Snapshot{Status: "running", Live: &core.LiveDraft{Text: "Hel", Reasoning: "th"}})
	for _, ev := range []core.KernelEvent{
		{Type: core.EventReasoningDelta, Text: "ink"},
		{Type: core.EventTextDelta, Text: "lo"},
		{Type: core.EventTextDelta, Text: ", world"},
	} {
		ApplyEvent(s, ev)
	}
	item := lastChatItem(s)
	if item == nil || item.Text != "Hello, world" || item.Reasoning != "think" {
		t.Fatalf("live item = %+v, want text %q reasoning %q", item, "Hello, world", "think")
	}

	// A draft replaced from outside the event stream is the new base for later deltas.
	item.Text = "Reset"
	ApplyEvent(s, core.KernelEvent{Type: core.EventTextDelta, Text: "!"})
	if item.Text != "Reset!" {
		t.Fatalf("text after replacement = %q, want %q", item.Text, "Reset!")
	}
}

// `item.Text += delta` copies everything streamed so far on every delta: 20k deltas of 16 bytes
// would allocate ~3.2 GB.
func TestApplyEventTextAccumulationIsLinear(t *testing.T) {
	const deltas = 20_000
	piece := strings.Repeat("x", 16)
	s := &TuiChatState{}

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for range deltas {
		ApplyEvent(s, core.KernelEvent{Type: core.EventTextDelta, Text: piece})
	}
	runtime.ReadMemStats(&after)

	if got := lastChatItem(s).Text; len(got) != deltas*len(piece) {
		t.Fatalf("accumulated %d bytes, want %d", len(got), deltas*len(piece))
	}
	const limit = 64 << 20
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > limit {
		t.Fatalf("applying %d deltas allocated %d MB, want < %d MB (quadratic accumulation?)",
			deltas, allocated>>20, limit>>20)
	}
}
