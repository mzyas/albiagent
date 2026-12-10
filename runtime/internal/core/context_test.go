package core

import (
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

func ctxText(role, text string) types.Message {
	return types.Message{Role: role, Content: []types.ContentPart{{Type: "text", Text: text}}}
}

func ctxCall(id, name, args string) types.Message {
	return types.Message{Role: "assistant", Content: []types.ContentPart{{Type: "tool_call", ID: id, Name: name, Input: []byte(args)}}}
}

func ctxResult(id, body string) types.Message {
	return types.Message{Role: "user", Content: []types.ContentPart{{Type: "tool_result", CallID: id, Content: body}}}
}

func ctxErrResult(id, body string) types.Message {
	isErr := true
	return types.Message{Role: "user", Content: []types.ContentPart{{Type: "tool_result", CallID: id, Content: body, IsError: &isErr}}}
}

func ctxCompaction(text string) types.Message {
	return types.Message{Role: "user", Kind: "compaction", Content: []types.ContentPart{{Type: "text", Text: FormatCompactionSummary(text)}}}
}

func ctxIntPtr(n int) *int { return &n }

// ctxConversation is n user/assistant exchanges whose messages are each about tokens tokens long.
func ctxConversation(n, tokens int) []types.Message {
	body := strings.Repeat("x", tokens*4)
	var out []types.Message
	for range n {
		out = append(out, ctxText("user", body), ctxText("assistant", body))
	}
	return out
}

func TestAutoCompactTrigger(t *testing.T) {
	tests := []struct {
		name   string
		opts   AutoCompactOptions
		window int
		want   int
	}{
		{"share of a known window", AutoCompactOptions{}, 200_000, 160_000},
		{"custom ratio", AutoCompactOptions{ThresholdRatio: 0.5}, 200_000, 100_000},
		{"ratio above one falls back to the default", AutoCompactOptions{ThresholdRatio: 1.5}, 100_000, 80_000},
		{"unknown window uses the default fallback", AutoCompactOptions{}, 0, DefaultAutoCompactFallbackTokens},
		{"unknown window uses a custom fallback", AutoCompactOptions{FallbackTokens: 50_000}, 0, 50_000},
		{"an explicit trigger wins over the window", AutoCompactOptions{MaxContextTokens: 7_000}, 1_000_000, 7_000},
		{"an explicit trigger wins over the fallback", AutoCompactOptions{MaxContextTokens: 7_000}, 0, 7_000},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.opts.Trigger(tc.window); got != tc.want {
				t.Fatalf("Trigger(%d) = %d, want %d", tc.window, got, tc.want)
			}
		})
	}
}

func TestShouldAutoCompact(t *testing.T) {
	history := ctxConversation(6, 100) // 12 messages of ~100 tokens each
	total := EstimateTokens(history)

	tests := []struct {
		name     string
		msgs     []types.Message
		pressure int
		trigger  int
		opts     AutoCompactOptions
		want     bool
	}{
		{"below the trigger", history, total, total + 1, AutoCompactOptions{}, false},
		{"at the trigger", history, total, total, AutoCompactOptions{}, true},
		{"no trigger never fires", history, total * 10, 0, AutoCompactOptions{}, false},
		{"a negative trigger never fires", history, total * 10, -1, AutoCompactOptions{}, false},
		{"too few messages to drop", history[:3], total, 1, AutoCompactOptions{KeepRecent: ctxIntPtr(2)}, false},
		{"explicit keepRecent keeps exactly that many", history, total, 1, AutoCompactOptions{KeepRecent: ctxIntPtr(4)}, true},
		{"dropped tokens under the floor", history, total, 1, AutoCompactOptions{KeepRecent: ctxIntPtr(10), MinDroppedTokens: ctxIntPtr(10_000)}, false},
		{"dropped messages under the floor", history, total, 1, AutoCompactOptions{KeepRecent: ctxIntPtr(10), MinDroppedMessages: ctxIntPtr(3)}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ShouldAutoCompact(tc.msgs, tc.pressure, tc.trigger, tc.opts)
			if got.Trigger != tc.want {
				t.Fatalf("Trigger = %v, want %v (%+v)", got.Trigger, tc.want, got)
			}
		})
	}
}

func TestShouldAutoCompactKeepsATokenBudgetedTail(t *testing.T) {
	history := ctxConversation(10, 100)
	got := ShouldAutoCompact(history, 1000, 1000, AutoCompactOptions{KeepTokens: ctxIntPtr(250)})
	if !got.Trigger {
		t.Fatalf("expected a trigger, got %+v", got)
	}
	kept := history[got.Cut:]
	if len(kept) < minKeepMessages {
		t.Fatalf("kept %d messages, want at least %d", len(kept), minKeepMessages)
	}
	if tokens := EstimateTokens(kept); tokens > 250+EstimateTokens(history[:1]) {
		t.Fatalf("tail is %d tokens, over the 250 budget by more than one message", tokens)
	}
}

// What the check says it will drop is what the compaction then drops, the cap on a short conversation's tail
// included.
func TestShouldAutoCompactAgreesWithTheCompactionOnTheCut(t *testing.T) {
	history := ctxConversation(6, 100)
	opts := AutoCompactOptions{} // the default tail is far bigger than this whole conversation
	trigger := 1
	got := ShouldAutoCompact(history, EstimateTokens(history), trigger, opts)
	if !got.Trigger {
		t.Fatalf("expected a trigger, got %+v", got)
	}
	if want := compactionCut(history, opts.compactOptions(trigger)); got.Cut != want {
		t.Fatalf("the check cuts at %d, the compaction at %d", got.Cut, want)
	}
	if tail := EstimateTokens(history[got.Cut:]); tail > EstimateTokens(history)/3+EstimateTokens(history[:1]) {
		t.Fatalf("a tail of %d tokens is more than the third of the conversation that compaction keeps", tail)
	}
}

func TestEstimateTokensSumsItsParts(t *testing.T) {
	m := types.Message{Role: "user", Content: []types.ContentPart{
		{Type: "text", Text: "hello world"},
		{Type: "image"},
		{Type: "tool_call", Name: "run", Input: []byte(`{"a":1}`)},
		{Type: "tool_result", Content: "out", Parts: []types.ToolResultPart{{Type: "text", Text: "more"}, {Type: "image"}, {Type: "artifact_ref", ID: "a1", Summary: "s"}}},
		{Type: "unknown", Text: "ignored"},
	}}
	want := perMessageTokens
	for _, p := range m.Content {
		want += estimatePartTokens(p)
	}
	if got := EstimateTokens([]types.Message{m}); got != want {
		t.Fatalf("EstimateTokens = %d, the parts add up to %d", got, want)
	}
	if got := estimatePartTokens(types.ContentPart{Type: "unknown", Text: "ignored"}); got != 0 {
		t.Fatalf("a part of an unknown type costs %d, want 0", got)
	}
	if got := estimatePartTokens(types.ContentPart{Type: "image"}); got != perImageTokens {
		t.Fatalf("an image costs %d, want %d", got, perImageTokens)
	}
	// Four narrow characters to a token, rounded up; one token for each wide one.
	for text, want := range map[string]int{"": 0, "a": 1, "abcd": 1, "abcde": 2, "中文": 2, "ab中": 2} {
		if got := estimateTextTokens(text); got != want {
			t.Errorf("estimateTextTokens(%q) = %d, want %d", text, got, want)
		}
	}
}

func TestJoinTextAndSliceRunes(t *testing.T) {
	content := []types.ContentPart{{Type: "text", Text: "a"}, {Type: "image"}, {Type: "text", Text: "b"}}
	if got := joinText(content, "\n"); got != "a\nb" {
		t.Fatalf("joinText = %q", got)
	}
	if got := joinText(content, ""); got != "ab" {
		t.Fatalf("joinText without a separator = %q", got)
	}
	if got := joinText(nil, "\n"); got != "" {
		t.Fatalf("joinText of nothing = %q", got)
	}
	for _, tc := range []struct {
		in   string
		n    int
		want string
	}{
		{"héllo", 0, ""}, {"héllo", 2, "hé"}, {"héllo", 5, "héllo"}, {"héllo", 99, "héllo"}, {"中文字", 2, "中文"}, {"", 3, ""},
	} {
		if got := sliceRunes(tc.in, tc.n); got != tc.want {
			t.Errorf("sliceRunes(%q, %d) = %q, want %q", tc.in, tc.n, got, tc.want)
		}
	}
}

func TestFindCompactionCut(t *testing.T) {
	pair := []types.Message{
		ctxText("user", "go"),
		ctxCall("c1", "read_file", `{"path":"a"}`),
		ctxResult("c1", "contents"),
		ctxText("assistant", "done"),
		ctxText("user", "next"),
		ctxText("assistant", "ok"),
	}
	tests := []struct {
		name string
		msgs []types.Message
		keep int
		want int
	}{
		{"keep none cuts past the end", pair, 0, 6},
		{"plain cut", pair, 2, 4},
		{"never splits a tool call from its result", pair, 4, 1},
		{"keeping everything compacts nothing", pair, 6, 0},
		{"negative keep is zero", pair, -3, 6},
		{"single message", pair[:1], 0, 0},
		{"summary alone is not worth compacting", append([]types.Message{ctxCompaction("old")}, pair[:2]...), 2, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := FindCompactionCut(tc.msgs, tc.keep); got != tc.want {
				t.Fatalf("FindCompactionCut(keep=%d) = %d, want %d", tc.keep, got, tc.want)
			}
		})
	}
}

func TestFindCompactionCutByTokens(t *testing.T) {
	big := strings.Repeat("y", 4000) // ~1000 tokens
	msgs := []types.Message{
		ctxText("user", "start"),
		ctxCall("c1", "run_command", `{"cmd":"ls"}`),
		ctxResult("c1", big),
		ctxText("assistant", "listed"),
		ctxText("user", "again"),
		ctxCall("c2", "run_command", `{"cmd":"ls"}`),
		ctxResult("c2", big),
		ctxText("assistant", "listed again"),
	}
	tests := []struct {
		name   string
		keep   int
		minKep int
		want   int
	}{
		{"the floor keeps the last two messages, and a result stays with its call", 10, 2, 5},
		{"budget that reaches back past the first pair's answer", 1100, 2, 3},
		{"a huge budget keeps everything", 1_000_000, 2, 0},
		{"the floor wins over a zero budget", 0, 2, 5},
		{"floor of one", 0, 1, 7},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := FindCompactionCutByTokens(msgs, tc.keep, tc.minKep)
			if got != tc.want {
				t.Fatalf("cut = %d, want %d", got, tc.want)
			}
			if got > 0 && got < len(msgs) && msgHasToolResult(msgs[got]) && msgHasToolCall(msgs[got-1]) {
				t.Fatalf("cut %d splits a tool call from its result", got)
			}
		})
	}
	if got := FindCompactionCutByTokens(msgs[:1], 0, 2); got != 0 {
		t.Fatalf("one message cut = %d, want 0", got)
	}
}

func TestEstimateTokens(t *testing.T) {
	tests := []struct {
		name string
		msg  types.Message
		want int
	}{
		{"alphabetic text is about four characters per token", ctxText("user", strings.Repeat("a", 400)), 4 + 100},
		{"CJK text is one token per character", ctxText("user", strings.Repeat("字", 100)), 4 + 100},
		{"mixed text adds both", ctxText("user", strings.Repeat("a", 40)+strings.Repeat("字", 10)), 4 + 10 + 10},
		{"an image is a thousand tokens", types.Message{Role: "user", Content: []types.ContentPart{{Type: "image"}}}, 4 + 1000},
		{"a tool call counts its name and arguments", ctxCall("c", "read", `{"path":"abcd"}`), 4 + 1 + 4 + 8},
		{"a tool result counts its body", ctxResult("c", strings.Repeat("a", 400)), 4 + 100 + 6},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := EstimateTokens([]types.Message{tc.msg}); got != tc.want {
				t.Fatalf("EstimateTokens = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestBuildExtractiveSummary(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		if got := BuildExtractiveSummary(nil); got != "Earlier conversation compacted." {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("keeps chronological order and names tools", func(t *testing.T) {
		got := BuildExtractiveSummary([]types.Message{
			ctxText("user", "fix the build"),
			ctxCall("c1", "run_command", `{"cmd":"go build"}`),
			ctxErrResult("c1", "undefined: foo"),
			ctxText("assistant", "I will define foo"),
		})
		for _, want := range []string{
			"- user: fix the build",
			`called run_command({"cmd":"go build"})`,
			"tool error (run_command): undefined: foo",
			"- assistant: I will define foo",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("summary lacks %q:\n%s", want, got)
			}
		}
		if strings.Index(got, "fix the build") > strings.Index(got, "I will define foo") {
			t.Fatalf("lines are not in chronological order:\n%s", got)
		}
	})

	t.Run("favors the newest messages when over budget", func(t *testing.T) {
		var msgs []types.Message
		for i := range 100 {
			msgs = append(msgs, ctxText("user", strings.Repeat("m", 150)+" #"+strings.Repeat("0", 3-len(itoaForTest(i)))+itoaForTest(i)))
		}
		got := BuildExtractiveSummary(msgs)
		if !strings.Contains(got, "#099") {
			t.Fatalf("the newest message is missing:\n%s", got)
		}
		if strings.Contains(got, "#000") {
			t.Fatalf("the oldest message survived while the budget was exceeded:\n%s", got)
		}
		if !strings.Contains(got, "earlier messages omitted") {
			t.Fatalf("no note about the omitted messages:\n%s", got)
		}
		if n := len([]rune(got)); n > extractiveBudget+600 {
			t.Fatalf("summary is %d characters, far over the budget", n)
		}
	})

	t.Run("carries an earlier summary over", func(t *testing.T) {
		got := BuildExtractiveSummary([]types.Message{
			ctxCompaction("the user wants the parser rewritten"),
			ctxText("user", "continue"),
		})
		if !strings.Contains(got, "the user wants the parser rewritten") || !strings.Contains(got, "- user: continue") {
			t.Fatalf("summary lost the earlier summary or the new message:\n%s", got)
		}
		if strings.Contains(got, "[Compacted conversation summary]") {
			t.Fatalf("the header of the earlier summary leaked through:\n%s", got)
		}
	})
}

func itoaForTest(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for ; n > 0; n /= 10 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
	}
	return string(digits)
}
