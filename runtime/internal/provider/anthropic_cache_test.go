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

func formatAnthropicSSE(ev string) string {
	var meta struct {
		Type string `json:"type"`
	}
	if json.Unmarshal([]byte(ev), &meta) == nil && meta.Type != "" {
		return "event: " + meta.Type + "\ndata: " + ev + "\n\n"
	}
	return "data: " + ev + "\n\n"
}

func captureAnthropicWire(t *testing.T, compat AnthropicCompat, req types.TurnRequest) map[string]any {
	t.Helper()
	return captureAnthropicTurn(t, AnthropicOptions{Compat: compat}, req)
}

// captureAnthropicTurn runs one turn against a stub endpoint and returns the request body it got.
func captureAnthropicTurn(t *testing.T, opts AnthropicOptions, req types.TurnRequest) map[string]any {
	t.Helper()
	var wire map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &wire); err != nil {
			t.Fatalf("invalid wire json: %v", err)
		}
		w.Header().Set("content-type", "text/event-stream")
		for _, ev := range []string{
			`{"type":"message_start","message":{"usage":{"input_tokens":1}}}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`,
			`{"type":"message_stop"}`,
		} {
			_, _ = io.WriteString(w, formatAnthropicSSE(ev))
		}
	}))
	defer srv.Close()

	opts.APIKey, opts.BaseURL = "k", srv.URL
	p := NewAnthropicProvider(opts)
	if _, err := p.RunTurn(t.Context(), req, func(types.StreamEvent) {}); err != nil {
		t.Fatal(err)
	}
	return wire
}

func hasBreakpoint(block any) bool {
	m, ok := block.(map[string]any)
	if !ok {
		return false
	}
	cc, ok := m["cache_control"].(map[string]any)
	return ok && cc["type"] == "ephemeral"
}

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
	wire := captureAnthropicWire(t, AnthropicCompat{}, req)

	sys, ok := wire["system"].([]any)
	if !ok || len(sys) != 1 || !hasBreakpoint(sys[0]) || sys[0].(map[string]any)["text"] != "You are an agent." {
		t.Fatalf("the system prompt must be one text block that is a breakpoint, got %#v", wire["system"])
	}
	perMessage, total := breakpointsOf(wire)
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
		t.Errorf("%d breakpoints, want 3 (system and two messages)", total)
	}

	blocks := wire["messages"].([]any)[4].(map[string]any)["content"].([]any)
	last := blocks[len(blocks)-1].(map[string]any)
	contentBlocks, _ := last["content"].([]any)
	if last["type"] != "tool_result" || last["tool_use_id"] != "c2" || len(contentBlocks) != 1 || contentBlocks[0].(map[string]any)["text"] != "b" {
		t.Errorf("the marked tool result changed: %#v", last)
	}
}

func TestAnthropicRequestCachingHasNoBreakpointToPlace(t *testing.T) {
	wire := captureAnthropicWire(t, AnthropicCompat{}, types.TurnRequest{Model: "claude-x", System: "sys", Messages: []types.Message{userText("hi")}})
	if _, total := breakpointsOf(wire); total != 2 {
		t.Errorf("%d breakpoints, want 2", total)
	}

	wire = captureAnthropicWire(t, AnthropicCompat{}, types.TurnRequest{Model: "claude-x", Messages: []types.Message{userText("hi")}})
	if _, hasSys := wire["system"]; hasSys {
		t.Errorf("an empty system prompt must be omitted, got %#v", wire["system"])
	}
	if _, total := breakpointsOf(wire); total != 1 {
		t.Errorf("%d breakpoints, want 1", total)
	}

	wire = captureAnthropicWire(t, AnthropicCompat{}, types.TurnRequest{Model: "claude-x", System: "sys", Messages: []types.Message{userText("hi"), assistantText("hello")}})
	perMessage, _ := breakpointsOf(wire)
	if perMessage[1] {
		t.Error("an assistant message must not be marked")
	}
}

func TestAnthropicRequestCachingCanBeSwitchedOff(t *testing.T) {
	off := false
	req := types.TurnRequest{Model: "claude-x", System: "sys", Messages: []types.Message{userText("hi"), assistantCall("c1"), toolResult("c1", "a")}}
	wire := captureAnthropicWire(t, AnthropicCompat{SupportsPromptCaching: &off}, req)
	sys, ok := wire["system"].([]any)
	if !ok || len(sys) != 1 || hasBreakpoint(sys[0]) {
		t.Errorf("with caching off system must have no cache_control, got %#v", wire["system"])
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
			_, _ = io.WriteString(w, formatAnthropicSSE(ev))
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
