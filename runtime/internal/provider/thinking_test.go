package provider

import (
	"reflect"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/internal/vault"
)

func TestResolveAnthropicThinkingEffortFollowsModelDocs(t *testing.T) {
	cases := []struct {
		model, effort        string
		wantMode, wantEffort string
	}{
		// max where the effort docs list it, else the next level they list.
		{"claude-opus-5-5", "max", "adaptive", "max"},
		{"claude-sonnet-4-6", "max", "adaptive", "max"},
		{"claude-opus-4-5-20251101", "max", "adaptive", "high"},
		{"claude-mythos-preview", "xhigh", "adaptive", "high"},
		{"claude-mythos-preview", "max", "adaptive", "max"},
		{"claude-opus-4-7", "xhigh", "adaptive", "xhigh"},
		{"claude-sonnet-4-6", "xhigh", "adaptive", "high"},
		// none: always-on models go to the lowest effort, others turn thinking off as their docs say.
		{"claude-opus-5-5", "none", "adaptive", "low"},
		{"claude-fable-5-2", "none", "adaptive", "low"},
		{"claude-sonnet-5-5", "none", "between_tools", "high"},
		{"claude-opus-5", "none", "disabled", "high"},
		{"claude-haiku-5-5", "none", "disabled", "high"},
		{"claude-sonnet-5", "none", "disabled", "high"},
		{"claude-opus-4-7", "none", "none", "high"},
		{"us.anthropic.claude-sonnet-5-5-v1:0", "none", "between_tools", "high"},
		// Models the docs table does not name keep what was asked.
		{"claude-opus-6", "max", "adaptive", "max"},
		{"claude-opus-6", "none", "none", "high"},
		{"claude-sonnet-4-20250514", "xhigh", "adaptive", "xhigh"},
		{"claude-opus-5-5", "minimal", "adaptive", "low"},
		{"claude-opus-5-5", "default", "", "high"},
	}
	for _, c := range cases {
		mode, effort := resolveAnthropicThinkingEffort("", "high", c.effort, c.model)
		if mode != c.wantMode || effort != c.wantEffort {
			t.Errorf("%s %s: got (%q, %q), want (%q, %q)", c.model, c.effort, mode, effort, c.wantMode, c.wantEffort)
		}
	}
}

// thinkingMode "none" on a provider says that its endpoint takes no thinking fields. A saved effort may only
// override that for models known to think.
func TestSavedEffortKeepsThinkingOffForUnknownModels(t *testing.T) {
	for _, effort := range []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"} {
		if mode, _ := resolveAnthropicThinkingEffort("none", "high", effort, "kimi-k3"); mode != "none" {
			t.Errorf("kimi-k3 %s: mode %q, want none", effort, mode)
		}
	}
	if mode, effort := resolveAnthropicThinkingEffort("none", "high", "medium", "claude-opus-5-5"); mode != "adaptive" || effort != "medium" {
		t.Errorf("claude-opus-5-5 medium: got (%q, %q), want (adaptive, medium)", mode, effort)
	}
}

func TestResolveOpenAIThinkingEffortFollowsModelPages(t *testing.T) {
	cases := []struct{ model, effort, want string }{
		{"gpt-6-astra", "none", "low"},
		{"gpt-6-astra", "minimal", "low"},
		{"gpt-6-astra", "max", "max"},
		{"gpt-6-astra-2026-05-01", "none", "low"},
		{"gpt-6.3-astra", "medium", "medium"},
		{"gpt-6-luna", "none", "none"},
		{"gpt-6-luna", "minimal", "low"},
		{"gpt-5.6-sol", "max", "max"},
		{"gpt-6.2-sol", "none", "low"},
		{"gpt-6.2-sol", "minimal", "low"},
		{"gpt-6.2-astra", "minimal", "low"},
		{"gpt-6.2-astra", "max", "max"},
		// Models without a row follow the values their GPT-5 version or o-series lists.
		{"gpt-5", "max", "high"},
		{"gpt-5-mini", "xhigh", "high"},
		{"gpt-5-nano-2025-08-07", "minimal", "minimal"},
		{"gpt-5-chat-latest", "high", ""},
		{"gpt-5.1", "xhigh", "high"},
		{"gpt-5.1", "minimal", "low"},
		{"gpt-5.2", "max", "xhigh"},
		{"openai/gpt-5.5", "max", "xhigh"},
		{"gpt-5.6-terra", "max", "max"},
		// GPT-6 and later keep the GPT-5.6 values: no model since GPT-5 takes minimal.
		{"gpt-6-sol", "minimal", "low"},
		{"gpt-6-sol", "none", "none"},
		{"gpt-6-sol", "max", "max"},
		{"gpt-7", "minimal", "low"},
		{"o4-mini", "max", "high"},
		{"o3", "minimal", "low"},
		// "none" keeps the version rule.
		{"gpt-5.2", "none", "none"},
		{"gpt-5", "none", ""},
		{"o3", "none", ""},
		{"gpt-6-astra-mini", "none", "none"},
		{"gpt-4o", "high", ""},
		// Models of other vendors keep what was asked.
		{"deepseek-v4-pro", "max", "max"},
		// DeepSeek turns thinking off with none from V4 on; R1 always thinks, and other vendors refuse the value.
		{"deepseek-v4.1-flash", "none", "none"},
		{"deepseek-ai/DeepSeek-V4-Pro", "none", "none"},
		{"deepseek-flash", "none", "none"},
		{"deepseek-r1", "none", ""},
		{"deepseek-v3", "none", ""},
		{"mistral-large-4", "none", ""},
		{"gpt-oss-120b", "max", "max"},
		{"gpt-oss-120b", "minimal", "minimal"},
		{"grok-4.7", "minimal", "minimal"},
	}
	for _, c := range cases {
		if got := resolveOpenAIThinkingEffort("", c.effort, c.model); got != c.want {
			t.Errorf("%s %s: got %q, want %q", c.model, c.effort, got, c.want)
		}
	}
}

// The models that the built-in openai provider suggests need a row from their model page: the rules for a whole GPT
// version let "none" through, and some GPT-6 models refuse a request that has it.
func TestBuiltinOpenAIModelsHaveKnownEfforts(t *testing.T) {
	cfg := vault.OpenProviderConfig(vault.ProviderConfigStoreOptions{Dir: t.TempDir()})
	def, ok := cfg.Get("openai")
	if !ok {
		t.Fatal("no built-in openai provider")
	}
	ids := []string{def.DefaultModel, types.OpenAIResponsesDefaultModel}
	for _, m := range def.Models {
		ids = append(ids, m.ID)
	}
	for _, id := range ids {
		if _, ok := lookupOpenAIModelEfforts(id); !ok {
			t.Errorf("%s has no row in openAIKnownModelEfforts", id)
		}
	}
}

func TestClampThinkingEffort(t *testing.T) {
	cases := []struct {
		level     string
		supported []string
		want      string
	}{
		{"none", []string{"low", "high"}, "low"},
		{"max", []string{"low", "medium", "high", "xhigh"}, "xhigh"},
		{"xhigh", []string{"low", "high"}, "high"},
		{"minimal", []string{"none", "low"}, "low"},
		{"high", []string{"high"}, "high"},
	}
	for _, c := range cases {
		if got := clampThinkingEffort(c.level, c.supported); got != c.want {
			t.Errorf("clamp(%s, %v) = %q, want %q", c.level, c.supported, got, c.want)
		}
	}
}

func TestApplyGoogleThinkingEffortMaxAndNone(t *testing.T) {
	var c GoogleCompat
	applyGoogleThinkingEffortForModel(&c, "max", "gemini-4-neon")
	if c.ThinkingLevel != "xhigh" {
		t.Fatalf("max on gemini-4-neon: got %q, want xhigh", c.ThinkingLevel)
	}
	c = GoogleCompat{}
	applyGoogleThinkingEffortForModel(&c, "max", "gemini-4-argon")
	if c.ThinkingLevel != "high" {
		t.Fatalf("max on gemini-4-argon: got %q, want high", c.ThinkingLevel)
	}
	c = GoogleCompat{}
	applyGoogleThinkingEffortForModel(&c, "none", "gemini-4-argon")
	if c.ThinkingLevel != "low" || c.IncludeThoughts == nil || *c.IncludeThoughts {
		t.Fatalf("none on gemini-4-argon: got level %q thoughts %v, want low without thoughts", c.ThinkingLevel, c.IncludeThoughts)
	}
	c = GoogleCompat{}
	applyGoogleThinkingEffortForModel(&c, "max", "gemini-2.5-pro")
	if c.ThinkingBudget == nil || *c.ThinkingBudget != 32768 {
		t.Fatalf("max on gemini-2.5-pro: got %v, want 32768", c.ThinkingBudget)
	}
}

// An alias names no version, so it must get a level that every model it may point to takes.
func TestGoogleLatestAliasesGetALevelEveryVersionTakes(t *testing.T) {
	for _, c := range []struct{ model, want string }{
		{"gemini-flash-latest", "low"},
		{"gemini-pro-latest", "low"},
		{"gemini-flash-lite-latest", "minimal"},
	} {
		for _, effort := range []string{"none", "minimal"} {
			var compat GoogleCompat
			applyGoogleThinkingEffortForModel(&compat, effort, c.model)
			if compat.ThinkingLevel != c.want {
				t.Errorf("%s on %s: got %q, want %q", effort, c.model, compat.ThinkingLevel, c.want)
			}
		}
	}
}

func TestTurnsOffDeepSeekThinking(t *testing.T) {
	if !turnsOffDeepSeekThinking("https://api.deepseek.com/v1", "none") {
		t.Fatal("none on api.deepseek.com should send thinking.type=disabled")
	}
	if turnsOffDeepSeekThinking("https://api.deepseek.com/v1", "low") {
		t.Fatal("low on api.deepseek.com should leave thinking on")
	}
	if turnsOffDeepSeekThinking("https://openrouter.ai/api/v1", "none") {
		t.Fatal("other hosts should not get the DeepSeek field")
	}
}

// The budget follows the saved level itself. output_config.effort has fewer levels, so it may get a lower one.
func TestClaude45BudgetFollowsTheSavedEffort(t *testing.T) {
	cases := []struct {
		model, effort string
		wantBudget    float64
		wantEffort    any
	}{
		{"claude-haiku-4-5", "minimal", 1024, nil},
		{"claude-haiku-4-5", "low", 4096, nil},
		{"claude-haiku-4-5", "default", 16384, nil},
		{"claude-sonnet-4-5", "xhigh", 32000, nil},
		{"claude-haiku-4-5", "max", 32000, nil},
		{"claude-opus-4-5", "minimal", 1024, "low"},
		{"claude-opus-4-5", "max", 32000, "high"},
	}
	for _, c := range cases {
		body := captureAnthropicTurn(t, AnthropicOptions{ThinkingEffort: c.effort}, types.TurnRequest{Model: c.model, Messages: []types.Message{userText("hi")}})
		thinking, _ := body["thinking"].(map[string]any)
		if thinking["type"] != "enabled" || thinking["budget_tokens"] != c.wantBudget {
			t.Errorf("%s %s: thinking = %v, want a budget of %v", c.model, c.effort, body["thinking"], c.wantBudget)
		}
		output, _ := body["output_config"].(map[string]any)
		if output["effort"] != c.wantEffort {
			t.Errorf("%s %s: output_config = %v, want effort %v", c.model, c.effort, body["output_config"], c.wantEffort)
		}
	}
}

// Gateways such as OpenRouter write claude-opus-5.5 where Anthropic writes claude-opus-5-5.
func TestDottedClaudeNamesGetTheSameRequest(t *testing.T) {
	names := map[string]string{
		"anthropic/claude-opus-5.5":       "claude-opus-5-5",
		"anthropic/claude-opus-5.5:batch": "claude-opus-5-5",
		"anthropic/claude-opus-5.5-fast":  "claude-opus-5-5",
		"anthropic/claude-sonnet-5.5":     "claude-sonnet-5-5",
		"anthropic/claude-haiku-5.5":      "claude-haiku-5-5",
		"anthropic/claude-fable-5.2":      "claude-fable-5-2",
		"anthropic/claude-opus-4.8":       "claude-opus-4-8",
		"anthropic/claude-opus-4.6":       "claude-opus-4-6",
		"anthropic/claude-opus-4.5":       "claude-opus-4-5",
		"anthropic/claude-sonnet-4.5":     "claude-sonnet-4-5",
		"anthropic/claude-haiku-4.5":      "claude-haiku-4-5",
	}
	for dotted, dashed := range names {
		for _, effort := range append([]string{"default"}, thinkingEffortOrder...) {
			send := func(model string) map[string]any {
				opts := AnthropicOptions{Compat: AnthropicCompat{ThinkingMode: "none"}, ThinkingEffort: effort}
				return captureAnthropicTurn(t, opts, types.TurnRequest{Model: model, Messages: []types.Message{userText("hi")}})
			}
			got, want := send(dotted), send(dashed)
			for _, field := range []string{"thinking", "output_config"} {
				if !reflect.DeepEqual(got[field], want[field]) {
					t.Errorf("%s %s: %s = %v, want %v as for %s", dotted, effort, field, got[field], want[field], dashed)
				}
			}
		}
	}
}

// A model marked as taking adaptive thinking gets the saved effort, also where its provider takes none by default.
func TestModelOverrideToAdaptiveSendsTheSavedEffort(t *testing.T) {
	opts := AnthropicOptions{
		Compat:         AnthropicCompat{ThinkingMode: "none"},
		ThinkingEffort: "low",
		ModelOverrides: map[string]AnthropicModelOverride{"qwen3.8-flash": {Compat: AnthropicCompat{ThinkingMode: "adaptive"}}},
	}
	body := captureAnthropicTurn(t, opts, types.TurnRequest{Model: "qwen3.8-flash", Messages: []types.Message{userText("hi")}})
	if output, _ := body["output_config"].(map[string]any); output["effort"] != "low" {
		t.Errorf("output_config = %v, want effort low", body["output_config"])
	}
	other := captureAnthropicTurn(t, opts, types.TurnRequest{Model: "qwen3.8-max", Messages: []types.Message{userText("hi")}})
	if other["thinking"] != nil || other["output_config"] != nil {
		t.Errorf("qwen3.8-max: thinking = %v, output_config = %v, want neither", other["thinking"], other["output_config"])
	}
}

func TestAnthropicLegacyModelsUseThinkingBudget(t *testing.T) {
	cases := []struct {
		model, effort string
		wantMode      string
	}{
		{"claude-opus-4-5-20251101", "high", "enabled"},
		{"claude-sonnet-4-5", "max", "enabled"},
		{"claude-haiku-4-5", "default", "enabled"},
		{"claude-haiku-4-5", "none", "none"},
		{"claude-opus-4-6", "high", "adaptive"},
	}
	for _, c := range cases {
		p := &AnthropicProvider{effort: "high", thinkingEffort: c.effort}
		compat, _, _ := p.effectiveConfig(c.model)
		if compat.ThinkingMode != c.wantMode {
			t.Errorf("%s %s: mode %q, want %q", c.model, c.effort, compat.ThinkingMode, c.wantMode)
		}
	}
	if got := anthropicThinkingBudget("low", 64000); got != 4096 {
		t.Errorf("low budget = %d, want 4096", got)
	}
	if got := anthropicThinkingBudget("max", 8000); got != 7999 {
		t.Errorf("max budget under 8000 max tokens = %d, want 7999", got)
	}
	if got := anthropicThinkingBudget("high", 1000); got != 0 {
		t.Errorf("budget under 1000 max tokens = %d, want 0", got)
	}
}
