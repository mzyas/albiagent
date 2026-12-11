package provider

import (
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/pkg/llm"
)

func TestGeminiNeedsThoughtSignatures(t *testing.T) {
	tests := []struct {
		model string
		want  bool
	}{
		{"gemini-3-pro", true},
		{"gemini-3.8-flash", true},
		{"models/gemini-3-flash", true},
		{"projects/p/locations/l/publishers/google/models/gemini-3-pro", true},
		{"grp/gemini-3.8-flash", true},
		{"gemini-4-argon", true},
		{"gemini-10-ultra", true},
		{"gemini-2.5-pro", false},
		{"gemini-2.0-flash", false},
		{"gemini-1.5-pro", false},
		{"gemini-x", false},
		{"gemini-flash-latest", false},
		{"claude-opus-5-5", false},
		{"", false},
	}
	for _, tc := range tests {
		if got := geminiNeedsThoughtSignatures(tc.model); got != tc.want {
			t.Errorf("geminiNeedsThoughtSignatures(%q) = %v, want %v", tc.model, got, tc.want)
		}
	}
}

func historyWithParallelCalls() []types.Message {
	return []types.Message{
		{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "check both"}}},
		{Role: "assistant", Content: []types.ContentPart{
			{Type: "tool_call", ID: "a", Name: "read", Input: json.RawMessage(`{"p":1}`)},
			{Type: "tool_call", ID: "b", Name: "read", Input: json.RawMessage(`{"p":2}`)},
		}},
		{Role: "user", Content: []types.ContentPart{
			{Type: "tool_result", CallID: "a", Content: "one"},
			{Type: "tool_result", CallID: "b", Content: "two"},
		}},
		{Role: "assistant", Content: []types.ContentPart{{Type: "tool_call", ID: "c", Name: "read", Input: json.RawMessage(`{"p":3}`)}}},
		{Role: "user", Content: []types.ContentPart{{Type: "tool_result", CallID: "c", Content: "three"}}},
	}
}

func functionCallPartsFromWire(body map[string]any) []map[string]any {
	var out []map[string]any
	contents, _ := body["contents"].([]any)
	for _, item := range contents {
		c, _ := item.(map[string]any)
		parts, _ := c["parts"].([]any)
		for _, pItem := range parts {
			p, _ := pItem.(map[string]any)
			if _, ok := p["functionCall"]; ok {
				out = append(out, p)
			}
		}
	}
	return out
}

func captureGoogleWire(t *testing.T, model string, msgs []types.Message) []byte {
	t.Helper()
	var seen []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen, _ = io.ReadAll(r.Body)
		w.Header().Set("content-type", "text/event-stream")
		_, _ = io.WriteString(w, `data: {"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`+"\n\n")
	}))
	defer srv.Close()

	p := NewGoogleProvider(GoogleOptions{APIKey: "k", BaseURL: srv.URL + "/v1beta"})
	if _, err := p.RunTurn(t.Context(), types.TurnRequest{Model: model, Messages: msgs}, func(types.StreamEvent) {}); err != nil {
		t.Fatal(err)
	}
	return seen
}

func TestGooglePlaceholderThoughtSignatures(t *testing.T) {
	t.Run("gemini 3 gets the placeholder on the first call of each step only", func(t *testing.T) {
		var wire map[string]any
		if err := json.Unmarshal(captureGoogleWire(t, "gemini-3-pro", historyWithParallelCalls()), &wire); err != nil {
			t.Fatal(err)
		}
		calls := functionCallPartsFromWire(wire)
		if len(calls) != 3 {
			t.Fatalf("%d function calls, want 3", len(calls))
		}
		if calls[0]["thoughtSignature"] != "skip_thought_signature_validator" {
			t.Fatalf("the first call of step one has no placeholder: %v", calls[0])
		}
		if _, has := calls[1]["thoughtSignature"]; has {
			t.Fatalf("a parallel call after the first must not carry one: %v", calls[1])
		}
		if calls[2]["thoughtSignature"] != "skip_thought_signature_validator" {
			t.Fatalf("the first call of step two has no placeholder: %v", calls[2])
		}
	})

	t.Run("older models are left alone", func(t *testing.T) {
		var wire map[string]any
		if err := json.Unmarshal(captureGoogleWire(t, "gemini-2.5-pro", historyWithParallelCalls()), &wire); err != nil {
			t.Fatal(err)
		}
		for _, p := range functionCallPartsFromWire(wire) {
			if _, has := p["thoughtSignature"]; has {
				t.Fatalf("a placeholder was added for a model that does not ask for it: %v", p)
			}
		}
	})

	t.Run("a native signature that is already there is kept", func(t *testing.T) {
		nativePayload, _ := json.Marshal([]llm.Part{
			{Kind: llm.PartToolCall, ToolCallID: "a", ToolName: "read", ToolArgs: json.RawMessage(`{"p":1}`), Signature: "c2lnMQ=="},
			{Kind: llm.PartToolCall, ToolCallID: "b", ToolName: "read", ToolArgs: json.RawMessage(`{"p":2}`)},
		})
		msgs := []types.Message{
			{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}},
			{
				Role: "assistant",
				Content: []types.ContentPart{
					{Type: "tool_call", ID: "a", Name: "read", Input: json.RawMessage(`{"p":1}`)},
					{Type: "tool_call", ID: "b", Name: "read", Input: json.RawMessage(`{"p":2}`)},
				},
				Native: &types.NativePayload{Provider: "google", Model: "gemini-3-pro", API: string(types.WireAPIGoogleGenerativeAI), Payload: nativePayload},
			},
			{Role: "user", Content: []types.ContentPart{
				{Type: "tool_result", CallID: "a", Content: "one"},
				{Type: "tool_result", CallID: "b", Content: "two"},
			}},
		}
		var wire map[string]any
		if err := json.Unmarshal(captureGoogleWire(t, "gemini-3-pro", msgs), &wire); err != nil {
			t.Fatal(err)
		}
		calls := functionCallPartsFromWire(wire)
		if calls[0]["thoughtSignature"] != "c2lnMQ==" {
			t.Fatalf("the real signature was replaced: %v", calls[0])
		}
		if _, has := calls[1]["thoughtSignature"]; has {
			t.Fatal("the second call must not get one")
		}
	})

	t.Run("text before the call does not get it", func(t *testing.T) {
		msgs := []types.Message{
			{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}},
			{Role: "assistant", Content: []types.ContentPart{
				{Type: "text", Text: "let me look"},
				{Type: "tool_call", ID: "a", Name: "read", Input: json.RawMessage(`{"p":1}`)},
			}},
			{Role: "user", Content: []types.ContentPart{{Type: "tool_result", CallID: "a", Content: "one"}}},
		}
		var wire map[string]any
		if err := json.Unmarshal(captureGoogleWire(t, "gemini-3-pro", msgs), &wire); err != nil {
			t.Fatal(err)
		}
		parts := wire["contents"].([]any)[1].(map[string]any)["parts"].([]any)
		if _, has := parts[0].(map[string]any)["thoughtSignature"]; has {
			t.Fatal("the text part must not carry the signature")
		}
		if parts[1].(map[string]any)["thoughtSignature"] != "skip_thought_signature_validator" {
			t.Fatal("the call did not get the placeholder")
		}
	})

	t.Run("the request is the same bytes every time", func(t *testing.T) {
		a := captureGoogleWire(t, "gemini-3-pro", historyWithParallelCalls())
		b := captureGoogleWire(t, "gemini-3-pro", historyWithParallelCalls())
		if sha256.Sum256(a) != sha256.Sum256(b) {
			t.Fatal("two builds of the same request differ")
		}
	})
}
