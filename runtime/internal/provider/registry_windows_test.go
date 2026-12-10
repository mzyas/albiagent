package provider

import (
	"context"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/internal/vault"
)

func TestRegistryContextWindows(t *testing.T) {
	reg := NewRegistry().Register("p", func() types.Provider { return NewScriptedProvider(nil, "p") })
	if got := reg.ContextWindow("p", "m"); got != 0 {
		t.Fatalf("window before any is set = %d, want 0", got)
	}
	reg.SetContextWindows("p", map[string]int{"m": 64_000, "n": 1_000_000})
	if got := reg.ContextWindow("p", "m"); got != 64_000 {
		t.Fatalf("window = %d, want 64000", got)
	}
	if got := reg.ContextWindow("p", "other"); got != 0 {
		t.Fatalf("an unlisted model has window %d, want 0", got)
	}
	if got := reg.ContextWindow("q", "m"); got != 0 {
		t.Fatalf("an unknown provider has window %d, want 0", got)
	}

	// Re-registering a provider keeps its windows, so a configuration refresh leaves no gap...
	reg.Register("p", func() types.Provider { return NewScriptedProvider(nil, "p") })
	if got := reg.ContextWindow("p", "m"); got != 64_000 {
		t.Fatalf("re-registering lost the window: %d", got)
	}
	// ...and setting them again replaces the old ones.
	reg.SetContextWindows("p", map[string]int{"m": 32_000})
	if reg.ContextWindow("p", "m") != 32_000 || reg.ContextWindow("p", "n") != 0 {
		t.Fatal("SetContextWindows should replace what was known")
	}
	reg.Unregister("p")
	if got := reg.ContextWindow("p", "m"); got != 0 {
		t.Fatalf("an unregistered provider still has window %d", got)
	}

	var _ types.ContextWindowLookup = reg
}

func TestVaultRegistryTakesWindowsFromTheConfiguredModels(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	vs, err := vault.Open(ctx, vault.VaultStoreOptions{Dir: dir, Protector: vault.NewMemoryKeyProtector(true)})
	if err != nil {
		t.Fatal(err)
	}
	cfg := vault.OpenProviderConfig(vault.ProviderConfigStoreOptions{Dir: dir})
	if _, err := cfg.Upsert("mine", map[string]any{
		"name":         "Mine",
		"api":          "openai-completions",
		"baseURL":      "https://example.invalid/v1",
		"defaultModel": "big",
		"models": []any{
			map[string]any{"id": "big", "contextWindow": float64(256000)},
			map[string]any{"id": "plain"},
		},
	}, nil); err != nil {
		t.Fatal(err)
	}

	reg := CreateVaultRegistry(vs, nil, cfg)
	if got := reg.ContextWindow("mine", "big"); got != 256_000 {
		t.Fatalf("configured window = %d, want 256000", got)
	}
	if got := reg.ContextWindow("mine", "plain"); got != 0 {
		t.Fatalf("a model without a configured window has %d, want 0", got)
	}

	// A refresh with the window removed forgets it.
	if _, err := cfg.Upsert("mine", map[string]any{
		"name":         "Mine",
		"api":          "openai-completions",
		"baseURL":      "https://example.invalid/v1",
		"defaultModel": "big",
		"models":       []any{map[string]any{"id": "big"}},
	}, nil); err != nil {
		t.Fatal(err)
	}
	RegisterVaultProviders(reg, vs, nil, cfg)
	if got := reg.ContextWindow("mine", "big"); got != 0 {
		t.Fatalf("a window that was removed from the configuration is still %d", got)
	}
}
