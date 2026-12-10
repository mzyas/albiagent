package vault

import "testing"

func TestAnthropicCompatPromptCachingSwitch(t *testing.T) {
	entry := func(compat map[string]any) map[string]any {
		return map[string]any{
			"api":          "anthropic-messages",
			"baseURL":      "https://gateway.example.com",
			"auth":         "api-key",
			"defaultModel": "claude-x",
			"compat":       compat,
		}
	}
	resolve := func(compat map[string]any) ResolvedProviderDefinition {
		t.Helper()
		clean, err := ValidateProviderEntryMap("gw", entry(compat))
		if err != nil {
			t.Fatal(err)
		}
		def, err := resolveOne("gw", &clean)
		if err != nil {
			t.Fatal(err)
		}
		return def
	}

	// Left out, it stays unset, which the adapter reads as on: a provider written before it existed keeps working.
	if got := resolve(map[string]any{"thinkingMode": "none"}).Compat.SupportsPromptCaching; got != nil {
		t.Fatalf("an entry that does not mention it must leave it unset, got %v", *got)
	}
	if got := resolve(map[string]any{"supportsPromptCaching": false}).Compat.SupportsPromptCaching; got == nil || *got {
		t.Fatalf("supportsPromptCaching: false was lost on the way through: %v", got)
	}
	if got := resolve(map[string]any{"supportsPromptCaching": true}).Compat.SupportsPromptCaching; got == nil || !*got {
		t.Fatalf("supportsPromptCaching: true was lost on the way through: %v", got)
	}

	if _, err := ValidateProviderEntryMap("gw", entry(map[string]any{"supportsPromptCaching": "no"})); err == nil {
		t.Fatal("a value that is not a boolean must be rejected")
	}
}

func TestGoogleCompatExplicitCachingSwitch(t *testing.T) {
	entry := func(compat map[string]any, models ...any) map[string]any {
		out := map[string]any{
			"api":          "google-generative-ai",
			"baseURL":      "https://generativelanguage.googleapis.com/v1beta",
			"auth":         "api-key",
			"defaultModel": "gemini-2.5-pro",
			"compat":       compat,
		}
		if len(models) > 0 {
			out["models"] = models
		}
		return out
	}
	resolve := func(compat map[string]any, models ...any) ResolvedProviderDefinition {
		t.Helper()
		clean, err := ValidateProviderEntryMap("gem", entry(compat, models...))
		if err != nil {
			t.Fatal(err)
		}
		def, err := resolveOne("gem", &clean)
		if err != nil {
			t.Fatal(err)
		}
		return def
	}

	// Left out, it stays unset, which the adapter reads as off: implicit caching handles the rest for free.
	if got := resolve(map[string]any{"includeThoughts": true}).Compat.ExplicitCaching; got != nil {
		t.Fatalf("an entry that does not mention explicitCaching must leave it unset, got %v", *got)
	}
	if got := resolve(map[string]any{"explicitCaching": true}).Compat.ExplicitCaching; got == nil || !*got {
		t.Fatalf("explicitCaching: true was lost on the way through: %v", got)
	}
	if got := resolve(map[string]any{"explicitCaching": false}).Compat.ExplicitCaching; got == nil || *got {
		t.Fatalf("explicitCaching: false was lost on the way through: %v", got)
	}

	if _, err := ValidateProviderEntryMap("gem", entry(map[string]any{"explicitCaching": "yes"})); err == nil {
		t.Fatal("a non-boolean explicitCaching value must be rejected")
	}

	// Per-model override survives validation and resolution, and rejects non-booleans.
	withModel := resolve(
		map[string]any{"includeThoughts": true},
		map[string]any{"id": "gemini-2.5-pro", "compat": map[string]any{"explicitCaching": true}},
	)
	if len(withModel.Models) != 1 || withModel.Models[0].Compat == nil || withModel.Models[0].Compat.ExplicitCaching == nil || !*withModel.Models[0].Compat.ExplicitCaching {
		t.Fatalf("model compat explicitCaching: true was lost: %+v", withModel.Models)
	}
	if _, err := ValidateProviderEntryMap("gem", entry(
		map[string]any{"includeThoughts": true},
		map[string]any{"id": "gemini-2.5-pro", "compat": map[string]any{"explicitCaching": "yes"}},
	)); err == nil {
		t.Fatal("a non-boolean explicitCaching value on a model must be rejected")
	}
}

func TestAnthropicCompatCacheTTL(t *testing.T) {
	entry := func(compat map[string]any) map[string]any {
		return map[string]any{
			"api": "anthropic-messages", "baseURL": "https://gateway.example.com", "auth": "api-key",
			"defaultModel": "claude-x", "compat": compat,
		}
	}
	resolve := func(compat map[string]any) ResolvedProviderDefinition {
		t.Helper()
		clean, err := ValidateProviderEntryMap("gw", entry(compat))
		if err != nil {
			t.Fatal(err)
		}
		def, err := resolveOne("gw", &clean)
		if err != nil {
			t.Fatal(err)
		}
		return def
	}
	if got := resolve(map[string]any{"thinkingMode": "none"}).Compat.CacheTTL; got != "" {
		t.Fatalf("an entry that does not mention cacheTTL must leave it empty, got %q", got)
	}
	for _, ttl := range []string{"5m", "1h"} {
		if got := resolve(map[string]any{"cacheTTL": ttl}).Compat.CacheTTL; got != ttl {
			t.Fatalf("cacheTTL %q came through as %q", ttl, got)
		}
	}
	for _, bad := range []any{"2h", "1H", "", 3600, true} {
		if _, err := ValidateProviderEntryMap("gw", entry(map[string]any{"cacheTTL": bad})); err == nil {
			t.Fatalf("cacheTTL %v must be rejected", bad)
		}
	}
	// A model's own compat overrides the provider's.
	merged := mergeCompat(ProviderCompat{CacheTTL: "5m"}, ProviderCompat{CacheTTL: "1h"})
	if merged.CacheTTL != "1h" {
		t.Fatalf("merged cacheTTL = %q, want 1h", merged.CacheTTL)
	}
	if kept := mergeCompat(ProviderCompat{CacheTTL: "1h"}, ProviderCompat{}); kept.CacheTTL != "1h" {
		t.Fatalf("an override that says nothing must keep cacheTTL, got %q", kept.CacheTTL)
	}
}

func TestResponsesCompatDeveloperInstructionsSwitch(t *testing.T) {
	entry := func(compat map[string]any) map[string]any {
		return map[string]any{
			"api": "openai-responses", "baseURL": "https://gateway.example.com/v1", "auth": "api-key",
			"defaultModel": "gpt-x", "compat": compat,
		}
	}
	resolve := func(compat map[string]any) ResolvedProviderDefinition {
		t.Helper()
		clean, err := ValidateProviderEntryMap("gw", entry(compat))
		if err != nil {
			t.Fatal(err)
		}
		def, err := resolveOne("gw", &clean)
		if err != nil {
			t.Fatal(err)
		}
		return def
	}
	if got := resolve(map[string]any{"store": false}).Compat.DeveloperInstructions; got != nil {
		t.Fatalf("an entry that does not mention it must leave it unset, got %v", *got)
	}
	if got := resolve(map[string]any{"developerInstructions": true}).Compat.DeveloperInstructions; got == nil || !*got {
		t.Fatalf("developerInstructions: true was lost: %v", got)
	}
	if got := resolve(map[string]any{"developerInstructions": false}).Compat.DeveloperInstructions; got == nil || *got {
		t.Fatalf("developerInstructions: false was lost: %v", got)
	}
	if _, err := ValidateProviderEntryMap("gw", entry(map[string]any{"developerInstructions": "yes"})); err == nil {
		t.Fatal("a value that is not a boolean must be rejected")
	}
	// Another wire protocol does not know the field.
	other := map[string]any{
		"api": "anthropic-messages", "baseURL": "https://gateway.example.com", "auth": "api-key",
		"defaultModel": "claude-x", "compat": map[string]any{"developerInstructions": true},
	}
	if _, err := ValidateProviderEntryMap("gw", other); err == nil {
		t.Fatal("developerInstructions must be rejected for a protocol that has no such thing")
	}
}
