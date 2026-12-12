package gemini

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/mzyas/albiagent/runtime/pkg/llm"
	"github.com/mzyas/albiagent/runtime/pkg/llm/internal/adapterutil"
	"google.golang.org/genai"
)

const skipThoughtSignature = "skip_thought_signature_validator"

var reservedExtraKeys = map[string]struct{}{
	"google_search":                  {},
	"cached_content":                 {},
	"thinking_config":                {},
	"placeholder_thought_signatures": {},
}

// ContentTurn pairs a Gemini Content item with the source IR messages that
// produced it, preserving exact turn boundaries for prefix caching.
type ContentTurn struct {
	Messages []llm.Message
	Content  *genai.Content
}

// BuildTurns converts neutral IR messages into Gemini Content turns paired
// with their originating messages.
func BuildTurns(messages []llm.Message) []ContentTurn {
	return toGeminiTurns(messages)
}

func buildParams(req *llm.Request) (string, []*genai.Content, *genai.GenerateContentConfig, error) {
	if req == nil {
		return "", nil, nil, fmt.Errorf("gemini: request is nil")
	}

	model := cleanModelID(req.Model)
	contents := toGeminiContents(req.Messages)

	retryOpts := &genai.HTTPRetryOptions{Attempts: genai.Ptr[int32](1)}
	httpOpts := &genai.HTTPOptions{
		RetryOptions: retryOpts,
	}

	cfg := &genai.GenerateContentConfig{
		HTTPOptions:           httpOpts,
		AutomaticContinuation: genai.Ptr(false),
	}

	if req.Temperature != nil {
		cfg.Temperature = genai.Ptr(float32(*req.Temperature))
	}
	if req.MaxTokens > 0 {
		cfg.MaxOutputTokens = int32(req.MaxTokens)
	}
	if len(req.Stop) > 0 {
		cfg.StopSequences = slices.Clone(req.Stop)
	}

	if tc := parseThinkingConfig(req.Extra); tc != nil {
		cfg.ThinkingConfig = tc
	}

	cachedContent := adapterutil.ExtraString(req.Extra, "cached_content")
	if cachedContent != "" {
		// Gemini rejects requests that send cachedContent alongside systemInstruction or tools.
		cfg.CachedContent = cachedContent
	} else {
		if req.System != "" {
			cfg.SystemInstruction = &genai.Content{
				Parts: []*genai.Part{{Text: req.System}},
			}
		}
		var tools []*genai.Tool
		if len(req.Tools) > 0 {
			decls := make([]*genai.FunctionDeclaration, 0, len(req.Tools))
			for _, t := range req.Tools {
				var schema any
				if len(t.Parameters) > 0 {
					if err := json.Unmarshal(t.Parameters, &schema); err != nil {
						return "", nil, nil, fmt.Errorf("gemini: invalid tool schema for %q: %w", t.Name, err)
					}
				}
				decls = append(decls, &genai.FunctionDeclaration{
					Name:                 t.Name,
					Description:          t.Description,
					ParametersJsonSchema: schema,
				})
			}
			tools = append(tools, &genai.Tool{FunctionDeclarations: decls})
		}
		if useSearch, _ := adapterutil.ExtraBool(req.Extra, "google_search"); useSearch {
			tools = append(tools, &genai.Tool{GoogleSearch: &genai.GoogleSearch{}})
		}
		if len(tools) > 0 {
			cfg.Tools = tools
		}
	}

	extraBody := make(map[string]any)
	for _, k := range adapterutil.SortedExtraKeys(req.Extra) {
		if _, reserved := reservedExtraKeys[k]; reserved {
			continue
		}
		extraBody[k] = req.Extra[k]
	}
	if len(extraBody) > 0 {
		httpOpts.ExtraBody = extraBody
	}

	placeholderSigs, _ := adapterutil.ExtraBool(req.Extra, "placeholder_thought_signatures")
	httpOpts.ExtrasRequestProvider = func(body map[string]any) map[string]any {
		if body == nil {
			body = make(map[string]any)
		}
		restoreFunctionCallArgs(body, contents)
		if placeholderSigs {
			AddPlaceholderThoughtSignatures(body)
		}
		return body
	}

	return model, contents, cfg, nil
}

func toGeminiContents(messages []llm.Message) []*genai.Content {
	turns := toGeminiTurns(messages)
	out := make([]*genai.Content, len(turns))
	for i, t := range turns {
		out[i] = t.Content
	}
	return out
}

func toGeminiTurns(messages []llm.Message) []ContentTurn {
	callNames := make(map[string]string)
	out := make([]ContentTurn, 0, len(messages))

	for _, m := range messages {
		if m.Role == llm.RoleAssistant {
			parts := make([]*genai.Part, 0, len(m.Parts))
			for _, p := range m.Parts {
				sig := decodeSignature(p.Signature)
				switch p.Kind {
				case llm.PartThinking:
					if p.Text != "" || len(sig) > 0 {
						parts = append(parts, &genai.Part{
							Thought:          true,
							Text:             p.Text,
							ThoughtSignature: sig,
						})
					}
				case llm.PartText:
					if p.Text != "" || len(sig) > 0 {
						parts = append(parts, &genai.Part{
							Text:             p.Text,
							ThoughtSignature: sig,
						})
					}
				case llm.PartToolCall:
					if p.ToolCallID != "" && p.ToolName != "" {
						callNames[p.ToolCallID] = p.ToolName
					}
					parts = append(parts, &genai.Part{
						FunctionCall: &genai.FunctionCall{
							ID:   p.ToolCallID,
							Name: p.ToolName,
							Args: decodeGoogleArgs(p.ToolArgs),
						},
						ThoughtSignature: sig,
					})
				}
			}
			if len(parts) > 0 {
				out = append(out, ContentTurn{
					Messages: []llm.Message{m},
					Content:  &genai.Content{Role: "model", Parts: parts},
				})
			}
			continue
		}

		// Both RoleUser and RoleTool map to Gemini "user" role; adjacent user
		// turns are merged so tool results and follow-up text align cleanly.
		var parts []*genai.Part
		for _, p := range m.Parts {
			switch p.Kind {
			case llm.PartToolResult:
				name := p.ToolName
				if name == "" {
					name = callNames[p.ToolCallID]
				}
				if name == "" {
					name = "tool"
				}
				respPayload := map[string]any{"output": p.ToolOutput}
				if p.IsError {
					respPayload = map[string]any{"error": p.ToolOutput}
				}
				parts = append(parts, &genai.Part{
					FunctionResponse: &genai.FunctionResponse{
						ID:       p.ToolCallID,
						Name:     name,
						Response: respPayload,
					},
				})
				for _, sub := range p.Parts {
					if sub.Kind == llm.PartImage && len(sub.Data) > 0 {
						parts = append(parts, &genai.Part{
							InlineData: &genai.Blob{
								MIMEType: sub.MimeType,
								Data:     sub.Data,
							},
						})
					}
				}
			case llm.PartText:
				if p.Text != "" {
					parts = append(parts, &genai.Part{Text: p.Text})
				}
			case llm.PartImage:
				if len(p.Data) > 0 {
					parts = append(parts, &genai.Part{
						InlineData: &genai.Blob{
							MIMEType: p.MimeType,
							Data:     p.Data,
						},
					})
				}
			}
		}
		if len(parts) == 0 {
			continue
		}
		if len(out) > 0 && out[len(out)-1].Content.Role == "user" {
			last := len(out) - 1
			out[last].Content.Parts = append(out[last].Content.Parts, parts...)
			out[last].Messages = append(out[last].Messages, m)
		} else {
			out = append(out, ContentTurn{
				Messages: []llm.Message{m},
				Content:  &genai.Content{Role: "user", Parts: parts},
			})
		}
	}

	return out
}

func parseThinkingConfig(extra map[string]any) *genai.ThinkingConfig {
	raw, ok := extra["thinking_config"]
	if !ok || raw == nil {
		return nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	tc := &genai.ThinkingConfig{}
	set := false
	if inc, ok := m["includeThoughts"].(bool); ok {
		tc.IncludeThoughts = inc
		set = true
	} else if inc, ok := m["include_thoughts"].(bool); ok {
		tc.IncludeThoughts = inc
		set = true
	}
	budgetRaw := m["thinkingBudget"]
	if budgetRaw == nil {
		budgetRaw = m["thinking_budget"]
	}
	switch v := budgetRaw.(type) {
	case int:
		tc.ThinkingBudget = genai.Ptr(int32(v))
		set = true
	case int32:
		tc.ThinkingBudget = genai.Ptr(v)
		set = true
	case int64:
		tc.ThinkingBudget = genai.Ptr(int32(v))
		set = true
	case float64:
		tc.ThinkingBudget = genai.Ptr(int32(v))
		set = true
	}
	if lvl, ok := m["thinkingLevel"].(string); ok && lvl != "" {
		tc.ThinkingLevel = genai.ThinkingLevel(strings.ToUpper(lvl))
		set = true
	} else if lvl, ok := m["thinking_level"].(string); ok && lvl != "" {
		tc.ThinkingLevel = genai.ThinkingLevel(strings.ToUpper(lvl))
		set = true
	}
	if !set {
		return nil
	}
	return tc
}

// AddPlaceholderThoughtSignatures gives the first function call of each model
// turn in body["contents"] a placeholder signature if it has none. Gemini 3
// rejects such a turn otherwise.
func AddPlaceholderThoughtSignatures(body map[string]any) {
	for _, c := range asObjectSlice(body["contents"]) {
		if c["role"] != "model" {
			continue
		}
		for _, p := range asObjectSlice(c["parts"]) {
			if _, isCall := p["functionCall"]; !isCall {
				continue
			}
			if _, signed := p["thoughtSignature"]; !signed {
				p["thoughtSignature"] = skipThoughtSignature
			}
			break
		}
	}
}

// restoreFunctionCallArgs puts the arguments of contents back into body. The SDK
// builds body by passing the request through untyped maps, which rounds large
// integers to float64; contents still holds every number as written.
func restoreFunctionCallArgs(body map[string]any, contents []*genai.Content) {
	turns := asObjectSlice(body["contents"])
	if len(turns) != len(contents) {
		return
	}
	for i, content := range contents {
		parts := asObjectSlice(turns[i]["parts"])
		if len(parts) != len(content.Parts) {
			continue
		}
		for j, part := range content.Parts {
			if part.FunctionCall == nil || len(part.FunctionCall.Args) == 0 {
				continue
			}
			if call, ok := parts[j]["functionCall"].(map[string]any); ok {
				call["args"] = part.FunctionCall.Args
			}
		}
	}
}

func asObjectSlice(v any) []map[string]any {
	switch s := v.(type) {
	case []map[string]any:
		return s
	case []any:
		out := make([]map[string]any, 0, len(s))
		for _, item := range s {
			if m, ok := item.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	default:
		return nil
	}
}

func cleanModelID(model string) string {
	if _, after, ok := strings.CutLast(model, "/models/"); ok && after != "" {
		return after
	}
	return strings.TrimPrefix(model, "models/")
}

func decodeGoogleArgs(raw json.RawMessage) map[string]any {
	if len(raw) == 0 {
		return map[string]any{}
	}
	var val any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&val); err != nil {
		return map[string]any{}
	}
	if obj, ok := val.(map[string]any); ok && obj != nil {
		return obj
	}
	if val == nil {
		return map[string]any{"value": map[string]any{}}
	}
	return map[string]any{"value": val}
}

func decodeSignature(sig string) []byte {
	if sig == "" {
		return nil
	}
	if sig == skipThoughtSignature {
		return []byte(sig)
	}
	if b, err := base64.StdEncoding.DecodeString(sig); err == nil {
		return b
	}
	return []byte(sig)
}

func encodeSignature(sig []byte) string {
	if len(sig) == 0 {
		return ""
	}
	if string(sig) == skipThoughtSignature {
		return skipThoughtSignature
	}
	return base64.StdEncoding.EncodeToString(sig)
}

func mapFinishReason(reason genai.FinishReason, hasToolCall, promptBlocked bool) llm.StopReason {
	if hasToolCall {
		return llm.StopToolUse
	}
	switch reason {
	case genai.FinishReasonStop:
		return llm.StopEndTurn
	case genai.FinishReasonMaxTokens:
		return llm.StopMaxTokens
	case genai.FinishReasonSafety,
		genai.FinishReasonRecitation,
		genai.FinishReasonBlocklist,
		genai.FinishReasonProhibitedContent,
		genai.FinishReasonSPII:
		return llm.StopRefusal
	default:
		if promptBlocked && reason == "" {
			return llm.StopRefusal
		}
		return llm.StopOther
	}
}
