package provider

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

func userText(text string) types.Message {
	return types.Message{Role: "user", Content: []types.ContentPart{{Type: "text", Text: text}}}
}

func assistantText(text string) types.Message {
	return types.Message{Role: "assistant", Content: []types.ContentPart{{Type: "text", Text: text}}}
}

func toolResult(callID, content string) types.Message {
	return types.Message{Role: "user", Content: []types.ContentPart{{Type: "tool_result", CallID: callID, Content: content}}}
}

func assistantCall(callID string) types.Message {
	return types.Message{Role: "assistant", Content: []types.ContentPart{
		{Type: "text", Text: "looking"},
		{Type: "tool_call", ID: callID, Name: "ls", Input: json.RawMessage(`{}`)},
	}}
}

// wireOf is the request body BuildAnthropicParams makes, as plain JSON.
func wireOf(t *testing.T, req types.TurnRequest, opts BuildAnthropicParamsOptions) map[string]any {
	t.Helper()
	raw, err := json.Marshal(BuildAnthropicParams(req, opts))
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func hasBreakpoint(block any) bool {
	m, ok := block.(map[string]any)
	if !ok {
		return false
	}
	cc, ok := m["cache_control"].(map[string]any)
	return ok && cc["type"] == "ephemeral"
}

// breakpointsOf lists, per message, whether its last block is a breakpoint; and how many breakpoints there are in all.
func breakpointsOf(wire map[string]any) (perMessage []bool, total int) {
	if sys, ok := wire["system"].([]any); ok {
		for _, b := range sys {
			if hasBreakpoint(b) {
				total++
			}
		}
	}
	for _, m := range wire["messages"].([]any) {
		blocks := m.(map[string]any)["content"].([]any)
		for _, b := range blocks {
			if hasBreakpoint(b) {
				total++
			}
		}
		perMessage = append(perMessage, hasBreakpoint(blocks[len(blocks)-1]))
	}
	return perMessage, total
}

func TestAnthropicRequestMarksCacheBreakpoints(t *testing.T) {
	req := types.TurnRequest{
		Model:  "claude-x",
		System: "You are an agent.",
		Messages: []types.Message{
			userText("first"),
			assistantCall("c1"),
			toolResult("c1", "a"),
			assistantCall("c2"),
			toolResult("c2", "b"),
		},
	}
	wire := wireOf(t, req, BuildAnthropicParamsOptions{})

	sys, ok := wire["system"].([]any)
	if !ok || len(sys) != 1 || !hasBreakpoint(sys[0]) || sys[0].(map[string]any)["text"] != "You are an agent." {
		t.Fatalf("the system prompt must be one text block that is a breakpoint, got %#v", wire["system"])
	}
	perMessage, total := breakpointsOf(wire)
	// Only the last two user messages end in a breakpoint: this request's end, and the end of the previous one.
	want := []bool{false, false, true, false, true}
	if len(perMessage) != len(want) {
		t.Fatalf("got %d messages, want %d", len(perMessage), len(want))
	}
	for i := range want {
		if perMessage[i] != want[i] {
			t.Errorf("message %d: breakpoint = %v, want %v (all: %v)", i, perMessage[i], want[i], perMessage)
		}
	}
	if total != 3 {
		t.Errorf("%d breakpoints, want 3 (system and two messages); a request may carry four", total)
	}

	// Marking a block keeps what it said.
	blocks := wire["messages"].([]any)[4].(map[string]any)["content"].([]any)
	last := blocks[len(blocks)-1].(map[string]any)
	if last["type"] != "tool_result" || last["tool_use_id"] != "c2" || last["content"] != "b" {
		t.Errorf("the marked tool result changed: %#v", last)
	}
}

func TestAnthropicRequestCachingHasNoBreakpointToPlace(t *testing.T) {
	// One user message: one breakpoint on it, and the system prompt's.
	wire := wireOf(t, types.TurnRequest{Model: "claude-x", System: "sys", Messages: []types.Message{userText("hi")}}, BuildAnthropicParamsOptions{})
	if _, total := breakpointsOf(wire); total != 2 {
		t.Errorf("%d breakpoints, want 2", total)
	}
	// An empty system prompt cannot be cached, and must not become an empty text block.
	wire = wireOf(t, types.TurnRequest{Model: "claude-x", Messages: []types.Message{userText("hi")}}, BuildAnthropicParamsOptions{})
	if wire["system"] != "" {
		t.Errorf("an empty system prompt must stay a plain string, got %#v", wire["system"])
	}
	if _, total := breakpointsOf(wire); total != 1 {
		t.Errorf("%d breakpoints, want 1", total)
	}
	// An assistant message at the end is not marked: it may end in a thinking block.
	wire = wireOf(t, types.TurnRequest{Model: "claude-x", System: "sys", Messages: []types.Message{userText("hi"), assistantText("hello")}}, BuildAnthropicParamsOptions{})
	perMessage, _ := breakpointsOf(wire)
	if perMessage[1] {
		t.Error("an assistant message must not be marked")
	}
}

func TestAnthropicRequestCachingCanBeSwitchedOff(t *testing.T) {
	off := false
	req := types.TurnRequest{Model: "claude-x", System: "sys", Messages: []types.Message{userText("hi"), assistantCall("c1"), toolResult("c1", "a")}}
	wire := wireOf(t, req, BuildAnthropicParamsOptions{Compat: AnthropicCompat{SupportsPromptCaching: &off}})
	if wire["system"] != "sys" {
		t.Errorf("with caching off the system prompt stays a plain string, got %#v", wire["system"])
	}
	if _, total := breakpointsOf(wire); total != 0 {
		t.Errorf("%d breakpoints with caching off", total)
	}
	raw, _ := json.Marshal(wire)
	if strings.Contains(string(raw), "cache_control") {
		t.Errorf("cache_control found in a request with caching off: %s", raw)
	}
}

func TestAnthropicProviderSendsCacheControlUnlessOffForTheModel(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.Header().Set("content-type", "text/event-stream")
		for _, ev := range []string{
			`{"type":"message_start","message":{"usage":{"input_tokens":1}}}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`,
			`{"type":"message_stop"}`,
		} {
			_, _ = io.WriteString(w, "data: "+ev+"\n\n")
		}
	}))
	defer srv.Close()

	off := false
	p := NewAnthropicProvider(AnthropicOptions{
		APIKey:  "k",
		BaseURL: srv.URL,
		ModelOverrides: map[string]AnthropicModelOverride{
			"no-cache-model": {Compat: AnthropicCompat{SupportsPromptCaching: &off}},
		},
	})

	runOnce(t, p, "claude-x")
	if !strings.Contains(body, `"cache_control":{"type":"ephemeral"}`) {
		t.Errorf("a request by default carries cache_control: %s", body)
	}
	runOnce(t, p, "no-cache-model")
	if strings.Contains(body, "cache_control") {
		t.Errorf("a model that turns caching off still got cache_control: %s", body)
	}
}
