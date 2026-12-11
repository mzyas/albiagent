package openai

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/mzyas/albiagent/runtime/pkg/llm"
	"github.com/mzyas/albiagent/runtime/pkg/llm/internal/adapterutil"
	sdk "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/shared"
)

var reservedExtraKeys = map[string]struct{}{
	"system_role":                        {},
	"max_tokens_field":                   {},
	"include_usage":                      {},
	"require_non_null_assistant_content": {},
}

func buildParams(req *llm.Request, stream bool) (sdk.ChatCompletionNewParams, []option.RequestOption, error) {
	if req == nil {
		return sdk.ChatCompletionNewParams{}, nil, fmt.Errorf("openai: request is nil")
	}

	var opts []option.RequestOption
	msgs := toOpenAIMessages(req)

	params := sdk.ChatCompletionNewParams{
		Model:    req.Model,
		Messages: msgs,
	}

	if req.Temperature != nil {
		params.Temperature = sdk.Float(*req.Temperature)
	}
	if len(req.Stop) == 1 {
		params.Stop = sdk.ChatCompletionNewParamsStopUnion{OfString: sdk.String(req.Stop[0])}
	} else if len(req.Stop) > 1 {
		params.Stop = sdk.ChatCompletionNewParamsStopUnion{OfStringArray: slices.Clone(req.Stop)}
	}

	if len(req.Tools) > 0 {
		tools := make([]sdk.ChatCompletionToolUnionParam, 0, len(req.Tools))
		for _, t := range req.Tools {
			var schema shared.FunctionParameters
			if len(t.Parameters) > 0 {
				if err := json.Unmarshal(t.Parameters, &schema); err != nil {
					return sdk.ChatCompletionNewParams{}, nil, fmt.Errorf("openai: invalid tool schema for %q: %w", t.Name, err)
				}
			}
			fn := shared.FunctionDefinitionParam{
				Name:       t.Name,
				Parameters: schema,
			}
			if t.Description != "" {
				fn.Description = sdk.String(t.Description)
			}
			tools = append(tools, sdk.ChatCompletionFunctionTool(fn))
		}
		params.Tools = tools
	}

	if req.MaxTokens > 0 {
		if adapterutil.ExtraString(req.Extra, "max_tokens_field") == "max_tokens" {
			opts = append(opts, option.WithJSONSet("max_tokens", req.MaxTokens))
		} else {
			params.MaxCompletionTokens = sdk.Int(int64(req.MaxTokens))
		}
	}

	if stream {
		includeUsage := true
		if v, ok := adapterutil.ExtraBool(req.Extra, "include_usage"); ok {
			includeUsage = v
		}
		if includeUsage {
			params.StreamOptions = sdk.ChatCompletionStreamOptionsParam{
				IncludeUsage: sdk.Bool(true),
			}
		}
	}

	for _, k := range adapterutil.SortedExtraKeys(req.Extra) {
		if _, reserved := reservedExtraKeys[k]; reserved {
			continue
		}
		opts = append(opts, option.WithJSONSet(k, req.Extra[k]))
	}

	return params, opts, nil
}

func toOpenAIMessages(req *llm.Request) []sdk.ChatCompletionMessageParamUnion {
	requireNonNull, _ := adapterutil.ExtraBool(req.Extra, "require_non_null_assistant_content")
	useDev := adapterutil.ExtraString(req.Extra, "system_role") == "developer"

	out := make([]sdk.ChatCompletionMessageParamUnion, 0, len(req.Messages)+1)
	if req.System != "" {
		if useDev {
			out = append(out, sdk.DeveloperMessage(req.System))
		} else {
			out = append(out, sdk.SystemMessage(req.System))
		}
	}

	var deferredImages []sdk.ChatCompletionContentPartUnionParam
	flushDeferredImages := func() {
		if len(deferredImages) == 0 {
			return
		}
		out = append(out, sdk.UserMessage(deferredImages))
		deferredImages = nil
	}

	for _, m := range req.Messages {
		if m.Role == llm.RoleAssistant {
			flushDeferredImages()
			var text strings.Builder
			var toolCalls []sdk.ChatCompletionMessageToolCallUnionParam
			for _, p := range m.Parts {
				switch p.Kind {
				case llm.PartText:
					text.WriteString(p.Text)
				case llm.PartToolCall:
					toolCalls = append(toolCalls, sdk.ChatCompletionMessageToolCallUnionParam{
						OfFunction: &sdk.ChatCompletionMessageFunctionToolCallParam{
							ID: p.ToolCallID,
							Function: sdk.ChatCompletionMessageFunctionToolCallFunctionParam{
								Name:      p.ToolName,
								Arguments: adapterutil.CompactJSONString(p.ToolArgs),
							},
						},
					})
				}
			}
			var msg sdk.ChatCompletionAssistantMessageParam
			if t := text.String(); t != "" {
				msg.Content = sdk.ChatCompletionAssistantMessageParamContentUnion{OfString: sdk.String(t)}
			} else if requireNonNull {
				msg.Content = sdk.ChatCompletionAssistantMessageParamContentUnion{OfString: sdk.String("")}
			}
			if len(toolCalls) > 0 {
				msg.ToolCalls = toolCalls
			}
			out = append(out, sdk.ChatCompletionMessageParamUnion{OfAssistant: &msg})
			continue
		}

		if m.Role == llm.RoleTool {
			for _, p := range m.Parts {
				if p.Kind != llm.PartToolResult {
					continue
				}
				out = append(out, sdk.ToolMessage(p.ToolOutput, p.ToolCallID))
				for _, sub := range p.Parts {
					if sub.Kind == llm.PartImage && len(sub.Data) > 0 {
						deferredImages = append(deferredImages, imageContentPart(sub.MimeType, sub.Data))
					}
				}
			}
			continue
		}

		// RoleUser
		var contentParts []sdk.ChatCompletionContentPartUnionParam
		if len(deferredImages) > 0 {
			contentParts = append(contentParts, deferredImages...)
			deferredImages = nil
		}
		hasImages := len(contentParts) > 0
		var textOnly strings.Builder
		for _, p := range m.Parts {
			switch p.Kind {
			case llm.PartText:
				if p.Text == "" {
					continue
				}
				textOnly.WriteString(p.Text)
				contentParts = append(contentParts, sdk.TextContentPart(p.Text))
			case llm.PartImage:
				if len(p.Data) == 0 {
					continue
				}
				hasImages = true
				contentParts = append(contentParts, imageContentPart(p.MimeType, p.Data))
			}
		}
		if hasImages {
			out = append(out, sdk.UserMessage(contentParts))
		} else if t := textOnly.String(); t != "" {
			out = append(out, sdk.UserMessage(t))
		}
	}

	flushDeferredImages()
	return out
}

func imageContentPart(mimeType string, data []byte) sdk.ChatCompletionContentPartUnionParam {
	encoded := base64.StdEncoding.EncodeToString(data)
	return sdk.ImageContentPart(sdk.ChatCompletionContentPartImageImageURLParam{
		URL: fmt.Sprintf("data:%s;base64,%s", mimeType, encoded),
	})
}

func mapStopReason(reason string) llm.StopReason {
	switch reason {
	case "stop":
		return llm.StopEndTurn
	case "tool_calls", "function_call":
		return llm.StopToolUse
	case "length":
		return llm.StopMaxTokens
	case "content_filter":
		return llm.StopRefusal
	default:
		return llm.StopOther
	}
}
