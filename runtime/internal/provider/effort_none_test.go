package provider

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// The table says what becomes of the effort "none": "off" (the model does not think), "unsent" (nothing is sent,
// so it may think) or "lowest" (its lowest level is sent). The panel repeats these rules in noneEffect to warn the
// user, and packages/panel/test/lib.test.ts checks it against the same file.
func TestEffortNoneTableSharedWithThePanel(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "effort-none.json"))
	if err != nil {
		t.Fatal(err)
	}
	var table map[string]map[string][]string
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatal(err)
	}
	effects := map[string]func(model string) string{
		"openai-completions":   openAINoneEffect,
		"anthropic-messages":   anthropicNoneEffect,
		"google-generative-ai": googleNoneEffect,
	}
	if len(table) != len(effects) {
		t.Errorf("the table has %d APIs, want %d", len(table), len(effects))
	}
	listed := map[string]bool{}
	for api, effect := range effects {
		if len(table[api]) == 0 {
			t.Errorf("no models for %s", api)
		}
		for want, models := range table[api] {
			for _, model := range models {
				listed[model] = true
				if got := effect(model); got != want {
					t.Errorf("%s %s: got %s, the table says %s", api, model, got, want)
				}
			}
		}
	}

	// A model that the kernel learns about needs a row, so that the panel's test sees it too.
	for model := range openAIKnownModelEfforts {
		if !listed[model] {
			t.Errorf("%s has no row in the table", model)
		}
	}
	for _, family := range []string{"opus", "sonnet", "haiku"} {
		for major := 3; major <= 9; major++ {
			for minor := range 10 {
				model := fmt.Sprintf("claude-%s-%d-%d", family, major, minor)
				if minor == 0 {
					model = fmt.Sprintf("claude-%s-%d", family, major)
				}
				if anthropicCapsFor(model).known && !listed[model] {
					t.Errorf("%s has no row in the table", model)
				}
			}
		}
	}
}

func openAINoneEffect(model string) string {
	switch resolveOpenAIThinkingEffort("", "none", model) {
	case "none":
		return "off"
	case "":
		if isKnownNonReasoningOpenAIModel(normalizeModelSlug(model)) {
			return "off"
		}
		return "unsent"
	default:
		return "lowest"
	}
}

func anthropicNoneEffect(model string) string {
	mode, _ := resolveAnthropicThinkingEffort("", "", "none", model)
	switch {
	case mode == anthropicThinkingAdaptive:
		return "lowest"
	case mode == anthropicThinkingNone && !anthropicCapsFor(model).known:
		return "unsent"
	default:
		return "off"
	}
}

func googleNoneEffect(model string) string {
	var compat GoogleCompat
	applyGoogleThinkingEffortForModel(&compat, "none", model)
	if compat.ThinkingLevel != "" || (compat.ThinkingBudget != nil && *compat.ThinkingBudget > 0) {
		return "lowest"
	}
	return "off"
}
