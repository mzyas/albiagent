package vault

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

func TestProviderPresetsAreValid(t *testing.T) {
	presets := ProviderPresets()
	if len(presets) == 0 {
		t.Fatal("the preset catalog is empty")
	}
	seen := map[string]bool{}
	for _, p := range presets {
		if seen[p.ID] {
			t.Errorf("preset id %q is listed twice", p.ID)
		}
		seen[p.ID] = true
		if !IsValidProviderID(p.ID) || IsBuiltinProviderID(p.ID) {
			t.Errorf("preset id %q must be a valid id that is not a built-in provider", p.ID)
		}
		if strings.TrimSpace(p.Name) == "" {
			t.Errorf("preset %q has no name", p.ID)
		}
		if msg := BaseURLProblem(p.BaseURL, p.API); msg != "" {
			t.Errorf("preset %q base URL is rejected: %s", p.ID, msg)
		}

		// What gets stored must pass the same checks as a provider typed in by hand.
		raw, err := p.entry()
		if err != nil {
			t.Fatalf("preset %q: %v", p.ID, err)
		}
		clean, err := ValidateProviderEntryMap(p.ID, raw)
		if err != nil {
			t.Errorf("preset %q does not validate: %v", p.ID, err)
			continue
		}
		def, err := resolveOne(p.ID, &clean)
		if err != nil {
			t.Errorf("preset %q does not resolve: %v", p.ID, err)
			continue
		}
		if def.API != p.API || def.Auth != p.Auth || def.BaseURL != p.BaseURL || def.DefaultModel != p.DefaultModel {
			t.Errorf("preset %q changed on the way through validation: %+v", p.ID, def)
		}

		ids := map[string]bool{}
		for _, m := range def.Models {
			if m.ID == "" || ids[m.ID] {
				t.Errorf("preset %q lists model %q twice or blank", p.ID, m.ID)
			}
			ids[m.ID] = true
		}
		if !ids[p.DefaultModel] {
			t.Errorf("preset %q: default model %q is not in its model list", p.ID, p.DefaultModel)
		}
	}
	if _, ok := FindProviderPreset("no-such-preset"); ok {
		t.Fatal("found a preset that does not exist")
	}
}

func TestProviderPresetsReturnsACopy(t *testing.T) {
	first := ProviderPresets()
	first[0].Name = "changed"
	first[0].Models[0].ID = "changed"
	again := ProviderPresets()
	if again[0].Name == "changed" || again[0].Models[0].ID == "changed" {
		t.Fatal("changing the returned catalog changed the next one")
	}
}

func TestBuiltinProvidersListModels(t *testing.T) {
	for _, def := range DefaultProviderDefinitions() {
		if !slices.ContainsFunc(def.Models, func(m ProviderModelConfig) bool { return m.ID == def.DefaultModel }) {
			t.Errorf("built-in %q: default model %q is not in its model list", def.ID, def.DefaultModel)
		}
	}

	// An override in providers.json that says nothing about models keeps the suggestions; one that lists
	// models replaces them.
	keep, err := resolveOne("openai", &ProviderConfigEntry{BaseURL: "https://proxy.example.com/v1"})
	if err != nil || len(keep.Models) == 0 {
		t.Fatalf("override without models should keep the built-in list: %+v %v", keep.Models, err)
	}
	replaced, err := resolveOne("openai", &ProviderConfigEntry{Models: []ProviderModelConfig{{ID: "only-this"}}})
	if err != nil || len(replaced.Models) != 1 || replaced.Models[0].ID != "only-this" {
		t.Fatalf("override with models should replace the list: %+v %v", replaced.Models, err)
	}
}

func TestPresetEntry(t *testing.T) {
	id, entry, err := PresetEntry(map[string]any{"preset": "deepseek"})
	if err != nil || id != "deepseek" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	if entry["api"] != string(types.WireAPIOpenAICompletions) || entry["baseURL"] != "https://api.deepseek.com/v1" || entry["defaultModel"] != "deepseek-v4-flash" {
		t.Fatalf("unexpected entry: %v", entry)
	}
	if _, has := entry["apiKey"]; has {
		t.Fatal("a preset must never carry a key")
	}

	// Overrides apply; blank ones are ignored.
	id, entry, err = PresetEntry(map[string]any{
		"preset": "deepseek", "id": " deepseek-2 ", "name": "Work DeepSeek", "baseURL": "https://proxy.example.com/v1", "defaultModel": "",
	})
	if err != nil || id != "deepseek-2" {
		t.Fatalf("id=%q err=%v", id, err)
	}
	if entry["name"] != "Work DeepSeek" || entry["baseURL"] != "https://proxy.example.com/v1" || entry["defaultModel"] != "deepseek-v4-flash" {
		t.Fatalf("overrides not applied as expected: %v", entry)
	}

	// The expanded entry is what the store checks, so a bad override surfaces there.
	badID, bad, err := PresetEntry(map[string]any{"preset": "deepseek", "baseURL": "ftp://x"})
	if err != nil {
		t.Fatalf("a bad base URL is refused when the entry is stored, not while expanding: %v", err)
	}
	if _, err := ValidateProviderEntryMap(badID, bad); !IsCode(err, ErrInvalid) {
		t.Fatalf("expected the stored entry to be refused, got %v", err)
	}

	for name, body := range map[string]map[string]any{
		"no preset":         {},
		"blank preset":      {"preset": ""},
		"non-string preset": {"preset": 3},
		"unknown preset":    {"preset": "nope"},
		"a key":             {"preset": "deepseek", "apiKey": "sk-x"},
		"other field":       {"preset": "deepseek", "api": "anthropic-messages"},
		"non-string name":   {"preset": "deepseek", "name": 7},
		"built-in id":       {"preset": "deepseek", "id": "anthropic"},
		"invalid id":        {"preset": "deepseek", "id": "Bad Id"},
	} {
		if _, _, err := PresetEntry(body); !IsCode(err, ErrInvalid) {
			t.Errorf("%s: expected ErrInvalid, got %v", name, err)
		}
	}
}

func TestAddPresetProvider(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	vs, err := Open(ctx, VaultStoreOptions{Dir: dir, Protector: NewMemoryKeyProtector(true)})
	if err != nil {
		t.Fatal(err)
	}
	cfg := OpenProviderConfig(ProviderConfigStoreOptions{Dir: dir})
	mgr := NewSecretManager(SecretManagerOptions{Vault: vs, Config: cfg, Hook: &mockHook{}})

	status, err := mgr.AddPresetProvider(ctx, map[string]any{"preset": "ollama"})
	if err != nil {
		t.Fatal(err)
	}
	view, ok := status.Providers["ollama"]
	if !ok || view.API != types.WireAPIOpenAICompletions || view.Auth != types.AuthModeNone || view.Builtin {
		t.Fatalf("unexpected provider view: %+v ok=%v", view, ok)
	}
	if len(view.Models) == 0 || view.DefaultModel != "llama3.2" {
		t.Fatalf("the preset's models should come through: %+v", view)
	}
	if view.Compat.MaxTokensField != "max_tokens" {
		t.Fatalf("the preset's compat should come through: %+v", view.Compat)
	}

	// The same id again is refused, and what is there stays as it was.
	if _, err := mgr.AddPresetProvider(ctx, map[string]any{"preset": "ollama", "defaultModel": "other"}); !IsCode(err, ErrInvalid) {
		t.Fatalf("expected the taken id to be refused, got %v", err)
	}
	if got, _ := cfg.Get("ollama"); got.DefaultModel != "llama3.2" {
		t.Fatalf("the existing provider changed: %+v", got)
	}

	// Another id for the same vendor is fine.
	if _, err := mgr.AddPresetProvider(ctx, map[string]any{"preset": "ollama", "id": "ollama-gpu", "defaultModel": "qwen2.5-coder"}); err != nil {
		t.Fatal(err)
	}
	if got, ok := cfg.Get("ollama-gpu"); !ok || got.DefaultModel != "qwen2.5-coder" {
		t.Fatalf("second provider missing or wrong: %+v ok=%v", got, ok)
	}

	if _, err := mgr.AddPresetProvider(ctx, map[string]any{"preset": "nope"}); !IsCode(err, ErrInvalid) {
		t.Fatalf("expected an unknown preset to be refused, got %v", err)
	}

	noConfig := NewSecretManager(SecretManagerOptions{Vault: vs})
	if _, err := noConfig.AddPresetProvider(ctx, map[string]any{"preset": "ollama"}); !IsCode(err, ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable without a config store, got %v", err)
	}
}
