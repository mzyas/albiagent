package provider

import (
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
}

// NewOpenAIProvider constructs an OpenAIProvider.
func NewOpenAIProvider(opts OpenAIOptions) *OpenAIProvider {
	id := opts.ID
	if id == "" {
		id = "openai"
	}
	model := opts.Model
	if model == "" {
		model = types.OpenAIDefaultModel
	}
	baseURL := opts.BaseURL
	if baseURL == "" {
		baseURL = types.OpenAIDefaultBaseURL
	}
	auth := opts.Auth
	if auth == "" {
		auth = types.AuthModeAPIKey
	}
	baseHeaders := types.CloneHeaders(opts.Headers)
	var prov llm.Provider = llmopenai.New(llmopenai.Config{
		Name:       id,
		APIKey:     opts.APIKey,
		NoAuth:     auth == types.AuthModeNone,
		BaseURL:    baseURL,
		HTTPClient: bridgeHTTPClient(opts.HTTPClient),
	})
	if opts.Retry != nil {
		prov = llm.WithRetry(prov, *opts.Retry)
	}
	return &OpenAIProvider{
		id:             id,
		defaultModel:   model,
		baseURL:        baseURL,
		headers:        baseHeaders,
		compat:         opts.Compat,
		thinkingEffort: opts.ThinkingEffort,
		modelOverrides: opts.ModelOverrides,
		llmProv:        prov,
	}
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
// with that field, not with reasoning_effort.
func turnsOffDeepSeekThinking(baseURL, vaultEffort string) bool {
	return vaultEffort == "none" && sameHost(baseURL, deepSeekAPIBaseURL)
}

func (p *OpenAIProvider) RunTurn(ctx context.Context, req types.TurnRequest, onEvent func(types.StreamEvent)) (types.TurnResult, error) {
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
	if compat.ReasoningEffort != "" {
		extra["reasoning_effort"] = compat.ReasoningEffort
	}
	if turnsOffDeepSeekThinking(p.baseURL, p.thinkingEffort) {
		extra["thinking"] = map[string]any{"type": "disabled"}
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
