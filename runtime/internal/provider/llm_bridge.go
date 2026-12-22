package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/mzyas/albiagent/runtime/internal/fsutil"
	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/pkg/llm"
)

const bridgeRedirectedHeader = "X-Albiagent-Internal-Redirected"

type turnBridgeMeta struct {
	ProviderID     string
	Model          string
	WireAPI        types.WireAPI
	APILabel       string
	PreserveNative bool
}

type bridgedProviderError struct {
	apiLabel string
	cause    *llm.Error
}

func (e *bridgedProviderError) Error() string {
	if e.cause.Status > 0 {
		if e.cause.Message != "" {
			return fmt.Sprintf("%s (%d): %s", e.apiLabel, e.cause.Status, e.cause.Message)
		}
		return fmt.Sprintf("%s (%d).", e.apiLabel, e.cause.Status)
	}
	return e.cause.Message
}

func (e *bridgedProviderError) Is(target error) bool {
	return e.cause.Kind == llm.ErrContextLength && target == types.ErrContextOverflow
}

func (e *bridgedProviderError) Unwrap() error {
	return e.cause
}

func wrapBridgeError(apiLabel string, err error) error {
	if err == nil {
		return nil
	}
	if llmErr, ok := errors.AsType[*llm.Error](err); ok {
		return &bridgedProviderError{apiLabel: apiLabel, cause: llmErr}
	}
	return err
}

func runLLMTurn(
	ctx context.Context,
	prov llm.Provider,
	req *llm.Request,
	meta turnBridgeMeta,
	onEvent func(types.StreamEvent),
) (types.TurnResult, error) {
	var doneEvent llm.StreamEvent
	gotDone := false

	for ev, err := range prov.Stream(ctx, req) {
		if err != nil {
			return types.TurnResult{}, wrapBridgeError(meta.APILabel, err)
		}
		switch ev.Type {
		case llm.EventTextDelta:
			if ev.Delta != "" && onEvent != nil {
				onEvent(types.StreamEvent{Type: types.StreamTextDelta, Text: ev.Delta})
			}
		case llm.EventThinkingDelta:
			if ev.Delta != "" && onEvent != nil {
				onEvent(types.StreamEvent{Type: types.StreamReasoningDelta, Text: ev.Delta})
			}
		case llm.EventToolCallStart:
			if onEvent != nil {
				onEvent(types.StreamEvent{Type: types.StreamToolCallStart})
			}
		case llm.EventToolCall:
			// Tool calls are collected into the final TurnResult.Message.Content,
			// matching internal/provider's existing streaming contract.
		case llm.EventDone:
			doneEvent = ev
			gotDone = true
		}
	}

	if !gotDone {
		return types.TurnResult{}, truncatedStreamError(ctx, meta.APILabel, "a completion event")
	}

	var content []types.ContentPart
	var native *types.NativePayload
	if doneEvent.Message != nil {
		for _, p := range doneEvent.Message.Parts {
			switch p.Kind {
			case llm.PartText:
				if p.Text != "" {
					content = append(content, types.ContentPart{Type: "text", Text: p.Text})
				}
			case llm.PartToolCall:
				content = append(content, types.ContentPart{
					Type:  "tool_call",
					ID:    p.ToolCallID,
					Name:  p.ToolName,
					Input: p.ToolArgs,
				})
			case llm.PartThinking:
				// Thinking blocks are streamed via StreamReasoningDelta and stored
				// in Message.Native for same-provider multi-turn replay.
			}
		}
		if meta.PreserveNative && len(doneEvent.Message.Parts) > 0 {
			if payloadBytes, err := fsutil.MarshalJSONNoEscape(doneEvent.Message.Parts); err == nil {
				native = &types.NativePayload{
					Provider: meta.ProviderID,
					Model:    meta.Model,
					API:      string(meta.WireAPI),
					Payload:  payloadBytes,
				}
			}
		}
	}

	var usage types.Usage
	if doneEvent.Usage != nil {
		usage.InputTokens = int(doneEvent.Usage.InputTokens)
		usage.OutputTokens = int(doneEvent.Usage.OutputTokens)
		if doneEvent.Usage.CachedTokens != nil {
			v := int(*doneEvent.Usage.CachedTokens)
			usage.CacheReadTokens = &v
		}
	}

	return types.TurnResult{
		Message: types.Message{
			Role:    "assistant",
			Content: content,
			Native:  native,
		},
		StopReason: mapLLMStopReason(doneEvent.StopReason),
		Usage:      usage,
	}, nil
}

func mapLLMStopReason(r llm.StopReason) types.StopReason {
	switch r {
	case llm.StopEndTurn:
		return types.StopReasonEndTurn
	case llm.StopToolUse:
		return types.StopReasonToolUse
	case llm.StopMaxTokens:
		return types.StopReasonMaxTokens
	case llm.StopRefusal:
		return types.StopReasonRefusal
	default:
		return types.StopReasonOther
	}
}

// isIRPayload reports whether a decoded native payload came from this bridge.
// A payload saved in a vendor's own block format decodes without an error, but
// with no Kind set.
func isIRPayload(parts []llm.Part) bool {
	return len(parts) > 0 && !slices.ContainsFunc(parts, func(p llm.Part) bool { return p.Kind == "" })
}

func typesMessagesToLLM(messages []types.Message, target HistoryTarget, maxToolID int) []llm.Message {
	history := NormalizeHistory(messages, target, maxToolID)
	callNames := make(map[string]string)
	out := make([]llm.Message, 0, len(history))

	for _, m := range history {
		if m.Role == "assistant" {
			if ReplaysNatively(m, target) && len(m.Native.Payload) > 0 {
				var nativeParts []llm.Part
				if err := json.Unmarshal(m.Native.Payload, &nativeParts); err == nil && isIRPayload(nativeParts) {
					for _, np := range nativeParts {
						if np.Kind == llm.PartToolCall && np.ToolCallID != "" && np.ToolName != "" {
							callNames[np.ToolCallID] = np.ToolName
						}
					}
					out = append(out, llm.Message{Role: llm.RoleAssistant, Parts: nativeParts})
					continue
				}
			}
			var parts []llm.Part
			for _, p := range m.Content {
				switch p.Type {
				case "text":
					if p.Text != "" {
						parts = append(parts, llm.Part{Kind: llm.PartText, Text: p.Text})
					}
				case "tool_call":
					if p.ID != "" && p.Name != "" {
						callNames[p.ID] = p.Name
					}
					parts = append(parts, llm.Part{
						Kind:       llm.PartToolCall,
						ToolCallID: p.ID,
						ToolName:   p.Name,
						ToolArgs:   p.Input,
					})
				}
			}
			if len(parts) > 0 {
				out = append(out, llm.Message{Role: llm.RoleAssistant, Parts: parts})
			}
			continue
		}

		var toolParts []llm.Part
		var userParts []llm.Part
		for _, p := range m.Content {
			switch p.Type {
			case "tool_result":
				images, rejected := ExtractToolResultImages(p.Parts)
				output := p.Content
				if len(rejected) > 0 {
					var joined []string
					if output != "" {
						joined = append(joined, output)
					}
					joined = append(joined, rejected...)
					output = strings.Join(joined, "\n")
				}
				subParts := make([]llm.Part, 0, len(images))
				for _, img := range images {
					if data, err := base64.StdEncoding.DecodeString(img.Data); err == nil {
						subParts = append(subParts, llm.Part{Kind: llm.PartImage, MimeType: img.MimeType, Data: data})
					}
				}
				toolParts = append(toolParts, llm.Part{
					Kind:       llm.PartToolResult,
					ToolCallID: p.CallID,
					ToolName:   callNames[p.CallID],
					ToolOutput: output,
					IsError:    p.IsError != nil && *p.IsError,
					Parts:      subParts,
				})
			case "text":
				if p.Text != "" {
					userParts = append(userParts, llm.Part{Kind: llm.PartText, Text: p.Text})
				}
			case "image":
				img, reason, ok := ValidateImagePart(p.MimeType, p.Data)
				if ok {
					if data, err := base64.StdEncoding.DecodeString(img.Data); err == nil {
						userParts = append(userParts, llm.Part{Kind: llm.PartImage, MimeType: img.MimeType, Data: data})
					}
				} else {
					userParts = append(userParts, llm.Part{Kind: llm.PartText, Text: fmt.Sprintf("[omitted image: %s]", reason)})
				}
			}
		}
		if len(toolParts) > 0 {
			out = append(out, llm.Message{Role: llm.RoleTool, Parts: toolParts})
		}
		if len(userParts) > 0 {
			out = append(out, llm.Message{Role: llm.RoleUser, Parts: userParts})
		}
	}

	return out
}

func toolSpecsToLLM(specs []types.ToolSpec) []llm.ToolDef {
	if len(specs) == 0 {
		return nil
	}
	out := make([]llm.ToolDef, len(specs))
	for i, s := range specs {
		var rawSchema []byte
		if s.InputSchema != nil {
			if b, err := fsutil.MarshalJSONNoEscape(s.InputSchema); err == nil {
				rawSchema = b
			}
		}
		out[i] = llm.ToolDef{
			Name:        s.Name,
			Description: s.Description,
			Parameters:  rawSchema,
		}
	}
	return out
}

func mergeHeaders(sources ...types.ProviderHeaders) map[string]*string {
	var out map[string]*string
	for _, src := range sources {
		if len(src) == 0 {
			continue
		}
		if out == nil {
			out = make(map[string]*string, len(src))
		}
		for k, v := range src {
			canon := http.CanonicalHeaderKey(k)
			if v == nil {
				out[canon] = nil
				continue
			}
			val := *v
			out[canon] = &val
		}
	}
	return out
}

type bridgeCallOverrideKey struct{}

type bridgeCallOverride struct {
	overrideURL *url.URL
	headers     map[string]*string
}

func withBridgeCallOverride(ctx context.Context, overrideURL string, headers map[string]*string) context.Context {
	var parsed *url.URL
	if overrideURL != "" {
		if u, err := url.Parse(overrideURL); err == nil {
			parsed = u
		}
	}
	return context.WithValue(ctx, bridgeCallOverrideKey{}, bridgeCallOverride{
		overrideURL: parsed,
		headers:     headers,
	})
}

// bridgeHTTPClient wraps base so bridgeTransport is the single layer applying
// per-provider/per-model headers, User-Agent, and per-call endpoint overrides
// after any inner SDK adapter transport runs. Inside it is
// plaintextCredentialGuard (unless allowPlaintext), so the guard sees the
// headers and URL bridgeTransport put on.
func bridgeHTTPClient(base *http.Client, providerID string, allowPlaintext bool) *http.Client {
	src := guardPlaintextCredentials(httpClientOrDefault(base), providerID, allowPlaintext)
	cp := *src
	baseTransport := cp.Transport
	if baseTransport == nil {
		baseTransport = http.DefaultTransport
	}
	origCheck := cp.CheckRedirect
	cp.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if origCheck != nil {
			if err := origCheck(req, via); err != nil {
				return err
			}
		} else if len(via) >= maxRedirects {
			return errors.New("stopped after too many redirects")
		}
		// Tag redirected requests via a transient header so bridgeTransport leaves
		// the redirect target URL intact instead of re-applying overrideURL.
		req.Header.Set(bridgeRedirectedHeader, "1")
		return nil
	}
	cp.Transport = &bridgeTransport{base: baseTransport}
	return &cp
}

type bridgeTransport struct {
	base http.RoundTripper
}

func (t *bridgeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	redirected := req.Header.Get(bridgeRedirectedHeader) != ""
	cloned := req.Clone(req.Context())
	cloned.Header.Del(bridgeRedirectedHeader)

	ov, _ := req.Context().Value(bridgeCallOverrideKey{}).(bridgeCallOverride)
	if ov.overrideURL != nil && !redirected {
		u := *ov.overrideURL
		cloned.URL = &u
		cloned.Host = u.Host
	}

	uaVal, hasUA := ov.headers["User-Agent"]
	if !hasUA {
		cloned.Header.Set("User-Agent", UserAgent())
	} else if uaVal == nil {
		// Leave the key present with an empty value so DefaultHTTPClient's
		// userAgentTransport sees it was explicitly suppressed.
		cloned.Header.Set("User-Agent", "")
	} else {
		cloned.Header.Set("User-Agent", *uaVal)
	}

	for k, v := range ov.headers {
		if strings.EqualFold(k, "User-Agent") {
			continue
		}
		if v == nil {
			cloned.Header.Del(k)
		} else {
			cloned.Header.Set(k, *v)
		}
	}

	return t.base.RoundTrip(cloned)
}
