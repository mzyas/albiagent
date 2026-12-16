package tui

import (
	"runtime"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/types"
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

// request_end comes before the step's assistant_end: were it to settle the answer, assistant_end would add it again.
func TestApplyEventLeavesTheStreamingAnswerAloneOnRequestEvents(t *testing.T) {
	s := &TuiChatState{}
	for _, ev := range []core.KernelEvent{
		{Type: core.EventRequestStart, ID: "r1"},
		{Type: core.EventTextDelta, Text: "Hello"},
		{Type: core.EventRequestFirstToken, ID: "r1"},
		{Type: core.EventRequestEnd, ID: "r1"},
	} {
		ApplyEvent(s, ev)
	}
	if item := lastChatItem(s); len(s.Items) != 1 || item.Text != "Hello" || !item.Live {
		t.Fatalf("items = %+v, want the one answer, still streaming", s.Items)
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

// Live tool output is trimmed to its end on every update; converting it to runes each time would
// allocate ~360 MB here.
func TestApplyEventLiveToolOutputKeepsATail(t *testing.T) {
	s := &TuiChatState{}
	ApplyEvent(s, core.KernelEvent{Type: core.EventToolCall, ID: "t1", Name: "run_command"})
	ApplyEvent(s, core.KernelEvent{Type: core.EventToolUpdate, ID: "t1", Text: strings.Repeat("x", maxLiveToolRunes)})

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for range 2000 {
		ApplyEvent(s, core.KernelEvent{Type: core.EventToolUpdate, ID: "t1", Text: "汉\n"})
	}
	runtime.ReadMemStats(&after)

	call := findToolCall(s, "t1")
	if got := []rune(call.Live.Text); len(got) != maxLiveToolRunes || !strings.HasSuffix(call.Live.Text, "汉\n汉\n") {
		t.Fatalf("live output holds %d characters, want the last %d", len(got), maxLiveToolRunes)
	}
	if allocated, limit := after.TotalAlloc-before.TotalAlloc, uint64(150<<20); allocated > limit {
		t.Fatalf("2000 updates allocated %d MB, want < %d MB", allocated>>20, limit>>20)
	}
}

// A compaction keeps some replies whose usage was measured before it, so the context meter starts again from the
// next reply; the other resets show what the replayed log says.
func TestHistoryResetZeroesTheContextMeterOnlyForCompaction(t *testing.T) {
	snap := core.Snapshot{
		Status: "idle",
		Log: []core.LoggedEvent{
			{KernelEvent: core.KernelEvent{Type: core.EventUser, Text: "kept question"}, Seq: 1},
			{KernelEvent: core.KernelEvent{
				Type: core.EventAssistantEnd, Text: "kept answer",
				Usage: types.Usage{InputTokens: 90_000, OutputTokens: 40},
			}, Seq: 2},
		},
	}
	for _, tc := range []struct {
		reason      string
		wantContext int
	}{
		{"compacted", 0},
		{"branched", 90_000},
		{"cleared", 90_000},
	} {
		s := &TuiChatState{}
		ApplyEvent(s, core.KernelEvent{Type: core.EventHistoryReset, ResetReason: tc.reason, Snapshot: &snap})
		if s.Context != tc.wantContext {
			t.Errorf("%s: context = %d, want %d", tc.reason, s.Context, tc.wantContext)
		}
		if s.Usage.Input != 90_000 {
			t.Errorf("%s: the totals are %d, want the replayed 90000", tc.reason, s.Usage.Input)
		}
	}

	s := &TuiChatState{}
	ApplyEvent(s, core.KernelEvent{Type: core.EventHistoryReset, ResetReason: "compacted", Snapshot: &snap})
	ApplyEvent(s, core.KernelEvent{Type: core.EventAssistantEnd, Text: "next", Usage: types.Usage{InputTokens: 4_000}})
	if s.Context != 4_000 {
		t.Fatalf("the next reply should set the meter, got %d", s.Context)
	}
}
