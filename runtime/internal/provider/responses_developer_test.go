package provider

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

func responsesRequest() types.TurnRequest {
	return types.TurnRequest{
		Model:    "gpt-x",
		System:   "You are a careful assistant.",
		Messages: []types.Message{userText("hi")},
	}
}

func TestResponsesSystemPromptAsDeveloperMessage(t *testing.T) {
	yes, no := true, false
	tests := []struct {
		name          string
		baseURL       string
		flag          *bool
		wantDeveloper bool
	}{
		{"api.openai.com by default", "https://api.openai.com/v1", nil, true},
		{"api.openai.com, host in other case", "https://API.OpenAI.com/v1/", nil, true},
		{"another endpoint by default", "https://gateway.example.com/v1", nil, false},
		{"no base url by default", "", nil, false},
		{"another endpoint that opts in", "https://gateway.example.com/v1", &yes, true},
		{"api.openai.com that opts out", "https://api.openai.com/v1", &no, false},
		{"a lookalike host", "https://api.openai.com.evil.example/v1", nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			params := BuildOpenAIResponsesParams(responsesRequest(), BuildOpenAIResponsesParamsOptions{
				BaseURL: tc.baseURL,
				Compat:  OpenAIResponsesCompat{DeveloperInstructions: tc.flag},
			})
			raw, err := json.Marshal(params)
			if err != nil {
				t.Fatal(err)
			}
			var wire struct {
				Instructions string `json:"instructions"`
				Input        []struct {
					Type    string `json:"type"`
					Role    string `json:"role"`
					Content []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					} `json:"content"`
				} `json:"input"`
			}
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			if tc.wantDeveloper {
				if wire.Instructions != "" {
					t.Fatalf("instructions must not be sent as well: %q", wire.Instructions)
				}
				if len(wire.Input) != 2 {
					t.Fatalf("input has %d items, want the developer message and the user's", len(wire.Input))
				}
				first := wire.Input[0]
				if first.Type != "message" || first.Role != "developer" || len(first.Content) != 1 ||
					first.Content[0].Type != "input_text" || first.Content[0].Text != "You are a careful assistant." {
					t.Fatalf("first input item is not the developer message: %+v", first)
				}
				if wire.Input[1].Role != "user" {
					t.Fatalf("the developer message must come first, then the conversation: %+v", wire.Input)
				}
				return
			}
			if wire.Instructions != "You are a careful assistant." {
				t.Fatalf("instructions = %q", wire.Instructions)
			}
			if len(wire.Input) != 1 || wire.Input[0].Role != "user" {
				t.Fatalf("the input should be only the conversation: %+v", wire.Input)
			}
		})
	}

	t.Run("no system prompt adds nothing", func(t *testing.T) {
		req := responsesRequest()
		req.System = ""
		params := BuildOpenAIResponsesParams(req, BuildOpenAIResponsesParamsOptions{BaseURL: "https://api.openai.com/v1"})
		if _, has := params["instructions"]; has {
			t.Fatal("instructions sent without a system prompt")
		}
		if input := params["input"].([]json.RawMessage); len(input) != 1 {
			t.Fatalf("input has %d items, want 1", len(input))
		}
	})
}

func TestResponsesDeveloperInstructionsPerModelOverride(t *testing.T) {
	yes := true
	p := NewOpenAIResponsesProvider(OpenAIResponsesOptions{
		BaseURL: "https://gateway.example.com/v1",
		ModelOverrides: map[string]OpenAIResponsesModelOverride{
			"gpt-x": {Compat: OpenAIResponsesCompat{DeveloperInstructions: &yes}},
		},
	})
	compat, _ := p.effectiveCompat("gpt-x")
	if compat.DeveloperInstructions == nil || !*compat.DeveloperInstructions {
		t.Fatal("the model's override was not applied")
	}
	if other, _ := p.effectiveCompat("gpt-y"); other.DeveloperInstructions != nil {
		t.Fatal("the override leaked to another model")
	}
}

func TestAnthropicCacheTTLIsOnTheSystemBreakpointOnly(t *testing.T) {
	req := types.TurnRequest{Model: "claude-x", System: "sys", Messages: []types.Message{userText("hi"), assistantText("hello"), userText("more")}}

	t.Run("default leaves the breakpoints as they were", func(t *testing.T) {
		raw, _ := json.Marshal(wireOf(t, req, BuildAnthropicParamsOptions{}))
		if strings.Contains(string(raw), `"ttl"`) {
			t.Fatalf("a ttl appeared without being asked for: %s", raw)
		}
	})

	t.Run("one hour on the system prompt", func(t *testing.T) {
		wire := wireOf(t, req, BuildAnthropicParamsOptions{Compat: AnthropicCompat{CacheTTL: "1h"}})
		system := wire["system"].([]any)[0].(map[string]any)["cache_control"].(map[string]any)
		if system["type"] != "ephemeral" || system["ttl"] != "1h" {
			t.Fatalf("system breakpoint = %v", system)
		}
		// The longer lifetime has to come first, so the message breakpoints keep the default.
		for i, m := range wire["messages"].([]any) {
			for _, b := range m.(map[string]any)["content"].([]any) {
				if cc, ok := b.(map[string]any)["cache_control"].(map[string]any); ok && cc["ttl"] != nil {
					t.Fatalf("message %d carries a ttl: %v", i, cc)
				}
			}
		}
	})

	t.Run("an empty system prompt stays plain", func(t *testing.T) {
		noSystem := req
		noSystem.System = ""
		wire := wireOf(t, noSystem, BuildAnthropicParamsOptions{Compat: AnthropicCompat{CacheTTL: "1h"}})
		if wire["system"] != "" {
			t.Fatalf("system = %#v", wire["system"])
		}
	})

	t.Run("the model override wins", func(t *testing.T) {
		p := NewAnthropicProvider(AnthropicOptions{
			Compat:         AnthropicCompat{CacheTTL: "5m"},
			ModelOverrides: map[string]AnthropicModelOverride{"claude-x": {Compat: AnthropicCompat{CacheTTL: "1h"}}},
		})
		if got, _ := p.effectiveCompat("claude-x"); got.CacheTTL != "1h" {
			t.Fatalf("ttl for the overridden model = %q", got.CacheTTL)
		}
		if got, _ := p.effectiveCompat("claude-y"); got.CacheTTL != "5m" {
			t.Fatalf("ttl for another model = %q", got.CacheTTL)
		}
	})
}
