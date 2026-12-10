package core

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

// compactionTool is a tool whose spec the summary request must carry, since the history it summarizes calls it.
func compactionTool() *Tool {
	return &Tool{
		Name:        "lookup",
		Description: "Looks something up",
		Risk:        RiskRead,
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string"}}},
		Run: func(context.Context, map[string]any, ToolContext) (types.ToolOutput, error) {
			return types.ToolOutput{Text: "found it"}, nil
		},
	}
}

// compactionSession runs a conversation scripted by steps and returns the session and its provider. The last
// scripted step is the one the summary request will consume.
func compactionSession(t *testing.T, steps []provider.ScriptStep) (*Session, *provider.ScriptedProvider) {
	t.Helper()
	sp := provider.NewScriptedProvider(steps)
	sess, err := NewSession(SessionOptions{
		Providers: makeTestRegistry(sp),
		Provider:  "scripted",
		Tools:     []*Tool{compactionTool()},
		System:    "You are a careful assistant.",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Dispose(context.Background()) })
	return sess, sp
}

// lastRequest and requestCount read what the provider was sent. The session is idle whenever Send or Compact
// has returned, so nothing is writing the list.
func lastRequest(sp *provider.ScriptedProvider) types.TurnRequest {
	return sp.Requests[len(sp.Requests)-1]
}

func requestCount(sp *provider.ScriptedProvider) int {
	return len(sp.Requests)
}

func messageText(m types.Message) string {
	var parts []string
	for _, p := range m.Content {
		if p.Type == "text" {
			parts = append(parts, p.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func TestSummaryRequestSharesTheConversationsPrefix(t *testing.T) {
	ctx := context.Background()
	sess, sp := compactionSession(t, []provider.ScriptStep{
		{ToolCalls: []provider.ScriptedToolCall{{ID: "c1", Name: "lookup", Input: map[string]any{"q": "x"}}}},
		{Text: "I looked it up."},
		{Text: "Thanks, one more thing."},
		{Text: "## Goal\nthe summary"},
	})
	if err := sess.Send(ctx, "Please look up x"); err != nil {
		t.Fatal(err)
	}
	if err := sess.Send(ctx, "and keep it short"); err != nil {
		t.Fatal(err)
	}
	conversation := requestCount(sp) // the requests the conversation itself made
	main := lastRequest(sp)

	keep := 2
	res, err := sess.Compact(ctx, CompactOptions{KeepRecent: &keep})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Compacted || res.Degraded || res.Auto {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.Summary != "## Goal\nthe summary" {
		t.Fatalf("summary = %q", res.Summary)
	}
	if got := requestCount(sp); got != conversation+1 {
		t.Fatalf("compaction made %d requests, want 1", got-conversation)
	}

	req := lastRequest(sp)
	if req.System != main.System {
		t.Fatalf("the summary request has another system prompt:\n%q\nvs\n%q", req.System, main.System)
	}
	if !reflect.DeepEqual(req.Tools, main.Tools) {
		t.Fatalf("the summary request has other tools: %v vs %v", req.Tools, main.Tools)
	}
	if len(req.Tools) == 0 {
		t.Fatal("the summary request has no tools, so the tool calls in the history have no definitions")
	}
	if len(req.Messages) < 2 {
		t.Fatalf("summary request has %d messages", len(req.Messages))
	}
	final := req.Messages[len(req.Messages)-1]
	if final.Role != "user" || !strings.Contains(messageText(final), "Do not call tools") {
		t.Fatalf("the last message is not the summary instruction: %+v", final)
	}
	// The messages before the instruction are the start of the conversation, unchanged, so the provider can
	// serve them from its cache.
	dropped := req.Messages[:len(req.Messages)-1]
	if !reflect.DeepEqual(dropped, main.Messages[:len(dropped)]) {
		t.Fatalf("the summarized messages are not a prefix of the conversation's request:\n%+v\nvs\n%+v", dropped, main.Messages)
	}
}

func TestSummaryRequestIgnoresToolCallsInTheReply(t *testing.T) {
	ctx := context.Background()
	sess, _ := compactionSession(t, []provider.ScriptStep{
		{Text: "first answer"},
		{Text: "second answer"},
		{ToolCalls: []provider.ScriptedToolCall{{Name: "lookup", Input: map[string]any{"q": "x"}}}}, // the model ignores the instruction
	})
	for _, text := range []string{"one", "two"} {
		if err := sess.Send(ctx, text); err != nil {
			t.Fatal(err)
		}
	}
	keep := 0
	res, err := sess.Compact(ctx, CompactOptions{KeepRecent: &keep})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Compacted || !res.Degraded {
		t.Fatalf("a reply without text should degrade the summary: %+v", res)
	}
	if !strings.Contains(res.Reason, "no text") {
		t.Fatalf("reason = %q", res.Reason)
	}
	for _, m := range sess.History() {
		for _, p := range m.Content {
			if p.Type == "tool_call" {
				t.Fatalf("a tool call from the summary reply reached the history: %+v", m)
			}
		}
	}
}

func TestSummaryFailureDegradesVisibly(t *testing.T) {
	ctx := context.Background()
	sess, _ := compactionSession(t, []provider.ScriptStep{
		{Text: "first answer"},
		{Text: "second answer"},
		{Err: errors.New("503 upstream busy")},
	})
	for _, text := range []string{"one", "two"} {
		if err := sess.Send(ctx, text); err != nil {
			t.Fatal(err)
		}
	}
	keep := 2
	res, err := sess.Compact(ctx, CompactOptions{KeepRecent: &keep})
	if err != nil {
		t.Fatalf("a failing summary must not fail the compaction: %v", err)
	}
	if !res.Compacted || !res.Degraded || !strings.Contains(res.Reason, "503 upstream busy") {
		t.Fatalf("unexpected result: %+v", res)
	}
	if !strings.Contains(res.Summary, "basic extract") {
		t.Fatalf("the stand-in summary does not say what it is: %q", res.Summary)
	}
	delivered(sess)
	// The compaction rebuilds the event log, and the notice is the last entry of the rebuilt log.
	var notices []string
	for _, ev := range sess.Snapshot().Log {
		if ev.Type == EventNotice {
			notices = append(notices, ev.Text)
		}
	}
	var found bool
	for _, n := range notices {
		if strings.Contains(n, "could not write a summary") && strings.Contains(n, "503 upstream busy") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no notice told the user the summary was degraded: %q", notices)
	}
}

func TestSummaryFailureOnCancelIsAnError(t *testing.T) {
	sess, _ := compactionSession(t, []provider.ScriptStep{{Text: "a"}, {Text: "b"}})
	for _, text := range []string{"one", "two"} {
		if err := sess.Send(context.Background(), text); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	keep := 0
	if _, err := sess.Compact(ctx, CompactOptions{KeepRecent: &keep}); err == nil {
		t.Fatal("a cancelled compaction should report the cancellation, not degrade")
	}
}

func TestCompactionKeepsTheUsersOwnWords(t *testing.T) {
	ctx := context.Background()
	sess, _ := compactionSession(t, []provider.ScriptStep{
		{Text: "a"},
		{Text: "b"},
		{Text: "c"},
		{Text: "the model's summary"},
	})
	for _, text := range []string{"Rename Foo to Bar everywhere", "but leave the tests alone", "and run gofmt"} {
		if err := sess.Send(ctx, text); err != nil {
			t.Fatal(err)
		}
	}
	keep := 2
	res, err := sess.Compact(ctx, CompactOptions{KeepRecent: &keep})
	if err != nil {
		t.Fatal(err)
	}
	if res.Summary != "the model's summary" {
		t.Fatalf("the verbatim block leaked into the reported summary: %q", res.Summary)
	}
	first := messageText(sess.History()[0])
	for _, want := range []string{"the model's summary", "Rename Foo to Bar everywhere", "but leave the tests alone"} {
		if !strings.Contains(first, want) {
			t.Fatalf("the compaction message lacks %q:\n%s", want, first)
		}
	}
	if strings.Contains(first, "and run gofmt") {
		t.Fatalf("a message that was kept verbatim is repeated in the compaction message:\n%s", first)
	}
}

func TestVerbatimUserMessagesBudget(t *testing.T) {
	long := strings.Repeat("w", 12_000) // clipped to one message's cap
	msgs := []types.Message{
		ctxText("user", "oldest request"),
		ctxText("assistant", "ack"),
		ctxText("user", long),
		ctxResult("c1", "tool output"),
		ctxText("user", "newest request"),
	}
	got := verbatimUserMessages(msgs)
	if !strings.Contains(got, "newest request") {
		t.Fatalf("the newest message is missing:\n%s", got)
	}
	if strings.Contains(got, "tool output") {
		t.Fatalf("a tool result was repeated:\n%s", got)
	}
	if strings.Index(got, "oldest request") > strings.Index(got, "newest request") && strings.Contains(got, "oldest request") {
		t.Fatalf("messages are not in the order they were written:\n%s", got)
	}
	if n := len([]rune(got)); n > verbatimUserMessageRunes+len("oldest request")+len("newest request")+200 {
		t.Fatalf("the block is %d characters, far over what the cap allows", n)
	}
	if got := verbatimUserMessages([]types.Message{ctxText("assistant", "hi")}); got != "" {
		t.Fatalf("no user message, yet %q", got)
	}
}

func TestClipForSummaryShortensToolResultsAndKeepsPairs(t *testing.T) {
	big := strings.Repeat("z", 20_000)
	msgs := []types.Message{
		ctxText("user", "start"),
		ctxCall("c1", "lookup", `{}`),
		ctxResult("c1", big),
		ctxText("assistant", "done"),
		ctxText("user", "again"),
		ctxCall("c2", "lookup", `{}`),
		ctxResult("c2", big),
		ctxText("assistant", "done again"),
	}
	out := clipForSummary(msgs, 1500)
	if EstimateTokens(out) >= EstimateTokens(msgs) {
		t.Fatalf("nothing was clipped: %d >= %d", EstimateTokens(out), EstimateTokens(msgs))
	}
	if msgs[2].Content[0].Content != big {
		t.Fatal("clipForSummary modified its input")
	}
	for i, m := range out {
		if msgHasToolResult(m) && (i == 0 || !msgHasToolCall(out[i-1])) {
			t.Fatalf("a tool result at %d lost its call:\n%+v", i, out)
		}
	}
	if !strings.Contains(messageText(out[0]), "left out") && out[0].Role == "user" && len(out) < len(msgs) {
		t.Fatalf("messages were dropped without a note: %+v", out[0])
	}
}

func TestCompactionRecordsWhereKeptNodesCameFrom(t *testing.T) {
	ctx := context.Background()
	sess, _ := compactionSession(t, []provider.ScriptStep{
		{Text: "a"},
		{Text: "b"},
		{Text: "summary one"},
		{Text: "c"},
		{Text: "summary two"},
	})
	for _, text := range []string{"one", "two"} {
		if err := sess.Send(ctx, text); err != nil {
			t.Fatal(err)
		}
	}
	var oldIDs []string
	for _, m := range sess.History() {
		oldIDs = append(oldIDs, m.ID)
	}
	keep := 2
	if _, err := sess.Compact(ctx, CompactOptions{KeepRecent: &keep}); err != nil {
		t.Fatal(err)
	}
	branch := currentBranch(t, sess)
	if len(branch) != 3 || !branch[0].ResetBranch {
		t.Fatalf("branch after compaction has %d nodes", len(branch))
	}
	if branch[0].OriginID != "" {
		t.Fatalf("the compaction node itself is not a copy: %q", branch[0].OriginID)
	}
	for i, n := range branch[1:] {
		want := oldIDs[len(oldIDs)-2+i]
		if n.OriginID != want {
			t.Fatalf("kept node %d has originId %q, want %q", i, n.OriginID, want)
		}
		if n.ID == want {
			t.Fatalf("kept node %d reuses the old id", i)
		}
	}

	// Compacting again, a node that is already a copy keeps pointing at the node the first copy came from.
	if err := sess.Send(ctx, "three"); err != nil {
		t.Fatal(err)
	}
	keep = 3
	if _, err := sess.Compact(ctx, CompactOptions{KeepRecent: &keep}); err != nil {
		t.Fatal(err)
	}
	branch = currentBranch(t, sess)
	if len(branch) != 4 {
		t.Fatalf("branch after the second compaction has %d nodes", len(branch))
	}
	if got, want := branch[1].OriginID, oldIDs[3]; got != want {
		t.Fatalf("the copy of a copy has originId %q, want the original %q", got, want)
	}
	if branch[2].OriginID != branch[2].ID && branch[2].OriginID == "" {
		// A message committed after the first compaction is a first-generation copy of itself only here.
		t.Fatalf("unexpected node %+v", branch[2])
	}
}

func currentBranch(t *testing.T, sess *Session) []*types.HistoryNode {
	t.Helper()
	tree := sess.TreeState()
	if tree.HeadID == nil {
		t.Fatal("no head")
	}
	branch, _ := types.ReconstructBranchHistory(nodeMap(tree), tree.HeadID)
	return branch
}

func nodeMap(tree types.SessionTreeState) map[string]*types.HistoryNode {
	out := make(map[string]*types.HistoryNode, len(tree.Nodes))
	for i := range tree.Nodes {
		n := tree.Nodes[i]
		out[n.ID] = &n
	}
	return out
}
