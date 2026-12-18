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
}

// A step that only calls tools has no text to stream, so the start of the call has to count as the first token:
// the time the model spends writing a long call is not time spent waiting for it.
func TestFirstTokenIsReportedOnceWithTheStartOfTheAnswer(t *testing.T) {
	sess, _ := compactionSession(t, []provider.ScriptStep{
		{ToolCalls: []provider.ScriptedToolCall{
			{Name: "lookup", Input: map[string]any{"q": "x"}},
			{Name: "lookup", Input: map[string]any{"q": "y"}},
		}},
		{Reasoning: "hm", Text: "done"},
	})
	events := recordEvents(sess)
	if err := sess.Send(context.Background(), "look it up"); err != nil {
		t.Fatal(err)
	}

	got := onlyTypes(events(), EventRequestStart, EventRequestFirstToken, EventReasoningDelta, EventTextDelta, EventRequestEnd)
	var kinds []KernelEventType
	for _, ev := range got {
		kinds = append(kinds, ev.Type)
	}
	want := []KernelEventType{
		EventRequestStart, EventRequestFirstToken, EventRequestEnd,
		EventRequestStart, EventReasoningDelta, EventRequestFirstToken, EventTextDelta, EventRequestEnd,
	}
	if !slices.Equal(kinds, want) {
		t.Fatalf("got %v, want %v", kinds, want)
	}
	if got[1].ID != got[0].ID || got[1].FirstTokenMs == nil || *got[1].FirstTokenMs != *got[2].FirstTokenMs {
		t.Fatalf("the first token %+v does not match its request %+v", got[1], got[2])
	}
}

func TestSnapshotTellsTheStepOfTheRunningTurn(t *testing.T) {
	var sess *Session
	var during []*int
	look := func(context.Context) error {
		during = append(during, sess.Snapshot().Step)
		return nil
	}
	sess, _ = compactionSession(t, []provider.ScriptStep{
		{DelayFn: look, ToolCalls: []provider.ScriptedToolCall{{Name: "lookup", Input: map[string]any{"q": "x"}}}},
		{DelayFn: look, Text: "done"},
	})
	if err := sess.Send(context.Background(), "look it up"); err != nil {
		t.Fatal(err)
	}
	if len(during) != 2 || during[0] == nil || *during[0] != 0 || during[1] == nil || *during[1] != 1 {
		t.Fatalf("the steps while the model ran were %v, want 0 and 1", during)
	}
	if step := sess.Snapshot().Step; step != nil {
		t.Fatalf("an idle session is at step %d", *step)
	}
}

// A queued message starts the next turn without the session going idle in between, so no status event tells the
// two turns apart.
func TestStepOfATurnDoesNotCarryOverToAFollowUp(t *testing.T) {
	var sess *Session
	sess, _ = compactionSession(t, []provider.ScriptStep{
		{ToolCalls: []provider.ScriptedToolCall{{Name: "lookup", Input: map[string]any{"q": "x"}}}},
		{Text: "done", DelayFn: func(context.Context) error {
			_, err := sess.FollowUp("and then")
			return err
		}},
		{Text: "second turn"},
	})
	var atStart []*int
	sess.mu.Lock()
	sess.hooks = append(sess.hooks, hookEntry{hook: SessionHooks{
		BeforeTurn: func(context.Context, BeforeTurnContext) (*BeforeTurnResult, error) {
			atStart = append(atStart, sess.Snapshot().Step)
			return nil, nil
		},
	}})
	sess.mu.Unlock()
	if err := sess.Send(context.Background(), "look it up"); err != nil {
		t.Fatal(err)
	}
	if len(atStart) != 2 {
		t.Fatalf("%d turns ran, want 2", len(atStart))
	}
	for i, step := range atStart {
		if step != nil {
			t.Fatalf("turn %d starts at step %d, before it has made a request", i+1, *step)
		}
	}
}

func requestIDs(snap Snapshot) []string {
	var ids []string
	for _, ev := range snap.Requests {
		if ev.Type == EventRequestEnd {
			ids = append(ids, ev.ID)
		}
	}
	return ids
}

// The log is rebuilt from the history on a compaction and bounded in length; requests are in neither way part of
// the conversation.
func TestRequestsOutliveACompactionAndStayOutOfTheLog(t *testing.T) {
	ctx := context.Background()
	sess, _ := compactionSession(t, []provider.ScriptStep{{Text: "a"}, {Text: "b"}, {Text: "the summary"}})
	for _, text := range []string{"one", "two"} {
		if err := sess.Send(ctx, text); err != nil {
			t.Fatal(err)
		}
	}
	before := requestIDs(sess.Snapshot())
	if len(before) != 2 {
		t.Fatalf("want two requests, got %v", before)
	}
	events := recordEvents(sess)
	keep := 1
	if _, err := sess.Compact(ctx, CompactOptions{KeepRecent: &keep}); err != nil {
		t.Fatal(err)
	}

	snap := sess.Snapshot()
	after := requestIDs(snap)
	if len(after) != 3 || !slices.Equal(after[:2], before) {
		t.Fatalf("requests after the compaction: %v, want %v and the summary", after, before)
	}
	for _, ev := range snap.Log {
		if IsRequestEvent(ev.Type) {
			t.Fatalf("%s is in the log", ev.Type)
		}
	}
	resets := onlyTypes(events(), EventHistoryReset)
	if len(resets) != 1 || !slices.Equal(requestIDs(*resets[0].Snapshot), after) {
		t.Fatal("the reset's snapshot lacks the requests")
	}
}

func TestRequestLogIsBoundedAndTheTotalsAreNot(t *testing.T) {
	const sent = maxRequestLog // three events each, so most of them fall out
	steps := make([]provider.ScriptStep, sent)
	for i := range steps {
		steps[i] = provider.ScriptStep{Text: "ok"}
	}
	steps[sent-1] = provider.ScriptStep{Err: errors.New("upstream said no")}
	sess, _ := compactionSession(t, steps)
	for range sent {
		_ = sess.Send(context.Background(), "hi")
	}

	log := sess.Snapshot().Requests
	if len(log) != maxRequestLog {
		t.Fatalf("the snapshot has %d request events, want %d", len(log), maxRequestLog)
	}
	last := log[len(log)-1]
	if last.Type != EventRequestEnd || last.Totals == nil {
		t.Fatalf("the last event is %+v, want an end with totals", last.KernelEvent)
	}
	if last.Totals.Requests != sent || last.Totals.Failed != 1 || last.Totals.Aborted != 0 || last.Totals.Answered != sent-1 {
		t.Fatalf("unexpected totals: %+v", *last.Totals)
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
	if ends[0].Totals.Aborted != 1 || ends[0].Totals.Failed != 0 {
		t.Fatalf("stopping a turn counts as a failure: %+v", *ends[0].Totals)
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
				Usage:  types.Usage{InputTokens: 10, OutputTokens: 5, CacheReadTokens: &cache},
				Totals: &RequestTotals{Requests: 1},
			},
			want: []string{"type", "id", "purpose", "step", "outcome", "durationMs", "firstTokenMs", "usage", "stopReason", "totals"},
		},
		{
			ev:   KernelEvent{Type: EventRequestFirstToken, ID: "r1", FirstTokenMs: &first},
			want: []string{"type", "id", "firstTokenMs"},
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
