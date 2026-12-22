package provider

import (
	"cmp"
	"context"
	"net/http"

	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/internal/vault"
	"github.com/mzyas/albiagent/runtime/pkg/llm"
	llmopenai "github.com/mzyas/albiagent/runtime/pkg/llm/openai"
)

const openAIMaxToolID = 40

// OpenAICompletionsCompat configures OpenAI Chat Completions wire behavior.
type OpenAICompletionsCompat struct {
	MaxTokensField                  string // "max_completion_tokens" (default) | "max_tokens"
	ReasoningEffort                 string
	SupportsUsageInStreaming        *bool
	SupportsDeveloperRole           *bool
	RequiresNonNullAssistantContent *bool
}

// OpenAIModelOverride configures per-model overrides for OpenAIProvider.
type OpenAIModelOverride struct {
	MaxTokens *int
	Headers   types.ProviderHeaders
	Compat    OpenAICompletionsCompat
}

// OpenAIOptions configures OpenAIProvider.
type OpenAIOptions struct {
	ID             string
	APIKey         string
	Auth           types.ProviderAuthMode
	BaseURL        string
	Model          string
	Headers        types.ProviderHeaders
	Compat         OpenAICompletionsCompat
	ThinkingEffort string
	ModelOverrides map[string]OpenAIModelOverride
	HTTPClient     *http.Client
	Retry          *llm.RetryConfig
	// AllowPlaintextCredentials lets the credentials go over plain http:// to another machine (see
	// plaintextCredentialGuard).
	AllowPlaintextCredentials bool
}

// OpenAIProvider implements the openai-completions protocol via pkg/llm/openai.
type OpenAIProvider struct {
	id             string
	defaultModel   string
	baseURL        string
	headers        types.ProviderHeaders
	compat         OpenAICompletionsCompat
	thinkingEffort string
	modelOverrides map[string]OpenAIModelOverride
	llmProv        llm.Provider
	// responses runs the turns that OpenAI's own Chat Completions does not take (see toolTurnNeedsResponses).
	// It is nil for any other endpoint.
	responses *OpenAIResponsesProvider
}

// NewOpenAIProvider constructs an OpenAIProvider.
func NewOpenAIProvider(opts OpenAIOptions) *OpenAIProvider {
	// Filled in here and not in locals, so that the Responses adapter gets the same values and not its own defaults.
	opts.ID = cmp.Or(opts.ID, "openai")
	opts.Model = cmp.Or(opts.Model, types.OpenAIDefaultModel)
	opts.BaseURL = cmp.Or(opts.BaseURL, types.OpenAIDefaultBaseURL)
	opts.Auth = cmp.Or(opts.Auth, types.AuthModeAPIKey)
	var prov llm.Provider = llmopenai.New(llmopenai.Config{
		Name:       opts.ID,
		APIKey:     opts.APIKey,
		NoAuth:     opts.Auth == types.AuthModeNone,
		BaseURL:    opts.BaseURL,
		HTTPClient: bridgeHTTPClient(providerHTTPClient(opts.HTTPClient, opts.ID, opts.AllowPlaintextCredentials)),
	})
	if opts.Retry != nil {
		prov = llm.WithRetry(prov, *opts.Retry)
	}
	return &OpenAIProvider{
		id:             opts.ID,
		defaultModel:   opts.Model,
		baseURL:        opts.BaseURL,
		headers:        types.CloneHeaders(opts.Headers),
		compat:         opts.Compat,
		thinkingEffort: opts.ThinkingEffort,
		modelOverrides: opts.ModelOverrides,
		llmProv:        prov,
		responses:      responsesForToolTurns(opts),
	}
}

// responsesForToolTurns builds the Responses adapter that shares the settings of an OpenAIProvider, or nil when
// the endpoint is not OpenAI's own: a gateway or a local server may not serve /responses.
func responsesForToolTurns(opts OpenAIOptions) *OpenAIResponsesProvider {
	if !sameHost(opts.BaseURL, types.OpenAIDefaultBaseURL) {
		return nil
	}
	overrides := make(map[string]OpenAIResponsesModelOverride, len(opts.ModelOverrides))
	for m, ov := range opts.ModelOverrides {
		overrides[m] = OpenAIResponsesModelOverride{
			MaxTokens: ov.MaxTokens,
			Headers:   ov.Headers,
			Compat:    OpenAIResponsesCompat{ReasoningEffort: ov.Compat.ReasoningEffort},
		}
	}
	// Chat Completions keeps nothing at OpenAI, so neither does this. Reasoning items can then only be
	// replayed on the next step when they come back encrypted.
	store, encrypted := false, true
	return NewOpenAIResponsesProvider(OpenAIResponsesOptions{
		ID:      opts.ID,
		APIKey:  opts.APIKey,
		Auth:    opts.Auth,
		BaseURL: opts.BaseURL,
		Model:   opts.Model,
		Headers: opts.Headers,
		Compat: OpenAIResponsesCompat{
			ReasoningEffort:           opts.Compat.ReasoningEffort,
			Store:                     &store,
			IncludeEncryptedReasoning: &encrypted,
		},
		ThinkingEffort: opts.ThinkingEffort,
		ModelOverrides: overrides,
		HTTPClient:     opts.HTTPClient,

		AllowPlaintextCredentials: opts.AllowPlaintextCredentials,
	})
}

// toolTurnNeedsResponses reports whether OpenAI's Chat Completions refuses tools for model unless reasoning is
// off. Its migration guide says so from GPT-5.4 on, and some GPT-6 models take no tools there at all.
func toolTurnNeedsResponses(model string) bool {
	return openAIGPTAtLeast(normalizeModelSlug(model), 5, 4)
}

func (p *OpenAIProvider) ID() string           { return p.id }
func (p *OpenAIProvider) DefaultModel() string { return p.defaultModel }

func (p *OpenAIProvider) effectiveCompat(model string) (OpenAICompletionsCompat, *OpenAIModelOverride) {
	var ov *OpenAIModelOverride
	compat := p.compat
	compat.ReasoningEffort = resolveOpenAIThinkingEffort(compat.ReasoningEffort, p.thinkingEffort, model)
	if p.modelOverrides != nil {
		if m, ok := p.modelOverrides[model]; ok {
			ov = &m
			if m.Compat.MaxTokensField != "" {
				compat.MaxTokensField = m.Compat.MaxTokensField
			}
			if m.Compat.ReasoningEffort != "" {
				compat.ReasoningEffort = m.Compat.ReasoningEffort
			}
			if m.Compat.SupportsUsageInStreaming != nil {
				compat.SupportsUsageInStreaming = m.Compat.SupportsUsageInStreaming
			}
			if m.Compat.SupportsDeveloperRole != nil {
				compat.SupportsDeveloperRole = m.Compat.SupportsDeveloperRole
			}
			if m.Compat.RequiresNonNullAssistantContent != nil {
				compat.RequiresNonNullAssistantContent = m.Compat.RequiresNonNullAssistantContent
			}
		}
	}
	return compat, ov
}

// deepSeekAPIBaseURL is DeepSeek's own endpoint, used only to recognise it.
const deepSeekAPIBaseURL = "https://api.deepseek.com"

// turnsOffDeepSeekThinking reports whether a request needs thinking.type=disabled.
// DeepSeek thinks by default, and its Chat Completions docs turn thinking off
// with that field, not with reasoning_effort. Gateways that serve its models
// take reasoning_effort "none" instead (see deepSeekNoneRe).
func turnsOffDeepSeekThinking(baseURL, vaultEffort string) bool {
	return vaultEffort == "none" && sameHost(baseURL, deepSeekAPIBaseURL)
}

func (p *OpenAIProvider) RunTurn(ctx context.Context, req types.TurnRequest, onEvent func(types.StreamEvent)) (types.TurnResult, error) {
	if p.responses != nil && len(req.Tools) > 0 && toolTurnNeedsResponses(req.Model) {
		return p.responses.RunTurn(ctx, req, onEvent)
	}
	compat, ov := p.effectiveCompat(req.Model)
	maxTokens := req.MaxTokens
	if maxTokens == nil && ov != nil {
		maxTokens = ov.MaxTokens
	}
	endpoint, err := joinEndpointURL(p.baseURL, "/chat/completions")
	if err != nil {
		return types.TurnResult{}, err
	}

	var ovHeaders types.ProviderHeaders
	if ov != nil {
		ovHeaders = ov.Headers
	}
	merged := mergeHeaders(p.headers, ovHeaders)
	callCtx := withBridgeCallOverride(ctx, endpoint, merged)

	supportsUsage := true
	if compat.SupportsUsageInStreaming != nil {
		supportsUsage = *compat.SupportsUsageInStreaming
	}
	extra := map[string]any{
		"include_usage": supportsUsage,
	}
	if compat.MaxTokensField != "" {
		extra["max_tokens_field"] = compat.MaxTokensField
	}
	switch {
	case turnsOffDeepSeekThinking(p.baseURL, p.thinkingEffort):
		extra["thinking"] = map[string]any{"type": "disabled"}
	case compat.ReasoningEffort != "":
		extra["reasoning_effort"] = compat.ReasoningEffort
	}
	if compat.SupportsDeveloperRole != nil && *compat.SupportsDeveloperRole {
		extra["system_role"] = "developer"
	}
	if compat.RequiresNonNullAssistantContent != nil {
		extra["require_non_null_assistant_content"] = *compat.RequiresNonNullAssistantContent
	}

	target := HistoryTarget{
		Provider: p.id,
		Model:    req.Model,
		API:      string(types.WireAPIOpenAICompletions),
	}
	llmReq := &llm.Request{
		Model:    req.Model,
		System:   req.System,
		Messages: typesMessagesToLLM(req.Messages, target, openAIMaxToolID),
		Tools:    toolSpecsToLLM(req.Tools),
		Extra:    extra,
	}
	if maxTokens != nil {
		llmReq.MaxTokens = *maxTokens
	}
	return runLLMTurn(callCtx, p.llmProv, llmReq, turnBridgeMeta{
		ProviderID:     p.id,
		Model:          req.Model,
		WireAPI:        types.WireAPIOpenAICompletions,
		APILabel:       "OpenAI API error",
		PreserveNative: false,
	}, onEvent)
}

func openAICompatFromVault(c vault.ProviderCompat) OpenAICompletionsCompat {
	return OpenAICompletionsCompat{
		MaxTokensField:                  c.MaxTokensField,
		SupportsUsageInStreaming:        c.SupportsUsageInStreaming,
		SupportsDeveloperRole:           c.SupportsDeveloperRole,
		RequiresNonNullAssistantContent: c.RequiresNonNullAssistantContent,
	}
}
