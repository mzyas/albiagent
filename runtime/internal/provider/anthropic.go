package provider

import (
	"cmp"
	"context"
	"net/http"

	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/internal/vault"
	"github.com/mzyas/albiagent/runtime/pkg/llm"
	llmanthropic "github.com/mzyas/albiagent/runtime/pkg/llm/anthropic"
)

const (
	anthropicMaxToolID          = 64
	anthropicVersionHeader      = "2023-06-01"
	anthropicServerFallbackBeta = "server-side-fallback-2026-07-01"
	anthropicDefaultMaxTokens   = 64000
)

// AnthropicOptions configures AnthropicProvider.
type AnthropicOptions struct {
	ID             string
	APIKey         string
	AuthToken      string
	Auth           types.ProviderAuthMode
	BaseURL        string
	Model          string
	Headers        types.ProviderHeaders
	Compat         AnthropicCompat
	ModelOverrides map[string]AnthropicModelOverride
	Fallbacks      *bool
	Effort         string
	ThinkingEffort string
	HTTPClient     *http.Client
	Retry          *llm.RetryConfig
	// AllowPlaintextCredentials lets the credentials go over plain http:// to another machine (see
	// plaintextCredentialGuard).
	AllowPlaintextCredentials bool
}

// AnthropicCompat configures Anthropic Messages wire behavior.
type AnthropicCompat struct {
	SupportsEagerToolInputStreaming *bool
	SupportsFallbacks               *bool
	SupportsPromptCaching           *bool  // send cache_control; on unless false
	ThinkingMode                    string // "adaptive" (default) | "none"
	CacheTTL                        string // how long the cached system prompt lives: "" (the provider's default) | "5m" | "1h"
}

// AnthropicModelOverride configures per-model overrides for AnthropicProvider.
type AnthropicModelOverride struct {
	MaxTokens *int
	Headers   types.ProviderHeaders
	Compat    AnthropicCompat
}

// AnthropicProvider implements the anthropic-messages protocol via pkg/llm/anthropic.
type AnthropicProvider struct {
	id             string
	defaultModel   string
	baseURL        string
	headers        types.ProviderHeaders
	compat         AnthropicCompat
	modelOverrides map[string]AnthropicModelOverride
	fallbacks      bool
	effort         string
	thinkingEffort string
	llmProv        llm.Provider
}

// NewAnthropicProvider constructs an AnthropicProvider.
func NewAnthropicProvider(opts AnthropicOptions) *AnthropicProvider {
	id := opts.ID
	if id == "" {
		id = "anthropic"
	}
	model := opts.Model
	if model == "" {
		model = types.AnthropicDefaultModel
	}
	baseURL := opts.BaseURL
	if baseURL == "" {
		baseURL = types.AnthropicDefaultBaseURL
	}
	auth := opts.Auth
	if auth == "" {
		if opts.AuthToken != "" {
			auth = types.AuthModeBearer
		} else {
			auth = types.AuthModeAPIKey
		}
	}
	fallbacks := true
	if opts.Fallbacks != nil {
		fallbacks = *opts.Fallbacks
	}
	effort := opts.Effort
	if effort == "" {
		effort = "high"
	}

	var apiKey, authToken string
	noAuth := auth == types.AuthModeNone
	if !noAuth {
		switch {
		case auth == types.AuthModeBearer:
			authToken = cmp.Or(opts.AuthToken, opts.APIKey)
		case opts.AuthToken != "":
			authToken = opts.AuthToken
		default:
			apiKey = opts.APIKey
		}
	}

	baseHeaders := types.CloneHeaders(opts.Headers)
	var prov llm.Provider = llmanthropic.New(llmanthropic.Config{
		Name:             id,
		APIKey:           apiKey,
		AuthToken:        authToken,
		NoAuth:           noAuth,
		BaseURL:          baseURL,
		DefaultMaxTokens: anthropicDefaultMaxTokens,
		HTTPClient:       bridgeHTTPClient(providerHTTPClient(opts.HTTPClient, id, opts.AllowPlaintextCredentials)),
	})
	if opts.Retry != nil {
		prov = llm.WithRetry(prov, *opts.Retry)
	}

	return &AnthropicProvider{
		id:             id,
		defaultModel:   model,
		baseURL:        baseURL,
		headers:        baseHeaders,
		compat:         opts.Compat,
		modelOverrides: opts.ModelOverrides,
		fallbacks:      fallbacks,
		effort:         effort,
		thinkingEffort: opts.ThinkingEffort,
		llmProv:        prov,
	}
}

func (p *AnthropicProvider) ID() string           { return p.id }
func (p *AnthropicProvider) DefaultModel() string { return p.defaultModel }

func (p *AnthropicProvider) effectiveCompat(model string) (AnthropicCompat, *AnthropicModelOverride) {
	compat, ov, _ := p.effectiveConfig(model)
	return compat, ov
}

func (p *AnthropicProvider) effectiveConfig(model string) (AnthropicCompat, *AnthropicModelOverride, string) {
	var ov *AnthropicModelOverride
	compat := p.compat
	effort := p.effort
	if p.modelOverrides != nil {
		if m, ok := p.modelOverrides[model]; ok {
			ov = &m
			if m.Compat.SupportsEagerToolInputStreaming != nil {
				compat.SupportsEagerToolInputStreaming = m.Compat.SupportsEagerToolInputStreaming
			}
			if m.Compat.SupportsFallbacks != nil {
				compat.SupportsFallbacks = m.Compat.SupportsFallbacks
			}
			if m.Compat.SupportsPromptCaching != nil {
				compat.SupportsPromptCaching = m.Compat.SupportsPromptCaching
			}
			if m.Compat.ThinkingMode != "" {
				compat.ThinkingMode = m.Compat.ThinkingMode
			}
			if m.Compat.CacheTTL != "" {
				compat.CacheTTL = m.Compat.CacheTTL
			}
		}
	}
	// A model marked "none" stays without thinking fields whatever effort is saved.
	if ov == nil || ov.Compat.ThinkingMode != anthropicThinkingNone {
		compat.ThinkingMode, effort = resolveAnthropicThinkingEffort(compat.ThinkingMode, p.effort, p.thinkingEffort, model)
	}
	if anthropicCapsFor(model).legacyThinking && (compat.ThinkingMode == "" || compat.ThinkingMode == anthropicThinkingAdaptive) {
		// These models reject adaptive thinking; send the effort as a budget.
		compat.ThinkingMode = anthropicThinkingEnabled
	}
	return compat, ov, effort
}

func (p *AnthropicProvider) RunTurn(ctx context.Context, req types.TurnRequest, onEvent func(types.StreamEvent)) (types.TurnResult, error) {
	compat, ov, effort := p.effectiveConfig(req.Model)
	maxTokens := anthropicDefaultMaxTokens
	if ov != nil && ov.MaxTokens != nil {
		maxTokens = *ov.MaxTokens
	}
	if req.MaxTokens != nil {
		maxTokens = *req.MaxTokens
	}
	endpoint, err := joinEndpointURL(p.baseURL, "/v1/messages")
	if err != nil {
		return types.TurnResult{}, err
	}

	ver := anthropicVersionHeader
	defaults := types.ProviderHeaders{"anthropic-version": &ver}
	supportsFallbacks := p.fallbacks
	if compat.SupportsFallbacks != nil {
		supportsFallbacks = *compat.SupportsFallbacks
	}
	if supportsFallbacks {
		beta := anthropicServerFallbackBeta
		defaults["anthropic-beta"] = &beta
	}

	var ovHeaders types.ProviderHeaders
	if ov != nil {
		ovHeaders = ov.Headers
	}
	merged := mergeHeaders(defaults, p.headers, ovHeaders)
	callCtx := withBridgeCallOverride(ctx, endpoint, merged)

	supportsEager := true
	if compat.SupportsEagerToolInputStreaming != nil {
		supportsEager = *compat.SupportsEagerToolInputStreaming
	}
	supportsCaching := true
	if compat.SupportsPromptCaching != nil {
		supportsCaching = *compat.SupportsPromptCaching
	}
	thinkingMode := compat.ThinkingMode
	if thinkingMode == "" {
		thinkingMode = anthropicThinkingAdaptive
	}

	extra := map[string]any{
		"cache_control":         supportsCaching,
		"eager_input_streaming": supportsEager,
	}
	if compat.CacheTTL != "" {
		extra["cache_ttl"] = compat.CacheTTL
	}
	switch thinkingMode {
	case anthropicThinkingAdaptive:
		extra["thinking"] = map[string]any{"type": "adaptive", "display": "summarized"}
		extra["output_config"] = map[string]any{"effort": effort}
	case anthropicThinkingEnabled:
		// effort is limited to what output_config takes; the budget has room for every saved level.
		budgetEffort := effort
		if _, ok := anthropicThinkingBudgets[p.thinkingEffort]; ok {
			budgetEffort = p.thinkingEffort
		}
		if budget := anthropicThinkingBudget(budgetEffort, maxTokens); budget > 0 {
			extra["thinking"] = map[string]any{"type": "enabled", "budget_tokens": budget}
		}
		if anthropicCapsFor(req.Model).effort {
			extra["output_config"] = map[string]any{"effort": effort}
		}
	case anthropicThinkingDisabled, anthropicThinkingBetweenTools:
		// Effort is left to the model default, which is high or lower on
		// every model that takes these modes.
		extra["thinking"] = map[string]any{"type": thinkingMode}
	}
	if supportsFallbacks {
		extra["fallbacks"] = "default"
	}

	target := HistoryTarget{
		Provider: p.id,
		Model:    req.Model,
		API:      string(types.WireAPIAnthropicMessages),
	}
	llmReq := &llm.Request{
		Model:     req.Model,
		System:    req.System,
		Messages:  typesMessagesToLLM(req.Messages, target, anthropicMaxToolID),
		Tools:     toolSpecsToLLM(req.Tools),
		MaxTokens: maxTokens,
		Extra:     extra,
	}
	return runLLMTurn(callCtx, p.llmProv, llmReq, turnBridgeMeta{
		ProviderID:     p.id,
		Model:          req.Model,
		WireAPI:        types.WireAPIAnthropicMessages,
		APILabel:       "Anthropic API error",
		PreserveNative: true,
	}, onEvent)
}

func anthropicCompatFromVault(c vault.ProviderCompat) AnthropicCompat {
	return AnthropicCompat{
		SupportsEagerToolInputStreaming: c.SupportsEagerToolInputStreaming,
		SupportsFallbacks:               c.SupportsFallbacks,
		SupportsPromptCaching:           c.SupportsPromptCaching,
		ThinkingMode:                    c.ThinkingMode,
		CacheTTL:                        c.CacheTTL,
	}
}
