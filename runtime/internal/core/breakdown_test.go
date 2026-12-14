package core

import (
	"context"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/provider"
)

func partsByKey(b ContextBreakdown) map[ContextPartKey]ContextPart {
	out := make(map[ContextPartKey]ContextPart, len(b.Parts))
	for _, p := range b.Parts {
		out[p.Key] = p
	}
	return out
}

func checkAddsUp(t *testing.T, b ContextBreakdown) {
	t.Helper()
	sum := 0
	for _, p := range b.Parts {
		if p.Tokens <= 0 {
			t.Fatalf("an empty part is listed: %+v", p)
		}
		sum += p.Tokens
	}
	if sum != b.Estimated {
		t.Fatalf("parts add up to %d, estimated says %d", sum, b.Estimated)
	}
}

// historyTokens is the history's share of b: everything but the system prompt and the tool definitions.
func historyTokens(b ContextBreakdown) int {
	n := 0
	for _, p := range b.Parts {
		switch p.Key {
		case ContextPartSystem, ContextPartToolPrompts, ContextPartSkills, ContextPartInstructions, ContextPartTools:
		default:
			n += p.Tokens
		}
	}
	return n
}

func TestContextBreakdownSortsTheContextIntoParts(t *testing.T) {
	ctx := context.Background()
	sess, _ := compactionSession(t, []provider.ScriptStep{
		{ToolCalls: []provider.ScriptedToolCall{{ID: "c1", Name: "lookup", Input: map[string]any{"q": "x"}}}},
		{Text: "found it, here is the answer"},
		{Text: "b"},
		{Text: "the summary"},
	})

	empty := sess.ContextBreakdown()
	checkAddsUp(t, empty)
	if parts := partsByKey(empty); parts[ContextPartSystem].Tokens == 0 || parts[ContextPartTools].Tokens == 0 {
		t.Fatalf("a new session has no system prompt or tools: %+v", empty.Parts)
	}
	if historyTokens(empty) != 0 {
		t.Fatalf("a new session has history: %+v", empty.Parts)
	}

	if err := sess.Send(ctx, "look it up"); err != nil {
		t.Fatal(err)
	}
	b := sess.ContextBreakdown()
	checkAddsUp(t, b)
	parts := partsByKey(b)
	for _, key := range []ContextPartKey{ContextPartUser, ContextPartAssistant, ContextPartToolCalls, ContextPartToolResults} {
		if parts[key].Tokens == 0 || parts[key].Count == 0 {
			t.Fatalf("no %s after a turn with a tool call: %+v", key, b.Parts)
		}
	}
	if got, want := historyTokens(b), EstimateTokens(sess.History()); got != want {
		t.Fatalf("the history parts add up to %d, EstimateTokens says %d", got, want)
	}
	if b.Trigger != 0 {
		t.Fatalf("a session without automatic compaction reports a trigger of %d", b.Trigger)
	}

	// Clearing moves the result from toolResults to cleared, as its placeholder.
	sess.mu.Lock()
	sess.clearedCalls = map[string]struct{}{"c1": {}}
	sess.mu.Unlock()
	cleared := partsByKey(sess.ContextBreakdown())
	if cleared[ContextPartCleared].Count != 1 {
		t.Fatalf("the cleared result is not counted as cleared: %+v", cleared)
	}
	if _, ok := cleared[ContextPartToolResults]; ok && cleared[ContextPartToolResults].Count != 0 {
		t.Fatalf("the cleared result is still counted in full: %+v", cleared)
	}
	sess.mu.Lock()
	sess.clearedCalls = nil
	sess.mu.Unlock()

	if err := sess.Send(ctx, "and again"); err != nil {
		t.Fatal(err)
	}
	keep := 1
	if _, err := sess.Compact(ctx, CompactOptions{KeepRecent: &keep}); err != nil {
		t.Fatal(err)
	}
	after := sess.ContextBreakdown()
	checkAddsUp(t, after)
	if partsByKey(after)[ContextPartSummary].Count != 1 {
		t.Fatalf("no summary after compacting: %+v", after.Parts)
	}
}

func TestContextBreakdownReportsTheCompactionTrigger(t *testing.T) {
	sp := provider.NewScriptedProvider(nil)
	sess, err := NewSession(SessionOptions{
		Providers:   makeTestRegistry(sp),
		Provider:    "scripted",
		AutoCompact: &AutoCompactOptions{MaxContextTokens: 5000},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Dispose(context.Background()) })
	if got := sess.ContextBreakdown().Trigger; got != 5000 {
		t.Fatalf("trigger %d, want 5000", got)
	}
}
