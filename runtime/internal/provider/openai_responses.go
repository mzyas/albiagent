package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/mzyas/albiagent/runtime/internal/fsutil"
	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/internal/vault"
)

const openAIResponsesMaxToolID = 64

// OpenAIResponsesCompat configures OpenAI Responses wire behavior.
type OpenAIResponsesCompat struct {
	ReasoningEffort           string
	ReasoningSummary          string
	Store                     *bool
	IncludeEncryptedReasoning *bool
	// DeveloperInstructions sends the system prompt as a developer message at the start of the input instead of
	// as the top-level instructions field, which some models bill at the uncached price on every request. Nil
	// means yes for api.openai.com and no for any other endpoint.
	DeveloperInstructions *bool
}

// OpenAIResponsesModelOverride configures per-model overrides for OpenAIResponsesProvider.
type OpenAIResponsesModelOverride struct {
	MaxTokens *int
	Headers   types.ProviderHeaders
	Compat    OpenAIResponsesCompat
}

// OpenAIResponsesOptions configures OpenAIResponsesProvider.
type OpenAIResponsesOptions struct {
	ID             string
	APIKey         string
	Auth           types.ProviderAuthMode
	BaseURL        string
	Model          string
	Headers        types.ProviderHeaders
	Compat         OpenAIResponsesCompat
	ThinkingEffort string
	ModelOverrides map[string]OpenAIResponsesModelOverride
	HTTPClient     *http.Client
	// AllowPlaintextCredentials lets the credentials go over plain http:// to another machine (see
	// plaintextCredentialGuard).
	AllowPlaintextCredentials bool
}

// OpenAIResponsesProvider implements the openai-responses SSE protocol using stdlib net/http.
type OpenAIResponsesProvider struct {
	id             string
	defaultModel   string
	baseURL        string
	apiKey         string
	auth           types.ProviderAuthMode
	headers        types.ProviderHeaders
	compat         OpenAIResponsesCompat
	thinkingEffort string
	modelOverrides map[string]OpenAIResponsesModelOverride
	client         *http.Client
}

// NewOpenAIResponsesProvider constructs an OpenAIResponsesProvider.
func NewOpenAIResponsesProvider(opts OpenAIResponsesOptions) *OpenAIResponsesProvider {
	id := opts.ID
	if id == "" {
		id = string(types.WireAPIOpenAIResponses)
	}
	model := opts.Model
	if model == "" {
		model = types.OpenAIResponsesDefaultModel
	}
	baseURL := opts.BaseURL
	if baseURL == "" {
		baseURL = types.OpenAIResponsesDefaultBaseURL
	}
	auth := opts.Auth
	if auth == "" {
		auth = types.AuthModeAPIKey
	}
	return &OpenAIResponsesProvider{
		id:             id,
		defaultModel:   model,
		baseURL:        baseURL,
		apiKey:         opts.APIKey,
		auth:           auth,
		headers:        types.CloneHeaders(opts.Headers),
		compat:         opts.Compat,
		thinkingEffort: opts.ThinkingEffort,
		modelOverrides: opts.ModelOverrides,
		client:         guardPlaintextCredentials(httpClientOrDefault(opts.HTTPClient), id, opts.AllowPlaintextCredentials),
	}
}

func (p *OpenAIResponsesProvider) ID() string           { return p.id }
func (p *OpenAIResponsesProvider) DefaultModel() string { return p.defaultModel }

func (p *OpenAIResponsesProvider) effectiveCompat(model string) (OpenAIResponsesCompat, *OpenAIResponsesModelOverride) {
	var ov *OpenAIResponsesModelOverride
	compat := p.compat
	compat.ReasoningEffort = resolveOpenAIThinkingEffort(compat.ReasoningEffort, p.thinkingEffort, model)
	if p.modelOverrides != nil {
		if m, ok := p.modelOverrides[model]; ok {
			ov = &m
			if m.Compat.ReasoningEffort != "" {
				compat.ReasoningEffort = m.Compat.ReasoningEffort
			}
			if m.Compat.ReasoningSummary != "" {
				compat.ReasoningSummary = m.Compat.ReasoningSummary
			}
			if m.Compat.Store != nil {
				compat.Store = m.Compat.Store
			}
			if m.Compat.IncludeEncryptedReasoning != nil {
				compat.IncludeEncryptedReasoning = m.Compat.IncludeEncryptedReasoning
			}
			if m.Compat.DeveloperInstructions != nil {
				compat.DeveloperInstructions = m.Compat.DeveloperInstructions
			}
		}
	}
	return compat, ov
}

type rawResponseOutputItem struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	CallID  string `json:"call_id"`
	Name    string `json:"name"`
	Args    string `json:"arguments"`
	Content []struct {
		Type    string `json:"type"`
		Text    string `json:"text"`
		Refusal string `json:"refusal"`
	} `json:"content"`
}

type responsesFinalState struct {
	Status            string            `json:"status"`
	Output            []json.RawMessage `json:"output"`
	IncompleteDetails *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
	Error *struct {
		Message string `json:"message"`
		Code    string `json:"code"`
	} `json:"error"`
	Usage *struct {
		InputTokens        int `json:"input_tokens"`
		OutputTokens       int `json:"output_tokens"`
		InputTokensDetails *struct {
			CachedTokens *int `json:"cached_tokens"`
		} `json:"input_tokens_details"`
	} `json:"usage"`
}

func (p *OpenAIResponsesProvider) RunTurn(ctx context.Context, req types.TurnRequest, onEvent func(types.StreamEvent)) (types.TurnResult, error) {
	compat, ov := p.effectiveCompat(req.Model)
	maxTokens := req.MaxTokens
	if maxTokens == nil && ov != nil {
		maxTokens = ov.MaxTokens
	}
	params := BuildOpenAIResponsesParams(req, BuildOpenAIResponsesParamsOptions{
		Provider:  p.id,
		Compat:    compat,
		MaxTokens: maxTokens,
		BaseURL:   p.baseURL,
	})

	bodyBytes, err := fsutil.MarshalJSONNoEscape(params)
	if err != nil {
		return types.TurnResult{}, err
	}
	endpoint, err := joinEndpointURL(p.baseURL, "/responses")
	if err != nil {
		return types.TurnResult{}, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return types.TurnResult{}, err
	}
	httpReq.Header.Set("content-type", "application/json")
	httpReq.Header.Set("accept", "text/event-stream")
	if p.auth != types.AuthModeNone && p.apiKey != "" {
		httpReq.Header.Set("authorization", "Bearer "+p.apiKey)
	}
	var ovHeaders types.ProviderHeaders
	if ov != nil {
		ovHeaders = ov.Headers
	}
	applyHeaders(httpReq.Header, p.headers, ovHeaders)

	resp, err := p.client.Do(httpReq)
	if err != nil {
		// For the refusal of plaintextCredentialGuard: its message alone, not the *url.Error around it.
		return types.TurnResult{}, wrapBridgeError("OpenAI Responses API error", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return types.TurnResult{}, newStatusError("OpenAI Responses API error", resp.StatusCode, readErrorBody(resp.Body))
	}

	var streamedText strings.Builder
	var doneItems []json.RawMessage
	var finalResp *responsesFinalState

	err = ParseSSEData(ctx, resp.Body, DefaultMaxSSEEventBytes, func(_ string, raw string) error {
		if raw == "[DONE]" {
			return nil
		}
		var ev struct {
			Type     string               `json:"type"`
			Delta    string               `json:"delta"`
			Message  string               `json:"message"`
			Code     string               `json:"code"`
			Item     json.RawMessage      `json:"item"`
			Response *responsesFinalState `json:"response"`
		}
		if err := json.Unmarshal([]byte(raw), &ev); err != nil {
			return err
		}
		switch ev.Type {
		case "response.output_text.delta":
			if ev.Delta != "" {
				streamedText.WriteString(ev.Delta)
				onEvent(types.StreamEvent{Type: types.StreamTextDelta, Text: ev.Delta})
			}
		case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
			if ev.Delta != "" {
				onEvent(types.StreamEvent{Type: types.StreamReasoningDelta, Text: ev.Delta})
			}
		case "response.output_item.added":
			var item rawResponseOutputItem
			if json.Unmarshal(ev.Item, &item) == nil && item.Type == "function_call" {
				onEvent(types.StreamEvent{Type: types.StreamToolCallStart})
			}
		case "response.output_item.done":
			if len(ev.Item) > 0 {
				doneItems = append(doneItems, ev.Item)
			}
		case "response.completed", "response.incomplete":
			finalResp = ev.Response
		case "response.failed":
			msg, code := "OpenAI Responses request failed.", ""
			if ev.Response != nil && ev.Response.Error != nil && ev.Response.Error.Message != "" {
				msg, code = ev.Response.Error.Message, ev.Response.Error.Code
			}
			return newStreamError(msg, code)
		case "error":
			msg := ev.Message
			if msg == "" {
				msg = "OpenAI Responses stream error."
			}
			return newStreamError(msg, ev.Code)
		}
		return nil
	})
	if err != nil {
		return types.TurnResult{}, err
	}
	if finalResp == nil {
		return types.TurnResult{}, truncatedStreamError(ctx, "OpenAI Responses", "response.completed or response.incomplete")
	}

	rawItems := doneItems
	if len(finalResp.Output) > 0 {
		rawItems = finalResp.Output
	}

	var content []types.ContentPart
	var nativeItems []json.RawMessage
	hasRefusal := false
	sawText := false
	hasToolCall := false

	for _, rawItem := range rawItems {
		var item rawResponseOutputItem
		if err := json.Unmarshal(rawItem, &item); err != nil {
			continue
		}
		if item.Type == "message" || item.Type == "function_call" || item.Type == "reasoning" {
			nativeItems = append(nativeItems, rawItem)
		}
		if item.Type == "message" {
			for _, part := range item.Content {
				if part.Type == "output_text" && part.Text != "" {
					sawText = true
					content = append(content, types.ContentPart{Type: "text", Text: part.Text})
				} else if part.Type == "refusal" {
					hasRefusal = true
					if part.Refusal != "" {
						sawText = true
						content = append(content, types.ContentPart{Type: "text", Text: part.Refusal})
					}
				}
			}
		} else if item.Type == "function_call" && item.Name != "" {
			callID := item.CallID
			if callID == "" {
				callID = item.ID
			}
			if callID == "" {
				callID = fmt.Sprintf("call_%d", len(content)+1)
			}
			hasToolCall = true
			content = append(content, types.ContentPart{
				Type:  "tool_call",
				ID:    callID,
				Name:  item.Name,
				Input: ParseToolArgs(item.Args),
			})
		}
	}
	if !sawText && streamedText.Len() > 0 {
		content = append([]types.ContentPart{{Type: "text", Text: streamedText.String()}}, content...)
	}
	if content == nil {
		content = []types.ContentPart{}
	}

	var native *types.NativePayload
	if len(nativeItems) > 0 {
		payloadBytes, _ := fsutil.MarshalJSONNoEscape(nativeItems)
		native = &types.NativePayload{
			Provider: p.id,
			Model:    req.Model,
			API:      string(types.WireAPIOpenAIResponses),
			Payload:  payloadBytes,
		}
	}

	var usage types.Usage
	if finalResp.Usage != nil {
		usage.OutputTokens = finalResp.Usage.OutputTokens
		if finalResp.Usage.InputTokensDetails != nil && finalResp.Usage.InputTokensDetails.CachedTokens != nil {
			v := *finalResp.Usage.InputTokensDetails.CachedTokens
			usage.CacheReadTokens = &v
		}
		usage.InputTokens = uncachedInput(finalResp.Usage.InputTokens, usage.CacheReadTokens)
	}

	return types.TurnResult{
		Message: types.Message{
			Role:    "assistant",
			Content: content,
			Native:  native,
		},
		StopReason: mapResponsesStopReason(finalResp, hasToolCall, hasRefusal),
		Usage:      usage,
	}, nil
}

// BuildOpenAIResponsesParamsOptions configures BuildOpenAIResponsesParams.
type BuildOpenAIResponsesParamsOptions struct {
	Provider  string
	Compat    OpenAIResponsesCompat
	MaxTokens *int
	// BaseURL is the endpoint the request goes to. It decides, unless the compat says otherwise, whether the
	// system prompt travels as a developer message.
	BaseURL string
}

// developerInstructions reports whether the system prompt goes in a developer message. OpenAI's documentation
// asks for it for models whose top-level instructions are billed uncached, and only api.openai.com is known to
// take it; another endpoint that proxies the Responses API may not, so it opts in with the compat flag.
func (o BuildOpenAIResponsesParamsOptions) developerInstructions() bool {
	if o.Compat.DeveloperInstructions != nil {
		return *o.Compat.DeveloperInstructions
	}
	return sameHost(o.BaseURL, types.OpenAIResponsesDefaultBaseURL)
}

// sameHost reports whether two URLs name the same host. Anything that does not parse as a URL with a host is
// not the same as anything.
func sameHost(a, b string) bool {
	ua, errA := url.Parse(strings.TrimSpace(a))
	ub, errB := url.Parse(strings.TrimSpace(b))
	if errA != nil || errB != nil || ua.Hostname() == "" || ub.Hostname() == "" {
		return false
	}
	return strings.EqualFold(ua.Hostname(), ub.Hostname())
}

// BuildOpenAIResponsesParams builds the pure request payload for openai-responses.
func BuildOpenAIResponsesParams(req types.TurnRequest, opts BuildOpenAIResponsesParamsOptions) map[string]any {
	providerID := opts.Provider
	if providerID == "" {
		providerID = string(types.WireAPIOpenAIResponses)
	}
	input := ToOpenAIResponsesInput(req.Messages, req.Model, providerID)
	params := map[string]any{
		"model":  req.Model,
		"stream": true,
	}
	if req.System != "" {
		if opts.developerInstructions() {
			item, _ := fsutil.MarshalJSONNoEscape(map[string]any{
				"type":    "message",
				"role":    "developer",
				"content": []map[string]any{{"type": "input_text", "text": req.System}},
			})
			input = append([]json.RawMessage{item}, input...)
		} else {
			params["instructions"] = req.System
		}
	}
	params["input"] = input
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, len(req.Tools))
		for i, t := range req.Tools {
			tools[i] = map[string]any{
				"type":        "function",
				"name":        t.Name,
				"description": t.Description,
				"parameters":  t.InputSchema,
				"strict":      false,
			}
		}
		params["tools"] = tools
	}
	if opts.Compat.Store != nil {
		params["store"] = *opts.Compat.Store
	}
	maxTokens := opts.MaxTokens
	if maxTokens == nil {
		maxTokens = req.MaxTokens
	}
	if maxTokens != nil {
		params["max_output_tokens"] = *maxTokens
	}
	if opts.Compat.ReasoningEffort != "" || opts.Compat.ReasoningSummary != "" {
		reasoning := map[string]any{}
		if opts.Compat.ReasoningEffort != "" {
			reasoning["effort"] = opts.Compat.ReasoningEffort
		}
		if opts.Compat.ReasoningSummary != "" {
			reasoning["summary"] = opts.Compat.ReasoningSummary
		}
		params["reasoning"] = reasoning
	}
	if opts.Compat.IncludeEncryptedReasoning != nil && *opts.Compat.IncludeEncryptedReasoning {
		params["include"] = []string{"reasoning.encrypted_content"}
	}
	return params
}

// ToOpenAIResponsesInput converts neutral messages into OpenAI Responses input items.
func ToOpenAIResponsesInput(messages []types.Message, model, providerID string) []json.RawMessage {
	if providerID == "" {
		providerID = string(types.WireAPIOpenAIResponses)
	}
	target := HistoryTarget{
		Provider: providerID,
		Model:    model,
		API:      string(types.WireAPIOpenAIResponses),
	}
	history := NormalizeHistory(messages, target, openAIResponsesMaxToolID)
	items := make([]json.RawMessage, 0, len(history))

	for _, m := range history {
		if m.Role == "assistant" {
			if m.Native != nil && ReplaysNatively(m, target) && len(m.Native.Payload) > 0 {
				var nativeArr []json.RawMessage
				if err := json.Unmarshal(m.Native.Payload, &nativeArr); err == nil && len(nativeArr) > 0 {
					for _, rawItem := range nativeArr {
						var obj map[string]any
						if json.Unmarshal(rawItem, &obj) == nil && obj != nil {
							items = append(items, rawItem)
						}
					}
					continue
				}
			}
			var textBuf strings.Builder
			for _, p := range m.Content {
				if p.Type == "text" && p.Text != "" {
					textBuf.WriteString(p.Text)
				}
			}
			if txt := textBuf.String(); txt != "" {
				b, _ := fsutil.MarshalJSONNoEscape(map[string]any{
					"type": "message",
					"role": "assistant",
					"content": []map[string]any{
						{"type": "output_text", "text": txt},
					},
				})
				items = append(items, b)
			}
			for _, p := range m.Content {
				if p.Type != "tool_call" {
					continue
				}
				args := compactJSONString(p.Input)
				b, _ := fsutil.MarshalJSONNoEscape(map[string]any{
					"type":      "function_call",
					"call_id":   p.ID,
					"name":      p.Name,
					"arguments": args,
				})
				items = append(items, b)
			}
			continue
		}

		var userContent []map[string]any
		for _, p := range m.Content {
			switch p.Type {
			case "tool_result":
				images, rejected := ExtractToolResultImages(p.Parts)
				if len(images) == 0 && len(rejected) == 0 {
					b, _ := fsutil.MarshalJSONNoEscape(map[string]any{
						"type":    "function_call_output",
						"call_id": p.CallID,
						"output":  p.Content,
					})
					items = append(items, b)
				} else {
					outParts := make([]map[string]any, 0, 1+len(images))
					var parts []string
					if p.Content != "" {
						parts = append(parts, p.Content)
					}
					parts = append(parts, rejected...)
					textBody := strings.Join(parts, "\n")
					if textBody != "" {
						outParts = append(outParts, map[string]any{"type": "input_text", "text": textBody})
					}
					for _, img := range images {
						outParts = append(outParts, map[string]any{
							"type":      "input_image",
							"image_url": fmt.Sprintf("data:%s;base64,%s", img.MimeType, img.Data),
						})
					}
					b, _ := fsutil.MarshalJSONNoEscape(map[string]any{
						"type":    "function_call_output",
						"call_id": p.CallID,
						"output":  outParts,
					})
					items = append(items, b)
				}
			case "text":
				if p.Text != "" {
					userContent = append(userContent, map[string]any{"type": "input_text", "text": p.Text})
				}
			case "image":
				img, reason, ok := ValidateImagePart(p.MimeType, p.Data)
				if ok {
					userContent = append(userContent, map[string]any{
						"type":      "input_image",
						"image_url": fmt.Sprintf("data:%s;base64,%s", img.MimeType, img.Data),
					})
				} else {
					userContent = append(userContent, map[string]any{"type": "input_text", "text": fmt.Sprintf("[omitted image: %s]", reason)})
				}
			}
		}
		if len(userContent) > 0 {
			b, _ := fsutil.MarshalJSONNoEscape(map[string]any{
				"type":    "message",
				"role":    "user",
				"content": userContent,
			})
			items = append(items, b)
		}
	}
	return items
}

func mapResponsesStopReason(resp *responsesFinalState, hasToolCall, hasRefusal bool) types.StopReason {
	if hasToolCall {
		return types.StopReasonToolUse
	}
	if hasRefusal || (resp != nil && resp.IncompleteDetails != nil && resp.IncompleteDetails.Reason == "content_filter") {
		return types.StopReasonRefusal
	}
	if resp != nil && resp.Status == "incomplete" {
		if resp.IncompleteDetails != nil && resp.IncompleteDetails.Reason == "max_output_tokens" {
			return types.StopReasonMaxTokens
		}
		return types.StopReasonOther
	}
	if resp != nil && resp.Status == "completed" {
		return types.StopReasonEndTurn
	}
	return types.StopReasonOther
}

func openAIResponsesCompatFromVault(c vault.ProviderCompat) OpenAIResponsesCompat {
	return OpenAIResponsesCompat{
		ReasoningEffort:           c.ReasoningEffort,
		ReasoningSummary:          c.ReasoningSummary,
		Store:                     c.Store,
		IncludeEncryptedReasoning: c.IncludeEncryptedReasoning,
		DeveloperInstructions:     c.DeveloperInstructions,
	}
}
