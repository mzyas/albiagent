package core

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

// toolPairs is n tool calls with their results, each result about tokens tokens long.
func toolPairs(n, tokens int) []types.Message {
	var out []types.Message
	for i := range n {
		id := fmt.Sprintf("c%d", i)
		out = append(out, ctxCall(id, "run_command", `{"cmd":"x"}`), ctxResult(id, fmt.Sprintf("out%d:", i)+strings.Repeat("o", tokens*4)))
	}
	return out
}

func TestApplyToolResultClearing(t *testing.T) {
	isErr := true
	withRef := types.Message{Role: "user", Content: []types.ContentPart{{
		Type: "tool_result", CallID: "ref", Content: strings.Repeat("p", 400),
		Parts: []types.ToolResultPart{{Type: "text", Text: "extra"}, {Type: "artifact_ref", ID: "art-1", Summary: "big"}},
	}}}
	failed := types.Message{Role: "user", Content: []types.ContentPart{{Type: "tool_result", CallID: "err", Content: "boom", IsError: &isErr}}}
	msgs := append(toolPairs(2, 300), withRef, failed, ctxText("assistant", "ok"))
	original := make([]types.Message, len(msgs))
	copy(original, msgs)

	got := ApplyToolResultClearing(msgs, map[string]struct{}{"c0": {}, "ref": {}, "err": {}, "unknown": {}})

	if !reflect.DeepEqual(msgs, original) {
		t.Fatal("ApplyToolResultClearing modified its input")
	}
	if len(got) != len(msgs) {
		t.Fatalf("len = %d, want %d", len(got), len(msgs))
	}
	cleared := got[1].Content[0]
	if cleared.Type != "tool_result" || cleared.CallID != "c0" || !strings.Contains(cleared.Content, "cleared") {
		t.Fatalf("c0 not cleared: %+v", cleared)
	}
	if strings.Contains(cleared.Content, "out0") {
		t.Fatalf("the body survived: %q", cleared.Content)
	}
	if got[3].Content[0].Content != msgs[3].Content[0].Content {
		t.Fatal("c1 was not asked to be cleared, but its result changed")
	}
	ref := got[4].Content[0]
	if len(ref.Parts) != 1 || ref.Parts[0].Type != "artifact_ref" || ref.Parts[0].ID != "art-1" {
		t.Fatalf("the artifact reference must survive, other parts must not: %+v", ref.Parts)
	}
	if !strings.Contains(ref.Content, "art-1") || !strings.Contains(ref.Content, "read_artifact") {
		t.Fatalf("the placeholder does not point at the artifact: %q", ref.Content)
	}
	if e := got[5].Content[0]; e.IsError == nil || !*e.IsError || e.CallID != "err" {
		t.Fatalf("a cleared error lost its flag or call id: %+v", e)
	}
	// The call that asked for the result is untouched, so every result still has its call.
	if !reflect.DeepEqual(got[0], msgs[0]) {
		t.Fatalf("the tool call changed: %+v", got[0])
	}
	// Placeholders are a function of the result, so two views are byte for byte equal.
	again := ApplyToolResultClearing(msgs, map[string]struct{}{"c0": {}, "ref": {}, "err": {}})
	if !reflect.DeepEqual(got, again) {
		t.Fatal("clearing is not deterministic")
	}
}

func TestPlanToolResultClearing(t *testing.T) {
	// 10 results of ~500 tokens, then the assistant's next call and the result the model has not seen.
	msgs := append(toolPairs(10, 500), ctxText("assistant", "thinking"), ctxText("user", "go on"))
	pressure := EstimateTokens(msgs)
	trigger := pressure // the context is exactly at the trigger

	t.Run("clears the oldest until it is below the target share", func(t *testing.T) {
		plan := PlanToolResultClearing(msgs, nil, pressure, trigger, ToolClearingOptions{})
		if len(plan.CallIDs) == 0 {
			t.Fatal("nothing planned")
		}
		for i, id := range plan.CallIDs {
			if id != fmt.Sprintf("c%d", i) {
				t.Fatalf("not oldest first: %v", plan.CallIDs)
			}
		}
		if pressure-plan.FreedTokens > trigger/2 {
			t.Fatalf("freed %d of %d, still above half the trigger", plan.FreedTokens, pressure)
		}
		if len(plan.CallIDs) > 10-defaultClearKeepResults {
			t.Fatalf("cleared %d results, which reaches into the newest %d", len(plan.CallIDs), defaultClearKeepResults)
		}
	})

	t.Run("honours keepResults", func(t *testing.T) {
		plan := PlanToolResultClearing(msgs, nil, pressure, trigger, ToolClearingOptions{KeepResults: 9})
		if len(plan.CallIDs) > 1 {
			t.Fatalf("with 9 results kept only one can go, got %v", plan.CallIDs)
		}
	})

	t.Run("skips results that are small", func(t *testing.T) {
		small := append(toolPairs(10, 20), ctxText("assistant", "x"), ctxText("user", "y"))
		plan := PlanToolResultClearing(small, nil, 100_000, 100_000, ToolClearingOptions{})
		if len(plan.CallIDs) != 0 {
			t.Fatalf("cleared results too small to matter: %v", plan.CallIDs)
		}
	})

	t.Run("skips what is cleared already", func(t *testing.T) {
		done := map[string]struct{}{"c0": {}, "c1": {}}
		plan := PlanToolResultClearing(msgs, done, pressure, trigger, ToolClearingOptions{})
		for _, id := range plan.CallIDs {
			if id == "c0" || id == "c1" {
				t.Fatalf("%s is planned twice", id)
			}
		}
	})

	t.Run("does nothing below the target", func(t *testing.T) {
		if plan := PlanToolResultClearing(msgs, nil, trigger/2, trigger, ToolClearingOptions{}); len(plan.CallIDs) != 0 {
			t.Fatalf("planned %v with the context already at the target", plan.CallIDs)
		}
	})

	t.Run("does nothing when disabled or without a trigger", func(t *testing.T) {
		if plan := PlanToolResultClearing(msgs, nil, pressure, trigger, ToolClearingOptions{Disabled: true}); len(plan.CallIDs) != 0 {
			t.Fatal("cleared while disabled")
		}
		if plan := PlanToolResultClearing(msgs, nil, pressure, 0, ToolClearingOptions{}); len(plan.CallIDs) != 0 {
			t.Fatal("cleared without a trigger")
		}
	})

	t.Run("does nothing when it frees too little to be worth the cache", func(t *testing.T) {
		plan := PlanToolResultClearing(msgs, nil, pressure, trigger, ToolClearingOptions{AtLeastTokens: pressure})
		if len(plan.CallIDs) != 0 {
			t.Fatalf("freed less than asked and still cleared: %v", plan.CallIDs)
		}
	})

	t.Run("never touches the results the model has not answered yet", func(t *testing.T) {
		pending := append(toolPairs(10, 500), ctxCall("last", "run_command", `{}`), ctxResult("last", strings.Repeat("l", 4000)))
		plan := PlanToolResultClearing(pending, nil, EstimateTokens(pending), EstimateTokens(pending), ToolClearingOptions{KeepResults: 1})
		for _, id := range plan.CallIDs {
			if id == "last" || id == "c9" {
				t.Fatalf("planned the result the model is about to read: %v", plan.CallIDs)
			}
		}
	})
}

// clearingSession is a session that runs a tool-heavy turn: calls tool calls in a row, each returning a result of
// about tokens tokens, then a final answer.
func clearingSession(t *testing.T, calls, tokens int, auto *AutoCompactOptions) (*Session, *provider.ScriptedProvider) {
	t.Helper()
	var steps []provider.ScriptStep
	for i := range calls {
		steps = append(steps, provider.ScriptStep{ToolCalls: []provider.ScriptedToolCall{{ID: fmt.Sprintf("call-%d", i), Name: "big", Input: map[string]any{}}}})
	}
	steps = append(steps, provider.ScriptStep{Text: "all done"})
	sp := provider.NewScriptedProvider(steps)
	n := 0
	big := &Tool{
		Name:        "big",
		Description: "big output",
		Risk:        RiskRead,
		Run: func(context.Context, map[string]any, ToolContext) (types.ToolOutput, error) {
			n++
			return types.ToolOutput{Text: fmt.Sprintf("result-%d:", n) + strings.Repeat("A", tokens*4)}, nil
		},
	}
	sess, err := NewSession(SessionOptions{
		Providers:   makeTestRegistry(sp),
		Provider:    "scripted",
		Tools:       []*Tool{big},
		AutoCompact: auto,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Dispose(context.Background()) })
	return sess, sp
}

func noticeCount(sess *Session, substr string) int {
	n := 0
	for _, ev := range sess.Snapshot().Log {
		if ev.Type == EventNotice && strings.Contains(ev.Text, substr) {
			n++
		}
	}
	return n
}

func resultText(m types.Message) string {
	for _, p := range m.Content {
		if p.Type == "tool_result" {
			return p.Content
		}
	}
	return ""
}

// toolResults is the tool result texts of a request, oldest first.
func toolResults(req types.TurnRequest) []string {
	var out []string
	for _, m := range req.Messages {
		if m.Role == "user" {
			if text := resultText(m); text != "" {
				out = append(out, text)
			}
		}
	}
	return out
}

func TestAutoCompactClearsOldToolResultsInTheRequestOnly(t *testing.T) {
	ctx := context.Background()
	sess, sp := clearingSession(t, 8, 1000, &AutoCompactOptions{
		MaxContextTokens: 6000,
		Clearing:         ToolClearingOptions{KeepResults: 1},
	})
	if err := sess.Send(ctx, "go"); err != nil {
		t.Fatal(err)
	}
	delivered(sess)

	if got := noticeCount(sess, "Cleared"); got != 1 {
		t.Fatalf("%d clearing notices, want 1 (clearing goes well below the trigger, so it is not repeated at once)", got)
	}

	// The stored history is untouched: every result is whole and the ids are what they were.
	hist := sess.History()
	var texts []string
	for _, m := range hist {
		if t := resultText(m); t != "" {
			texts = append(texts, t)
		}
	}
	if len(texts) != 8 {
		t.Fatalf("history has %d tool results, want 8", len(texts))
	}
	for i, text := range texts {
		if !strings.HasPrefix(text, fmt.Sprintf("result-%d:", i+1)) || strings.Contains(text, "cleared") {
			t.Fatalf("history result %d was altered: %.60q", i, text)
		}
	}
	if hist[0].Kind == "compaction" {
		t.Fatal("clearing was enough, so nothing should have been summarized")
	}

	// A request made after the clearing shows placeholders for the old results and keeps the new ones.
	last := lastRequest(sp)
	shown := toolResults(last)
	var clearedCount int
	for _, text := range shown {
		if strings.Contains(text, "Tool result cleared") {
			clearedCount++
		}
	}
	if clearedCount == 0 || clearedCount == len(shown) {
		t.Fatalf("%d of %d results are placeholders in the last request", clearedCount, len(shown))
	}
	if !strings.HasPrefix(shown[len(shown)-1], "result-8:") {
		t.Fatalf("the newest result must stay whole: %.60q", shown[len(shown)-1])
	}
	for i := range clearedCount {
		if !strings.Contains(shown[i], "Tool result cleared") {
			t.Fatalf("placeholders must be the oldest results, but result %d is %.60q", i, shown[i])
		}
	}
}

func TestAutoCompactClearingKeepsTheRequestPrefixStable(t *testing.T) {
	ctx := context.Background()
	sess, sp := clearingSession(t, 8, 1000, &AutoCompactOptions{
		MaxContextTokens: 6000,
		Clearing:         ToolClearingOptions{KeepResults: 1},
	})
	if err := sess.Send(ctx, "go"); err != nil {
		t.Fatal(err)
	}
	// Find the first request that shows a placeholder; from there on each request extends the one before it.
	first := -1
	for i, req := range sp.Requests {
		for _, text := range toolResults(req) {
			if strings.Contains(text, "Tool result cleared") {
				first = i
			}
		}
		if first >= 0 {
			break
		}
	}
	if first < 0 || first+2 >= len(sp.Requests) {
		t.Fatalf("clearing was not seen in the requests (first=%d of %d)", first, len(sp.Requests))
	}
	for i := first; i+1 < len(sp.Requests); i++ {
		a, b := sp.Requests[i].Messages, sp.Requests[i+1].Messages
		if len(b) < len(a) || !reflect.DeepEqual(a, b[:len(a)]) {
			t.Fatalf("request %d is not a prefix of request %d, so the prompt cache would miss", i, i+1)
		}
	}
}

func TestAutoCompactDoesNotClearWhileThereIsRoom(t *testing.T) {
	ctx := context.Background()
	sess, sp := clearingSession(t, 4, 1000, &AutoCompactOptions{MaxContextTokens: 100_000})
	if err := sess.Send(ctx, "go"); err != nil {
		t.Fatal(err)
	}
	delivered(sess)
	if noticeCount(sess, "Cleared") != 0 {
		t.Fatal("cleared with the context far below the trigger")
	}
	for _, text := range toolResults(lastRequest(sp)) {
		if strings.Contains(text, "Tool result cleared") {
			t.Fatal("a placeholder was sent with the context far below the trigger")
		}
	}
}

func TestAutoCompactDisabledClearingAndNilOptions(t *testing.T) {
	ctx := context.Background()
	t.Run("nil options never clear or compact", func(t *testing.T) {
		sess, sp := clearingSession(t, 8, 1000, nil)
		if err := sess.Send(ctx, "go"); err != nil {
			t.Fatal(err)
		}
		for _, text := range toolResults(lastRequest(sp)) {
			if strings.Contains(text, "Tool result cleared") {
				t.Fatal("a session without auto-compaction cleared a result")
			}
		}
	})
	t.Run("disabled clearing goes straight to summarizing", func(t *testing.T) {
		sess, _ := clearingSession(t, 8, 1000, &AutoCompactOptions{MaxContextTokens: 6000, Clearing: ToolClearingOptions{Disabled: true}})
		if err := sess.Send(ctx, "go"); err != nil {
			t.Fatal(err)
		}
		delivered(sess)
		if noticeCount(sess, "Cleared") != 0 {
			t.Fatal("cleared although clearing is disabled")
		}
	})
}

func TestAutoCompactSummarizesWhenClearingIsNotEnough(t *testing.T) {
	ctx := context.Background()
	long := strings.Repeat("w", 6000) // about 1500 tokens, and not a tool result
	sp := provider.NewScriptedProvider([]provider.ScriptStep{
		{Text: "r1"},
		{Text: "r2"},
		{Text: "the summary"}, // consumed by the automatic compaction before the third reply
		{Text: "r3"},
	})
	keep := 1000
	sess, err := NewSession(SessionOptions{
		Providers:   makeTestRegistry(sp),
		Provider:    "scripted",
		AutoCompact: &AutoCompactOptions{MaxContextTokens: 3000, KeepTokens: &keep},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Dispose(ctx) }()

	for _, text := range []string{"one " + long, "two " + long} {
		if err := sess.Send(ctx, text); err != nil {
			t.Fatal(err)
		}
	}
	if sess.History()[0].Kind == "compaction" {
		t.Fatal("compacted too early")
	}
	if err := sess.Send(ctx, "three "+long); err != nil {
		t.Fatal(err)
	}
	delivered(sess)

	hist := sess.History()
	if hist[0].Kind != "compaction" || !strings.Contains(messageText(hist[0]), "the summary") {
		t.Fatalf("the history was not compacted: %+v", hist[0])
	}
	last := hist[len(hist)-1]
	if last.Role != "assistant" || messageText(last) != "r3" {
		t.Fatalf("the turn did not carry on after compacting: %+v", last)
	}
	if got := noticeCount(sess, "Auto-compacted"); got != 1 {
		t.Fatalf("%d auto-compaction notices, want 1", got)
	}
}

func TestRewritesForgetClearedResults(t *testing.T) {
	ctx := context.Background()
	sess, _ := clearingSession(t, 8, 1000, &AutoCompactOptions{MaxContextTokens: 6000, Clearing: ToolClearingOptions{KeepResults: 1}})
	if err := sess.Send(ctx, "go"); err != nil {
		t.Fatal(err)
	}
	sess.mu.Lock()
	n := len(sess.clearedCalls)
	sess.mu.Unlock()
	if n == 0 {
		t.Fatal("expected some cleared calls to forget")
	}
	if err := sess.Clear(); err != nil {
		t.Fatal(err)
	}
	sess.mu.Lock()
	n = len(sess.clearedCalls)
	sess.mu.Unlock()
	if n != 0 {
		t.Fatalf("Clear left %d cleared calls behind", n)
	}
}

// overflowErr is what an adapter returns when the provider refuses a prompt for its size.
func overflowErr() error {
	return fmt.Errorf("Anthropic API error (400): prompt is too long: %w", types.ErrContextOverflow)
}

func overflowSession(t *testing.T, steps []provider.ScriptStep, auto *AutoCompactOptions) (*Session, *provider.ScriptedProvider) {
	t.Helper()
	sp := provider.NewScriptedProvider(steps)
	sess, err := NewSession(SessionOptions{Providers: makeTestRegistry(sp), Provider: "scripted", AutoCompact: auto})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Dispose(context.Background()) })
	return sess, sp
}

func TestOverflowIsRecoveredOnce(t *testing.T) {
	ctx := context.Background()
	// A trigger the estimates never reach: only the provider's refusal tells the session the prompt is too big.
	sess, sp := overflowSession(t, []provider.ScriptStep{
		{Text: "r1"},
		{Text: "r2"},
		{Err: overflowErr()},
		{Text: "the summary"},
		{Text: "r3"},
	}, &AutoCompactOptions{MaxContextTokens: 10_000_000})
	for _, text := range []string{"one", "two", "three"} {
		if err := sess.Send(ctx, text); err != nil {
			t.Fatal(err)
		}
	}
	delivered(sess)

	if sess.CanRetry() {
		t.Fatal("the turn should have succeeded after making room")
	}
	hist := sess.History()
	if hist[0].Kind != "compaction" || !strings.Contains(messageText(hist[0]), "the summary") {
		t.Fatalf("the history was not compacted: %+v", hist[0])
	}
	if last := hist[len(hist)-1]; messageText(last) != "r3" {
		t.Fatalf("the repeated step did not answer: %+v", last)
	}
	if got := requestCount(sp); got != 5 {
		t.Fatalf("%d requests, want 5 (two turns, the refused one, the summary, the repeat)", got)
	}
	if noticeCount(sess, "Auto-compacted") != 1 {
		t.Fatal("the compaction was not reported")
	}
}

func TestOverflowIsReportedWhenTheSecondTryFailsToo(t *testing.T) {
	ctx := context.Background()
	sess, sp := overflowSession(t, []provider.ScriptStep{
		{Text: "r1"},
		{Text: "r2"},
		{Err: overflowErr()},
		{Text: "the summary"},
		{Err: overflowErr()},
		{Text: "never used"},
	}, &AutoCompactOptions{MaxContextTokens: 10_000_000})
	for _, text := range []string{"one", "two", "three"} {
		if err := sess.Send(ctx, text); err != nil {
			t.Fatal(err)
		}
	}
	if !sess.CanRetry() {
		t.Fatal("a second refusal should leave the turn retryable")
	}
	if got := requestCount(sp); got != 5 {
		t.Fatalf("%d requests, want 5: one recovery per step, not a loop", got)
	}
}

func TestOverflowIsNotRecoveredWithoutAutoCompaction(t *testing.T) {
	ctx := context.Background()
	sess, sp := overflowSession(t, []provider.ScriptStep{
		{Text: "r1"},
		{Text: "r2"},
		{Err: overflowErr()},
		{Text: "never used"},
	}, nil)
	for _, text := range []string{"one", "two", "three"} {
		if err := sess.Send(ctx, text); err != nil {
			t.Fatal(err)
		}
	}
	if !sess.CanRetry() {
		t.Fatal("the failed turn should be retryable")
	}
	if got := requestCount(sp); got != 3 {
		t.Fatalf("%d requests, want 3: the session must not compact on its own when auto-compaction is off", got)
	}
	if sess.History()[0].Kind == "compaction" {
		t.Fatal("compacted although auto-compaction is off")
	}
}

func TestOverflowWithNothingToCompactIsReported(t *testing.T) {
	ctx := context.Background()
	sess, sp := overflowSession(t, []provider.ScriptStep{
		{Err: overflowErr()},
		{Text: "never used"},
	}, &AutoCompactOptions{MaxContextTokens: 10_000_000})
	if err := sess.Send(ctx, "hello"); err != nil {
		t.Fatal(err)
	}
	if !sess.CanRetry() {
		t.Fatal("the failed turn should be retryable")
	}
	if got := requestCount(sp); got != 1 {
		t.Fatalf("%d requests, want 1: there was nothing to compact, so repeating it cannot help", got)
	}
}

func TestOverflowDuringARunningTurnClearsToolResults(t *testing.T) {
	ctx := context.Background()
	steps := []provider.ScriptStep{}
	for i := range 6 {
		steps = append(steps, provider.ScriptStep{ToolCalls: []provider.ScriptedToolCall{{ID: fmt.Sprintf("call-%d", i), Name: "big", Input: map[string]any{}}}})
	}
	steps = append(steps,
		provider.ScriptStep{Err: overflowErr()},
		provider.ScriptStep{Text: "the summary"},
		provider.ScriptStep{Text: "all done"},
	)
	sp := provider.NewScriptedProvider(steps)
	big := &Tool{
		Name: "big", Description: "big output", Risk: RiskRead,
		Run: func(context.Context, map[string]any, ToolContext) (types.ToolOutput, error) {
			return types.ToolOutput{Text: strings.Repeat("B", 4000)}, nil
		},
	}
	sess, err := NewSession(SessionOptions{
		Providers: makeTestRegistry(sp),
		Provider:  "scripted",
		Tools:     []*Tool{big},
		// The trigger is far above anything the estimates reach, so the floor on what clearing must free is
		// lowered with it.
		AutoCompact: &AutoCompactOptions{MaxContextTokens: 10_000_000, Clearing: ToolClearingOptions{AtLeastTokens: 1}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Dispose(ctx) }()

	if err := sess.Send(ctx, "go"); err != nil {
		t.Fatal(err)
	}
	if sess.CanRetry() {
		t.Fatal("the turn should have carried on after making room")
	}
	hist := sess.History()
	if hist[0].Kind != "compaction" {
		t.Fatalf("the history was not compacted: %+v", hist[0])
	}
	if last := hist[len(hist)-1]; messageText(last) != "all done" {
		t.Fatalf("the turn did not finish: %+v", last)
	}
	// The summary request saw placeholders in place of the old tool output.
	summaryReq := sp.Requests[len(sp.Requests)-2]
	var placeholders int
	for _, text := range toolResults(summaryReq) {
		if strings.Contains(text, "Tool result cleared") {
			placeholders++
		}
	}
	if placeholders == 0 {
		t.Fatal("the summary was written from the full tool output, though clearing came first")
	}
}

// windowRegistry is a provider registry that also knows the context windows of its models.
type windowRegistry struct {
	*provider.Registry
	windows map[string]int // "provider/model" -> window
}

func (r windowRegistry) ContextWindow(providerID, model string) int {
	return r.windows[providerID+"/"+model]
}

func TestAutoCompactTriggerFollowsTheModelsWindow(t *testing.T) {
	ctx := context.Background()
	long := strings.Repeat("w", 8000) // about 2000 tokens

	run := func(t *testing.T, switchTo string) bool {
		t.Helper()
		small := provider.NewScriptedProvider([]provider.ScriptStep{
			{Text: "r1"}, {Text: "r2"}, {Text: "r3"}, {Text: "r4"}, {Text: "the summary"}, {Text: "r5"},
		}, "small")
		big := provider.NewScriptedProvider([]provider.ScriptStep{
			{Text: "r1"}, {Text: "r2"}, {Text: "r3"}, {Text: "r4"}, {Text: "the summary"}, {Text: "r5"},
		}, "big")
		reg := windowRegistry{
			Registry: provider.NewRegistry().
				Register("small", func() types.Provider { return small }).
				Register("big", func() types.Provider { return big }),
			windows: map[string]int{"small/scripted-1": 6000, "big/scripted-1": 1_000_000},
		}
		sess, err := NewSession(SessionOptions{Providers: reg, Provider: "big", AutoCompact: DefaultAutoCompact()})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = sess.Dispose(ctx) }()
		for i := range 4 {
			if i == 2 && switchTo != "" {
				if err := sess.SwitchProvider(switchTo); err != nil {
					t.Fatal(err)
				}
			}
			if err := sess.Send(ctx, fmt.Sprintf("m%d %s", i, long)); err != nil {
				t.Fatal(err)
			}
		}
		for _, m := range sess.History() {
			if m.Kind == "compaction" {
				return true
			}
		}
		return false
	}

	if run(t, "") {
		t.Fatal("compacted with a million-token window and about 8k tokens in the conversation")
	}
	// The same conversation, moved to the model with the small window half way, crosses that model's trigger
	// (80% of 6000), because the trigger is worked out again for each step from the model in use.
	if !run(t, "small") {
		t.Fatal("did not compact after switching to a model with a small window")
	}
}

func TestAutoCompactWithoutAWindowUsesTheFallback(t *testing.T) {
	ctx := context.Background()
	long := strings.Repeat("w", 8000)
	sp := provider.NewScriptedProvider([]provider.ScriptStep{{Text: "r1"}, {Text: "r2"}, {Text: "r3"}, {Text: "the summary"}, {Text: "r4"}})
	// makeTestRegistry knows no windows, so the fallback trigger applies.
	sess, err := NewSession(SessionOptions{
		Providers:   makeTestRegistry(sp),
		Provider:    "scripted",
		AutoCompact: &AutoCompactOptions{FallbackTokens: 5000},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Dispose(ctx) }()
	for i := range 3 {
		if err := sess.Send(ctx, fmt.Sprintf("m%d %s", i, long)); err != nil {
			t.Fatal(err)
		}
	}
	if sess.History()[0].Kind != "compaction" {
		t.Fatal("did not compact at the fallback trigger")
	}
}

func TestCompactionStatePressure(t *testing.T) {
	sess, _ := clearingSession(t, 1, 10, &AutoCompactOptions{MaxContextTokens: 7000})
	sess.mu.Lock()
	sess.history = ctxConversation(2, 100)
	sess.mu.Unlock()
	opts := *sess.autoCompact

	st := sess.compactionState(opts, 500)
	if st.tokens != EstimateTokens(sess.history) {
		t.Fatalf("tokens = %d, want the estimate of the history %d", st.tokens, EstimateTokens(sess.history))
	}
	if st.pressure != st.tokens+500 {
		t.Fatalf("pressure = %d, want the estimate and the overhead %d", st.pressure, st.tokens+500)
	}
	if st.trigger != 7000 {
		t.Fatalf("trigger = %d, want the configured 7000", st.trigger)
	}

	// What the provider counted for the last request counts when it is more than the estimate.
	sess.mu.Lock()
	sess.lastContextTokens = 9000
	sess.mu.Unlock()
	if st := sess.compactionState(opts, 500); st.pressure != 9000 {
		t.Fatalf("pressure = %d, want the provider's 9000", st.pressure)
	}
}

func TestHeadTail(t *testing.T) {
	if got := headTail("short", 10); got != "short" {
		t.Fatalf("a short text changed: %q", got)
	}
	// Twenty bytes but ten characters: no more characters than the two ends can hold.
	if got := headTail(strings.Repeat("中", 10), 5); got != strings.Repeat("中", 10) {
		t.Fatalf("a text of exactly two ends changed: %q", got)
	}
	got := headTail(strings.Repeat("中", 30), 5)
	want := strings.Repeat("中", 5) + "\n…[20 characters left out]…\n" + strings.Repeat("中", 5)
	if got != want {
		t.Fatalf("headTail = %q, want %q", got, want)
	}
}
