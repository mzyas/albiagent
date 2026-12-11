package anthropic

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/param"
	"github.com/mzyas/albiagent/runtime/pkg/llm"
	"github.com/mzyas/albiagent/runtime/pkg/llm/internal/adapterutil"
)

const maxMessageBreakpoints = 2

var reservedExtraKeys = map[string]struct{}{
	"cache_control":         {},
	"cache_ttl":             {},
	"eager_input_streaming": {},
	"anthropic_beta":        {},
}

func buildParams(req *llm.Request, defaultMaxTokens int) (sdk.MessageNewParams, []option.RequestOption, error) {
	if req == nil {
		return sdk.MessageNewParams{}, nil, fmt.Errorf("anthropic: request is nil")
	}

	maxTokens := int64(req.MaxTokens)
	if maxTokens <= 0 {
		maxTokens = int64(defaultMaxTokens)
	}

	cacheControl, _ := adapterutil.ExtraBool(req.Extra, "cache_control")
	cacheTTL := adapterutil.ExtraString(req.Extra, "cache_ttl")
	eagerStreaming, _ := adapterutil.ExtraBool(req.Extra, "eager_input_streaming")

	msgs := toAnthropicMessages(req.Messages, cacheControl)

	params := sdk.MessageNewParams{
		Model:     req.Model,
		MaxTokens: maxTokens,
		Messages:  msgs,
	}

	if req.System != "" {
		sys := sdk.TextBlockParam{Text: req.System}
		if cacheControl {
			cc := sdk.NewCacheControlEphemeralParam()
			// Apply cache_ttl only to the system breakpoint; longer TTLs must
			// precede default-TTL message breakpoints.
			if cacheTTL != "" {
				cc.TTL = sdk.CacheControlEphemeralTTL(cacheTTL)
			}
			sys.CacheControl = cc
		}
		params.System = []sdk.TextBlockParam{sys}
	}

	if len(req.Stop) > 0 {
		params.StopSequences = slices.Clone(req.Stop)
	}

	if len(req.Tools) > 0 {
		tools := make([]sdk.ToolUnionParam, 0, len(req.Tools))
		for _, t := range req.Tools {
			schema, err := toToolSchema(t.Parameters)
			if err != nil {
				return sdk.MessageNewParams{}, nil, fmt.Errorf("anthropic: invalid tool schema for %q: %w", t.Name, err)
			}
			tp := sdk.ToolParam{
				Name:        t.Name,
				InputSchema: schema,
			}
			if t.Description != "" {
				tp.Description = sdk.String(t.Description)
			}
			if eagerStreaming {
				tp.EagerInputStreaming = sdk.Bool(true)
			}
			tools = append(tools, sdk.ToolUnionParam{OfTool: &tp})
		}
		params.Tools = tools
	}

	var opts []option.RequestOption
	if req.Temperature != nil {
		// anthropic-sdk-go/v2 removed Temperature from MessageNewParams; pass via raw JSON.
		opts = append(opts, option.WithJSONSet("temperature", *req.Temperature))
	}
	if beta := adapterutil.ExtraString(req.Extra, "anthropic_beta"); beta != "" {
		opts = append(opts, option.WithHeader("anthropic-beta", beta))
	}

	for _, k := range adapterutil.SortedExtraKeys(req.Extra) {
		if _, reserved := reservedExtraKeys[k]; reserved {
			continue
		}
		opts = append(opts, option.WithJSONSet(k, req.Extra[k]))
	}

	return params, opts, nil
}

func toToolSchema(raw json.RawMessage) (sdk.ToolInputSchemaParam, error) {
	if len(raw) == 0 {
		return sdk.ToolInputSchemaParam{}, nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return sdk.ToolInputSchemaParam{}, err
	}
	schema := sdk.ToolInputSchemaParam{
		Properties: m["properties"],
	}
	if reqAny, ok := m["required"].([]any); ok {
		req := make([]string, 0, len(reqAny))
		for _, item := range reqAny {
			if s, ok := item.(string); ok {
				req = append(req, s)
			}
		}
		schema.Required = req
	}
	extra := make(map[string]any)
	for k, v := range m {
		if k == "type" || k == "properties" || k == "required" {
			continue
		}
		extra[k] = v
	}
	if len(extra) > 0 {
		schema.ExtraFields = extra
	}
	return schema, nil
}

func toAnthropicMessages(msgs []llm.Message, cacheControl bool) []sdk.MessageParam {
	out := make([]sdk.MessageParam, 0, len(msgs))
	var pendingUserBlocks []sdk.ContentBlockParamUnion

	flushUser := func() {
		if len(pendingUserBlocks) == 0 {
			return
		}
		out = append(out, sdk.NewUserMessage(pendingUserBlocks...))
		pendingUserBlocks = nil
	}

	for _, m := range msgs {
		if m.Role == llm.RoleAssistant {
			flushUser()
			blocks := make([]sdk.ContentBlockParamUnion, 0, len(m.Parts))
			for _, p := range m.Parts {
				switch p.Kind {
				case llm.PartThinking:
					blocks = append(blocks, sdk.NewThinkingBlock(p.Signature, p.Text))
				case llm.PartText:
					if p.Text != "" {
						blocks = append(blocks, sdk.NewTextBlock(p.Text))
					}
				case llm.PartToolCall:
					// Raw bytes, not a decoded value: re-encoding would round large
					// integers and reorder keys.
					input := p.ToolArgs
					if !json.Valid(input) || string(bytes.TrimSpace(input)) == "null" {
						input = json.RawMessage(`{}`)
					}
					blocks = append(blocks, sdk.NewToolUseBlock(p.ToolCallID, input, p.ToolName))
				case llm.PartOpaque:
					if len(p.Raw) > 0 {
						var block sdk.ContentBlockParamUnion
						param.SetJSON(p.Raw, &block)
						blocks = append(blocks, block)
					}
				}
			}
			if len(blocks) > 0 {
				out = append(out, sdk.NewAssistantMessage(blocks...))
			}
			continue
		}

		// Both RoleUser and RoleTool map to Anthropic "user" role blocks and must
		// be coalesced into a single user message so turns strictly alternate.
		for _, p := range m.Parts {
			switch p.Kind {
			case llm.PartText:
				if p.Text != "" {
					pendingUserBlocks = append(pendingUserBlocks, sdk.NewTextBlock(p.Text))
				}
			case llm.PartImage:
				if len(p.Data) > 0 {
					pendingUserBlocks = append(pendingUserBlocks, sdk.NewImageBlockBase64(
						p.MimeType,
						base64.StdEncoding.EncodeToString(p.Data),
					))
				}
			case llm.PartToolResult:
				block := toToolResultBlock(p)
				pendingUserBlocks = append(pendingUserBlocks, block)
			}
		}
	}

	flushUser()

	if cacheControl {
		markMessageBreakpoints(out)
	}
	return out
}

func toToolResultBlock(p llm.Part) sdk.ContentBlockParamUnion {
	// content is optional, except that a failed tool should not leave it empty.
	if p.IsError && p.ToolOutput == "" {
		p.ToolOutput = "(no output)"
	}
	var images []llm.Part
	for _, sub := range p.Parts {
		if sub.Kind == llm.PartImage && len(sub.Data) > 0 {
			images = append(images, sub)
		}
	}
	if len(images) == 0 && p.ToolOutput != "" {
		return sdk.NewToolResultBlock(p.ToolCallID, p.ToolOutput, p.IsError)
	}
	// Left nil for a tool with no output and no image, so that content is
	// omitted: NewToolResultBlock would send an empty text block.
	var subBlocks []sdk.ToolResultBlockParamContentUnion
	if p.ToolOutput != "" {
		subBlocks = append(subBlocks, sdk.ToolResultBlockParamContentUnion{
			OfText: &sdk.TextBlockParam{Text: p.ToolOutput},
		})
	}
	for _, img := range images {
		subBlocks = append(subBlocks, sdk.ToolResultBlockParamContentUnion{
			OfImage: &sdk.ImageBlockParam{
				Source: sdk.ImageBlockParamSourceUnion{
					OfBase64: &sdk.Base64ImageSourceParam{
						MediaType: sdk.Base64ImageSourceMediaType(img.MimeType),
						Data:      base64.StdEncoding.EncodeToString(img.Data),
					},
				},
			},
		})
	}
	param := sdk.ToolResultBlockParam{
		ToolUseID: p.ToolCallID,
		Content:   subBlocks,
	}
	if p.IsError {
		param.IsError = sdk.Bool(true)
	}
	return sdk.ContentBlockParamUnion{OfToolResult: &param}
}

// markMessageBreakpoints places up to two ephemeral cache breakpoints on the
// tail user messages using default TTL so longer system TTLs always come first.
func markMessageBreakpoints(messages []sdk.MessageParam) {
	marked := 0
	for i := len(messages) - 1; i >= 0 && marked < maxMessageBreakpoints; i-- {
		u := messages[i].OfUser
		if u == nil || len(u.Content) == 0 {
			continue
		}
		last := len(u.Content) - 1
		if setBlockCacheControl(&u.Content[last], sdk.NewCacheControlEphemeralParam()) {
			marked++
		}
	}
}

func setBlockCacheControl(b *sdk.ContentBlockParamUnion, cc sdk.CacheControlEphemeralParam) bool {
	switch {
	case b.OfText != nil:
		b.OfText.CacheControl = cc
		return true
	case b.OfImage != nil:
		b.OfImage.CacheControl = cc
		return true
	case b.OfToolResult != nil:
		b.OfToolResult.CacheControl = cc
		return true
	case b.OfToolUse != nil:
		b.OfToolUse.CacheControl = cc
		return true
	default:
		return false
	}
}

func mapStopReason(reason string) llm.StopReason {
	switch reason {
	case "end_turn":
		return llm.StopEndTurn
	case "tool_use":
		return llm.StopToolUse
	case "max_tokens", "model_context_window_exceeded":
		return llm.StopMaxTokens
	case "refusal":
		return llm.StopRefusal
	default:
		return llm.StopOther
	}
}
