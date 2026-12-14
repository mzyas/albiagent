package core

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

// recordEvents collects what sess publishes, for reading once delivered(sess) has returned.
func recordEvents(sess *Session) func() []KernelEvent {
	var mu sync.Mutex
	var got []KernelEvent
	sess.On(func(ev LoggedEvent) {
		mu.Lock()
		got = append(got, ev.KernelEvent)
		mu.Unlock()
	})
	return func() []KernelEvent {
		delivered(sess)
		mu.Lock()
		defer mu.Unlock()
		return append([]KernelEvent(nil), got...)
	}
}

func onlyTypes(evs []KernelEvent, kinds ...KernelEventType) []KernelEvent {
	var out []KernelEvent
	for _, ev := range evs {
		if slices.Contains(kinds, ev.Type) {
			out = append(out, ev)
		}
	}
	return out
}

func TestRequestEventsBracketEachStepBeforeItsAnswer(t *testing.T) {
	sess, _ := compactionSession(t, []provider.ScriptStep{
		{ToolCalls: []provider.ScriptedToolCall{{Name: "lookup", Input: map[string]any{"q": "x"}}}},
		{Text: "done"},
	})
	events := recordEvents(sess)
	if err := sess.Send(context.Background(), "look it up"); err != nil {
		t.Fatal(err)
	}

	got := onlyTypes(events(), EventRequestStart, EventRequestEnd, EventAssistantEnd)
	want := []KernelEventType{
		EventRequestStart, EventRequestEnd, EventAssistantEnd,
		EventRequestStart, EventRequestEnd, EventAssistantEnd,
	}
	if len(got) != len(want) {
		t.Fatalf("got %d events, want %d: %+v", len(got), len(want), got)
	}
	for i, ev := range got {
		if ev.Type != want[i] {
			t.Fatalf("event %d is %s, want %s", i, ev.Type, want[i])
		}
	}
	for i, step := range []int{0, 1} {
		start, end := got[i*3], got[i*3+1]
		if start.ID == "" || start.ID != end.ID {
			t.Fatalf("step %d: start and end ids %q and %q do not match", step, start.ID, end.ID)
		}
		if start.Step != step || end.Step != step || start.Purpose != RequestPurposeStep {
			t.Fatalf("step %d reported as step %d/%d purpose %q", step, start.Step, end.Step, start.Purpose)
		}
		if start.Provider != "scripted" || start.At == 0 {
			t.Fatalf("step %d: start lacks provider or time: %+v", step, start)
		}
		if end.Outcome != RequestOutcomeOK || end.DurationMs < 0 {
			t.Fatalf("step %d: end %+v", step, end)
		}
	}
	if got[1].FirstTokenMs != nil {
		t.Fatalf("a step that streamed nothing reports a first token after %dms", *got[1].FirstTokenMs)
	}
	if got[4].FirstTokenMs == nil {
		t.Fatal("a step that streamed text reports no first token")
	}
}

func TestRequestEndReportsAFailedRequest(t *testing.T) {
	sess, _ := compactionSession(t, []provider.ScriptStep{{Err: errors.New("upstream said no")}})
	events := recordEvents(sess)
	_ = sess.Send(context.Background(), "hi")

	ends := onlyTypes(events(), EventRequestEnd)
	if len(ends) != 1 || ends[0].Outcome != RequestOutcomeError {
		t.Fatalf("want one failed request, got %+v", ends)
	}
	if ends[0].FirstTokenMs != nil {
		t.Fatal("a request that streamed nothing reports a first token")
	}
}

func TestRequestEndReportsAnAbortedRequest(t *testing.T) {
	sess, _ := compactionSession(t, []provider.ScriptStep{{
		DelayFn: func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		},
	}})
	sess.On(func(ev LoggedEvent) {
		if ev.Type == EventRequestStart {
			go sess.Abort()
		}
	})
	events := recordEvents(sess)
	_ = sess.Send(context.Background(), "hi")
	settle(t, sess)

	ends := onlyTypes(events(), EventRequestEnd)
	if len(ends) != 1 || ends[0].Outcome != RequestOutcomeAborted {
		t.Fatalf("want one aborted request, got %+v", ends)
	}
}

func TestCompactionSummaryRequestIsReported(t *testing.T) {
	ctx := context.Background()
	sess, _ := compactionSession(t, []provider.ScriptStep{
		{Text: "a"},
		{Text: "b"},
		{Text: "the summary"},
	})
	for _, text := range []string{"one", "two"} {
		if err := sess.Send(ctx, text); err != nil {
			t.Fatal(err)
		}
	}
	events := recordEvents(sess)
	keep := 1
	if _, err := sess.Compact(ctx, CompactOptions{KeepRecent: &keep}); err != nil {
		t.Fatal(err)
	}

	got := onlyTypes(events(), EventRequestStart, EventRequestEnd)
	if len(got) != 2 || got[0].Purpose != RequestPurposeSummary || got[1].Outcome != RequestOutcomeOK {
		t.Fatalf("want one summary request, got %+v", got)
	}
	var wire map[string]any
	b, err := json.Marshal(got[1])
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &wire); err != nil {
		t.Fatal(err)
	}
	if _, ok := wire["step"]; ok {
		t.Fatalf("a summary request is sent with a step: %s", b)
	}
	if wire["purpose"] != "summary" || wire["outcome"] != "ok" || wire["usage"] == nil {
		t.Fatalf("unexpected wire shape: %s", b)
	}
}

func TestRequestEventsWireShape(t *testing.T) {
	first := int64(42)
	cache := 7
	cases := []struct {
		ev      KernelEvent
		want    []string
		without []string
	}{
		{
			ev:   KernelEvent{Type: EventRequestStart, ID: "r1", Purpose: RequestPurposeStep, Step: 2, Provider: "p", Model: "m", At: 1},
			want: []string{"type", "id", "purpose", "step", "provider", "model", "at"},
		},
		{
			ev: KernelEvent{
				Type: EventRequestEnd, ID: "r1", Purpose: RequestPurposeStep, Step: 2, Outcome: RequestOutcomeOK,
				DurationMs: 900, FirstTokenMs: &first, StopReason: types.StopReasonEndTurn,
				Usage: types.Usage{InputTokens: 10, OutputTokens: 5, CacheReadTokens: &cache},
			},
			want: []string{"type", "id", "purpose", "step", "outcome", "durationMs", "firstTokenMs", "usage", "stopReason"},
		},
		{
			ev:      KernelEvent{Type: EventRequestEnd, ID: "r2", Purpose: RequestPurposeStep, Outcome: RequestOutcomeError, DurationMs: 3},
			want:    []string{"outcome", "durationMs"},
			without: []string{"usage", "stopReason", "firstTokenMs"},
		},
	}
	for _, c := range cases {
		b, err := json.Marshal(c.ev)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		for _, k := range c.want {
			if _, ok := m[k]; !ok {
				t.Fatalf("%s lacks %q: %s", c.ev.Type, k, b)
			}
		}
		for _, k := range c.without {
			if _, ok := m[k]; ok {
				t.Fatalf("%s has %q: %s", c.ev.Type, k, b)
			}
		}
	}
}
