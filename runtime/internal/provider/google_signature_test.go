package provider

import (
	"crypto/sha256"
	"encoding/json"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/types"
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

// historyWithParallelCalls is a conversation from another provider: a step with two parallel calls, then a second
// step with one.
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

func functionCallParts(contents []GoogleContent) []map[string]any {
	var out []map[string]any
	for _, c := range contents {
		for _, p := range c.Parts {
			if _, ok := p["functionCall"]; ok {
				out = append(out, p)
			}
		}
	}
	return out
}

func TestGooglePlaceholderThoughtSignatures(t *testing.T) {
	build := func(model string) []GoogleContent {
		params := BuildGoogleParams(types.TurnRequest{Model: model, Messages: historyWithParallelCalls()}, BuildGoogleParamsOptions{})
		return params["contents"].([]GoogleContent)
	}

	t.Run("gemini 3 gets the placeholder on the first call of each step only", func(t *testing.T) {
		calls := functionCallParts(build("gemini-3-pro"))
		if len(calls) != 3 {
			t.Fatalf("%d function calls, want 3", len(calls))
		}
		if calls[0]["thoughtSignature"] != googleSkipThoughtSignature {
			t.Fatalf("the first call of step one has no placeholder: %v", calls[0])
		}
		if _, has := calls[1]["thoughtSignature"]; has {
			t.Fatalf("a parallel call after the first must not carry one: %v", calls[1])
		}
		if calls[2]["thoughtSignature"] != googleSkipThoughtSignature {
			t.Fatalf("the first call of step two has no placeholder: %v", calls[2])
		}
	})

	t.Run("older models are left alone", func(t *testing.T) {
		for _, p := range functionCallParts(build("gemini-2.5-pro")) {
			if _, has := p["thoughtSignature"]; has {
				t.Fatalf("a placeholder was added for a model that does not ask for it: %v", p)
			}
		}
	})

	t.Run("a signature that is already there is kept", func(t *testing.T) {
		contents := []GoogleContent{{Role: "model", Parts: []map[string]any{
			{"functionCall": map[string]any{"name": "read"}, "thoughtSignature": "real-signature"},
			{"functionCall": map[string]any{"name": "read"}},
		}}}
		addPlaceholderThoughtSignatures(contents)
		if contents[0].Parts[0]["thoughtSignature"] != "real-signature" {
			t.Fatalf("the real signature was replaced: %v", contents[0].Parts[0])
		}
		if _, has := contents[0].Parts[1]["thoughtSignature"]; has {
			t.Fatal("the second call must not get one")
		}
	})

	t.Run("text before the call does not get it", func(t *testing.T) {
		contents := []GoogleContent{{Role: "model", Parts: []map[string]any{
			{"text": "let me look"},
			{"functionCall": map[string]any{"name": "read"}},
		}}}
		addPlaceholderThoughtSignatures(contents)
		if _, has := contents[0].Parts[0]["thoughtSignature"]; has {
			t.Fatal("the text part must not carry the signature")
		}
		if contents[0].Parts[1]["thoughtSignature"] != googleSkipThoughtSignature {
			t.Fatal("the call did not get the placeholder")
		}
	})

	t.Run("the request is the same bytes every time", func(t *testing.T) {
		// The prompt cache and the explicit Google cache are keyed by the request, so it must not vary.
		a, _ := json.Marshal(build("gemini-3-pro"))
		b, _ := json.Marshal(build("gemini-3-pro"))
		if sha256.Sum256(a) != sha256.Sum256(b) {
			t.Fatal("two builds of the same request differ")
		}
	})

	t.Run("the conversion on its own is not changed", func(t *testing.T) {
		// ToGoogleContents is pinned by the compatibility fixtures; the placeholder is added after it.
		for _, p := range functionCallParts(ToGoogleContents(historyWithParallelCalls(), "gemini-3-pro", "google")) {
			if _, has := p["thoughtSignature"]; has {
				t.Fatalf("ToGoogleContents added a signature: %v", p)
			}
		}
	})
}
