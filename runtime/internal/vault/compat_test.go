package vault

import (
	"context"
	"strings"
	"testing"
)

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
	resolve := func(compat map[string]any) ResolvedProviderDefinition { return mustResolve(t, "gw", entry(compat)) }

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
		return mustResolve(t, "gem", entry(compat, models...))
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
	resolve := func(compat map[string]any) ResolvedProviderDefinition { return mustResolve(t, "gw", entry(compat)) }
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
	resolve := func(compat map[string]any) ResolvedProviderDefinition { return mustResolve(t, "gw", entry(compat)) }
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

// allowPlaintextCredentials is one switch for every wire API, and for the provider as a whole: its model list and
// its client are not per model.
func TestCompatAllowPlaintextCredentialsSwitch(t *testing.T) {
	entry := func(api string, compat map[string]any, models ...any) map[string]any {
		out := map[string]any{
			"api":          api,
			"baseURL":      "http://gateway.lan:8080/v1",
			"auth":         "api-key",
			"defaultModel": "m",
			"compat":       compat,
		}
		if len(models) > 0 {
			out["models"] = models
		}
		return out
	}

	for _, api := range []string{"anthropic-messages", "openai-completions", "openai-responses", "google-generative-ai"} {
		if got := mustResolve(t, "gw", entry(api, map[string]any{})).Compat.AllowPlaintextCredentials; got != nil {
			t.Errorf("%s: an entry that does not mention it must leave it unset, got %v", api, *got)
		}
		for _, want := range []bool{true, false} {
			got := mustResolve(t, "gw", entry(api, map[string]any{"allowPlaintextCredentials": want})).Compat.AllowPlaintextCredentials
			if got == nil || *got != want {
				t.Errorf("%s: allowPlaintextCredentials: %v was lost on the way through: %v", api, want, got)
			}
		}
		if _, err := ValidateProviderEntryMap("gw", entry(api, map[string]any{"allowPlaintextCredentials": "yes"})); err == nil {
			t.Errorf("%s: a value that is not a boolean must be rejected", api)
		}
		model := map[string]any{"id": "m", "compat": map[string]any{"allowPlaintextCredentials": true}}
		if _, err := ValidateProviderEntryMap("gw", entry(api, map[string]any{}, model)); err == nil {
			t.Errorf("%s: a model's compat must not take it", api)
		}
	}

	// An override of a built-in provider keeps the built-in compat and adds the switch.
	builtin := mustResolve(t, "anthropic", map[string]any{"compat": map[string]any{"allowPlaintextCredentials": true}})
	if got := builtin.Compat.AllowPlaintextCredentials; got == nil || !*got {
		t.Fatalf("a built-in override lost allowPlaintextCredentials: %v", got)
	}
	if builtin.Compat.ThinkingMode == "" {
		t.Fatal("a built-in override lost the built-in compat")
	}
	cloned := cloneCompat(builtin.Compat)
	*cloned.AllowPlaintextCredentials = false
	if !*builtin.Compat.AllowPlaintextCredentials {
		t.Fatal("cloneCompat shares the switch with the original")
	}
}

// A provider whose key would go over plain http:// to another machine cannot work, key or no key: the provider's
// client refuses every such request. So it has a base URL problem up front, before anyone sends a turn.
func TestProblemWithPlaintextCredentials(t *testing.T) {
	const key, lan = "sk-problem-plaintext-0123456789", "http://gateway.lan:8080/v1"
	custom := func(baseURL, auth string, compat map[string]any) ResolvedProviderDefinition {
		return mustResolve(t, "lan", map[string]any{"api": "openai-completions", "baseURL": baseURL, "auth": auth, "defaultModel": "m", "compat": compat})
	}
	none := map[string]any{}
	keyed := &ProviderSecret{APIKey: key}
	builtin, err := resolveOne("openai", nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name    string
		def     ResolvedProviderDefinition
		entry   *ProviderSecret
		refused bool
	}{
		{"a key", custom(lan, "api-key", none), keyed, true},
		{"no key yet", custom(lan, "bearer", none), nil, true},
		{"turned off", custom(lan, "api-key", map[string]any{"allowPlaintextCredentials": false}), keyed, true},
		{"a base URL from the vault", builtin, &ProviderSecret{APIKey: key, BaseURL: "http://192.0.2.10/v1"}, true},
		{"allowed", custom(lan, "api-key", map[string]any{"allowPlaintextCredentials": true}), keyed, false},
		{"no key needed", custom(lan, "none", none), keyed, false},
		{"https://", custom("https://gateway.lan/v1", "api-key", none), keyed, false},
		{"127.0.0.1", custom("http://127.0.0.1:11434/v1", "api-key", none), keyed, false},
		{"localhost", custom("http://localhost:11434/v1", "api-key", none), keyed, false},
	} {
		prob := ProblemWith(nil, tc.def, tc.entry)
		if !tc.refused {
			if prob != nil {
				t.Errorf("%s: want no problem, got %+v", tc.name, prob)
			}
			continue
		}
		if prob == nil || prob.Cause != ProblemCauseBaseURL || !strings.Contains(prob.Message, "allowPlaintextCredentials") || strings.Contains(prob.Message, key) {
			t.Errorf("%s: want a base URL problem that says how to allow it, got %+v", tc.name, prob)
		}
	}
}

// While the vault is locked, the base URL it may hold in place of the one in providers.json is unknown, so the
// answer is "locked", never a guess from providers.json: the choice of provider must not depend on when it is asked.
func TestProblemWithPlaintextCredentialsWaitsForTheVault(t *testing.T) {
	ctx := context.Background()
	vs, err := Open(ctx, VaultStoreOptions{Dir: t.TempDir(), DisableProtector: true})
	if err != nil {
		t.Fatal(err)
	}
	pass, key, https := "test-passphrase-123", "sk-problem-locked-0123456789", "https://gateway.lan/v1"
	if err := vs.Initialize(ctx, &pass); err != nil {
		t.Fatal(err)
	}
	if err := vs.UpdateProvider(ctx, "lan", ProviderPatch{APIKey: &key, BaseURL: &https}); err != nil {
		t.Fatal(err)
	}
	def := mustResolve(t, "lan", map[string]any{"api": "openai-completions", "baseURL": "http://gateway.lan:8080/v1", "auth": "api-key", "defaultModel": "m"})

	if prob := ProblemWith(vs, def, vs.ProviderSecret("lan")); prob != nil {
		t.Fatalf("the vault's https:// base URL replaces the plain one: want no problem, got %+v", prob)
	}
	vs.Lock()
	if prob := ProblemWith(vs, def, vs.ProviderSecret("lan")); prob == nil || prob.Cause != ProblemCauseLocked {
		t.Fatalf("locked: want ProblemCauseLocked, got %+v", prob)
	}
}

// mustResolve validates raw as the providers.json entry for id and resolves it.
func mustResolve(t *testing.T, id string, raw map[string]any) ResolvedProviderDefinition {
	t.Helper()
	clean, err := ValidateProviderEntryMap(id, raw)
	if err != nil {
		t.Fatal(err)
	}
	def, err := resolveOne(id, &clean)
	if err != nil {
		t.Fatal(err)
	}
	return def
}
