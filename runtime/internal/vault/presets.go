package vault

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

// ProviderPreset is a ready-made provider for one vendor: the wire protocol, endpoint, authentication,
// compat toggles and a model list, so adding it takes a key and nothing else.
//
// A preset is a template, not a provider. Adding one writes an ordinary entry to providers.json (see
// PresetEntry), so everything downstream (the registry, the vault, the file format) treats it like any other
// provider and the preset itself leaves no trace on disk. A provider that fits no preset is added as a custom
// one: pick the wire API and fill in the endpoint by hand.
//
// The model lists are suggestions for the model picker, not a whitelist: any model ID can still be typed.
// Vendors rename and retire models, so these are short, prefer a vendor's moving "-latest" names, and are only
// the fallback: once a provider has a key, the picker asks the provider itself (provider.ListModels).
type ProviderPreset struct {
	ID           string                 `json:"id"`
	Name         string                 `json:"name"`
	API          types.WireAPI          `json:"api"`
	Auth         types.ProviderAuthMode `json:"auth"`
	BaseURL      string                 `json:"baseURL"`
	DefaultModel string                 `json:"defaultModel"`
	Models       []ProviderModelConfig  `json:"models"`
	Compat       ProviderCompat         `json:"compat"`
}

func intPtr(n int) *int { return &n }

// modelList lists model IDs with no further facts.
func modelList(ids ...string) []ProviderModelConfig {
	out := make([]ProviderModelConfig, len(ids))
	for i, id := range ids {
		out[i] = ProviderModelConfig{ID: id}
	}
	return out
}

// openAICompat is the OpenAI Chat Completions toggles most compatible endpoints need: the legacy
// max_tokens field, which they all accept, and whether the endpoint takes stream_options for usage.
func openAICompat(usageInStreaming bool) ProviderCompat {
	c := defaultOpenAICompat()
	c.MaxTokensField = "max_tokens"
	c.SupportsUsageInStreaming = boolPtr(usageInStreaming)
	return c
}

// providerPresets builds the catalog afresh, so no caller can change another's copy. Built-in providers
// (BuiltinProviderIDs) are not listed: they exist already.
func providerPresets() []ProviderPreset {
	return []ProviderPreset{
		{
			ID:      "google",
			Name:    "Google Gemini",
			API:     types.WireAPIGoogleGenerativeAI,
			Auth:    types.AuthModeAPIKey,
			BaseURL: types.GoogleDefaultBaseURL,
			// The "-latest" names follow Google's newest model of each kind, so they do not go stale the way a
			// version number does.
			DefaultModel: "gemini-pro-latest",
			Models:       modelList("gemini-pro-latest", "gemini-flash-latest"),
			Compat:       defaultGoogleCompat(),
		},
		{
			ID:      "deepseek",
			Name:    "DeepSeek",
			API:     types.WireAPIOpenAICompletions,
			Auth:    types.AuthModeAPIKey,
			BaseURL: "https://api.deepseek.com/v1",
			// The V4 models replaced deepseek-chat and deepseek-reasoner, which DeepSeek retired in July 2026.
			DefaultModel: "deepseek-v4-flash",
			Models: []ProviderModelConfig{
				{ID: "deepseek-v4-flash", ContextWindow: intPtr(1_000_000)},
				{ID: "deepseek-v4-pro", ContextWindow: intPtr(1_000_000)},
			},
			Compat: openAICompat(true),
		},
		{
			ID:           "openrouter",
			Name:         "OpenRouter",
			API:          types.WireAPIOpenAICompletions,
			Auth:         types.AuthModeAPIKey,
			BaseURL:      "https://openrouter.ai/api/v1",
			DefaultModel: "openrouter/auto",
			// OpenRouter serves hundreds of models under vendor/name IDs; type the one you want.
			Models: modelList("openrouter/auto"),
			Compat: openAICompat(true),
		},
		{
			ID:           "mistral",
			Name:         "Mistral",
			API:          types.WireAPIOpenAICompletions,
			Auth:         types.AuthModeAPIKey,
			BaseURL:      "https://api.mistral.ai/v1",
			DefaultModel: "mistral-large-latest",
			Models:       modelList("mistral-large-latest", "mistral-medium-latest", "codestral-latest"),
			Compat:       openAICompat(false),
		},
		{
			ID:           "qwen",
			Name:         "Alibaba Qwen (DashScope)",
			API:          types.WireAPIOpenAICompletions,
			Auth:         types.AuthModeAPIKey,
			BaseURL:      "https://dashscope.aliyuncs.com/compatible-mode/v1",
			DefaultModel: "qwen-plus",
			Models:       modelList("qwen-plus", "qwen3-max"),
			Compat:       openAICompat(true),
		},
		{
			ID:           "ollama",
			Name:         "Ollama (local)",
			API:          types.WireAPIOpenAICompletions,
			Auth:         types.AuthModeNone,
			BaseURL:      "http://localhost:11434/v1",
			DefaultModel: "llama3.2",
			// What is installed is up to the user: change the model to one `ollama list` shows.
			Models: modelList("llama3.2"),
			Compat: openAICompat(true),
		},
	}
}

// ProviderPresets returns the preset catalog in display order. The result is a copy.
func ProviderPresets() []ProviderPreset {
	return providerPresets()
}

// FindProviderPreset looks a preset up by ID.
func FindProviderPreset(id string) (ProviderPreset, bool) {
	for _, p := range providerPresets() {
		if p.ID == id {
			return p, true
		}
	}
	return ProviderPreset{}, false
}

// entry is the providers.json entry the preset stands for, as the map ValidateProviderEntryMap takes.
func (p ProviderPreset) entry() (map[string]any, error) {
	compat := cloneCompat(p.Compat)
	raw, err := json.Marshal(ProviderConfigEntry{
		Name:         p.Name,
		API:          p.API,
		BaseURL:      p.BaseURL,
		DefaultModel: p.DefaultModel,
		Auth:         p.Auth,
		Compat:       &compat,
		Models:       cloneModels(p.Models),
	})
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// presetOverridable lists what a request may change on top of a preset, besides naming it.
var presetOverridable = []string{"id", "name", "baseURL", "defaultModel"}

// PresetEntry expands the body of "add a provider from a preset" into the provider ID and the entry to store.
//
// The body names the preset ("preset") and may override "id" (to add the same vendor twice), "name",
// "baseURL" (a proxy or another region) and "defaultModel"; blank overrides are ignored. Nothing else is
// accepted: a provider that needs more is a custom provider. The entry still goes through
// ValidateProviderEntryMap when it is stored, like any other.
func PresetEntry(body map[string]any) (string, map[string]any, error) {
	presetID, ok := body["preset"].(string)
	if !ok || presetID == "" {
		return "", nil, NewError(ErrInvalid, "preset must be the ID of a provider preset.")
	}
	preset, found := FindProviderPreset(presetID)
	if !found {
		ids := make([]string, 0, len(providerPresets()))
		for _, p := range providerPresets() {
			ids = append(ids, p.ID)
		}
		return "", nil, NewError(ErrInvalid, fmt.Sprintf("Unknown provider preset %q. Available: %s.", presetID, strings.Join(ids, ", ")))
	}
	for k := range body {
		if k != "preset" && !slices.Contains(presetOverridable, k) {
			return "", nil, NewError(ErrInvalid, fmt.Sprintf("Unknown field %q for a provider from a preset; only %s can be changed.", k, strings.Join(presetOverridable, ", ")))
		}
	}

	override := func(field string) (string, error) {
		raw, exists := body[field]
		if !exists || raw == nil {
			return "", nil
		}
		s, isString := raw.(string)
		if !isString {
			return "", NewError(ErrInvalid, field+" must be a string.")
		}
		return strings.TrimSpace(s), nil
	}

	id := preset.ID
	if v, err := override("id"); err != nil {
		return "", nil, err
	} else if v != "" {
		id = v
	}
	if !IsValidProviderID(id) {
		return "", nil, NewError(ErrInvalid, fmt.Sprintf("Invalid provider id: %s. Use lowercase letters, digits, '.', '_' or '-'.", id))
	}
	if IsBuiltinProviderID(id) {
		return "", nil, NewError(ErrInvalid, fmt.Sprintf("%q is a built-in provider; pick another id.", id))
	}

	entry, err := preset.entry()
	if err != nil {
		return "", nil, err
	}
	for _, field := range []string{"name", "baseURL", "defaultModel"} {
		v, err := override(field)
		if err != nil {
			return "", nil, err
		}
		if v != "" {
			entry[field] = v
		}
	}
	return id, entry, nil
}
