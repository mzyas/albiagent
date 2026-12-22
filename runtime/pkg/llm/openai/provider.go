// Package openai implements llm.Provider using the official OpenAI Go SDK
// (github.com/openai/openai-go/v4) for Chat Completions and compatible endpoints.
package openai

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"iter"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/mzyas/albiagent/runtime/pkg/llm"
	"github.com/mzyas/albiagent/runtime/pkg/llm/internal/adapterutil"
	sdk "github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
	"github.com/openai/openai-go/v4/packages/respjson"
	"github.com/openai/openai-go/v4/packages/ssestream"
)

const defaultBaseURL = "https://api.openai.com/v1"

// responseHeaderTimeout matches the bound of the HTTP client sdk.NewClient would
// supply, so a server that never answers cannot hang a request forever.
const responseHeaderTimeout = 10 * time.Minute

// Config configures an OpenAI Chat Completions Provider.
type Config struct {
	Name       string
	APIKey     string
	NoAuth     bool
	BaseURL    string
	HTTPClient *http.Client
	Headers    map[string]*string
	UserAgent  string
}

// Provider implements llm.Provider on top of github.com/openai/openai-go/v4.
type Provider struct {
	name    string
	chat    sdk.ChatCompletionService
	refusal error // answers every request: the credentials would go over plaintext HTTP to another machine
}

var _ llm.Provider = (*Provider)(nil)

// New constructs an OpenAI Provider with internal SDK retries disabled. It builds
// the Chat Completions service directly: sdk.NewClient would also read OPENAI_*
// environment variables, custom headers among them, and this SDK has no switch
// to turn that off.
func New(cfg Config) *Provider {
	name := cmp.Or(cfg.Name, "openai")
	baseURL := cmp.Or(cfg.BaseURL, defaultBaseURL)

	cleanBaseURL, baseQuery := adapterutil.SplitBaseURLQuery(baseURL)

	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = defaultHTTPClient()
	}

	base, err := url.Parse(cleanBaseURL)
	if err != nil {
		base = &url.URL{} // the SDK reports the bad URL on the first request
	}
	auth := authorization(cfg)

	// The SDK never holds the credentials: authTransport puts them on.
	opts := []option.RequestOption{
		option.WithBaseURL(cleanBaseURL),
		option.WithMaxRetries(0),
		option.WithHTTPClient(withAuth(httpClient, base, auth)),
		option.WithAPIKey(""),
		option.WithHeaderDel("Authorization"),
	}
	if len(baseQuery) > 0 {
		keys := slices.Collect(maps.Keys(baseQuery))
		slices.Sort(keys)
		for _, k := range keys {
			for _, v := range baseQuery[k] {
				opts = append(opts, option.WithQueryAdd(k, v))
			}
		}
	}
	if cfg.UserAgent != "" {
		opts = append(opts, option.WithHeader("User-Agent", cfg.UserAgent))
	}
	if len(cfg.Headers) > 0 {
		keys := slices.Collect(maps.Keys(cfg.Headers))
		slices.Sort(keys)
		for _, k := range keys {
			if strings.EqualFold(k, "Authorization") {
				continue // part of auth
			}
			v := cfg.Headers[k]
			if v == nil {
				opts = append(opts, option.WithHeaderDel(k))
			} else {
				opts = append(opts, option.WithHeader(k, *v))
			}
		}
	}

	var refusal error
	if auth != "" && base.Scheme == "http" && !loopback(base.Hostname()) {
		refusal = &llm.Error{
			Provider: name,
			Kind:     llm.ErrInvalidReq,
			Message:  "the base URL is plain http:// to another machine, and credentials are sent only over https://. Use an https:// address, or localhost for a server on this machine.",
		}
	}

	return &Provider{
		name:    name,
		chat:    sdk.NewChatCompletionService(opts...),
		refusal: refusal,
	}
}

// authorization is the Authorization header that cfg asks for, "" for none. An entry in cfg.Headers wins over
// the key.
func authorization(cfg Config) string {
	for k, v := range cfg.Headers {
		if strings.EqualFold(k, "Authorization") {
			if v == nil {
				return ""
			}
			return *v
		}
	}
	if cfg.NoAuth || cfg.APIKey == "" {
		return ""
	}
	return "Bearer " + cfg.APIKey
}

// loopback reports whether host is this machine by the rule the SDK applies to plaintext credentials:
// localhost or a literal loopback IP.
func loopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func defaultHTTPClient() *http.Client {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return http.DefaultClient
	}
	transport := base.Clone()
	transport.ResponseHeaderTimeout = responseHeaderTimeout
	return &http.Client{Transport: transport}
}

func (p *Provider) Name() string { return p.name }

func (p *Provider) Generate(ctx context.Context, req *llm.Request) (*llm.Response, error) {
	if p.refusal != nil {
		return nil, p.refusal
	}
	params, reqOpts, err := buildParams(req, false)
	if err != nil {
		return nil, &llm.Error{Provider: p.name, Kind: llm.ErrInvalidReq, Message: err.Error(), Err: err}
	}

	comp, err := p.chat.New(ctx, params, reqOpts...)
	if err != nil {
		return nil, mapError(p.name, err)
	}

	var parts []llm.Part
	var stopReason llm.StopReason
	if len(comp.Choices) > 0 {
		ch := comp.Choices[0]
		stopReason = mapStopReason(ch.FinishReason)
		if r := extractStringExtra(ch.Message.JSON.ExtraFields, "reasoning_content"); r != "" {
			parts = append(parts, llm.Part{Kind: llm.PartThinking, Text: r})
		}
		if ch.Message.Content != "" {
			parts = append(parts, llm.Part{Kind: llm.PartText, Text: ch.Message.Content})
		}
		for _, tc := range ch.Message.ToolCalls {
			parts = append(parts, llm.Part{
				Kind:       llm.PartToolCall,
				ToolCallID: tc.ID,
				ToolName:   tc.Function.Name,
				ToolArgs:   adapterutil.ParseToolArgs(tc.Function.Arguments),
			})
		}
	}
	if stopReason == "" {
		stopReason = llm.StopOther
	}

	usage := extractUsage(comp.Usage)
	return &llm.Response{
		Message:    llm.Message{Role: llm.RoleAssistant, Parts: parts},
		StopReason: stopReason,
		Usage:      usage,
	}, nil
}

func (p *Provider) Stream(ctx context.Context, req *llm.Request) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		if p.refusal != nil {
			yield(llm.StreamEvent{}, p.refusal)
			return
		}
		params, reqOpts, err := buildParams(req, true)
		if err != nil {
			yield(llm.StreamEvent{}, &llm.Error{Provider: p.name, Kind: llm.ErrInvalidReq, Message: err.Error(), Err: err})
			return
		}

		stream := p.chat.NewStreaming(ctx, params, reqOpts...)
		defer func() { _ = stream.Close() }()

		type accCall struct {
			id   string
			name strings.Builder
			args strings.Builder
		}
		calls := make(map[int64]*accCall)
		var callOrder []int64

		var textBuf strings.Builder
		var thinkingBuf strings.Builder
		var finishReason string
		var usage llm.Usage

		for stream.Next() {
			chunk := stream.Current()
			if rawErr, ok := extraFieldRaw(chunk.JSON.ExtraFields, "error"); ok {
				if streamErr := parseChunkError(p.name, rawErr, nil); streamErr != nil {
					yield(llm.StreamEvent{}, streamErr)
					return
				}
			}

			if chunk.JSON.Usage.Valid() {
				usage = extractUsage(chunk.Usage)
			}

			if len(chunk.Choices) == 0 {
				continue
			}
			ch := chunk.Choices[0]
			if ch.Delta.Content != "" {
				textBuf.WriteString(ch.Delta.Content)
				if !yield(llm.StreamEvent{Type: llm.EventTextDelta, Delta: ch.Delta.Content}, nil) {
					return
				}
			}
			if reasoning := extractStringExtra(ch.Delta.JSON.ExtraFields, "reasoning_content"); reasoning != "" {
				thinkingBuf.WriteString(reasoning)
				if !yield(llm.StreamEvent{Type: llm.EventThinkingDelta, Delta: reasoning}, nil) {
					return
				}
			}
			for _, tc := range ch.Delta.ToolCalls {
				if err := adapterutil.CheckStreamIndex("Chat Completions", int(tc.Index)); err != nil {
					yield(llm.StreamEvent{}, &llm.Error{Provider: p.name, Kind: llm.ErrInvalidReq, Message: err.Error(), Err: err})
					return
				}
				slot, exists := calls[tc.Index]
				if !exists {
					slot = &accCall{}
					calls[tc.Index] = slot
					callOrder = append(callOrder, tc.Index)
					if !yield(llm.StreamEvent{Type: llm.EventToolCallStart}, nil) {
						return
					}
				}
				if tc.ID != "" {
					slot.id = tc.ID
				}
				if tc.Function.Name != "" {
					slot.name.WriteString(tc.Function.Name)
				}
				if tc.Function.Arguments != "" {
					slot.args.WriteString(tc.Function.Arguments)
				}
			}
			if ch.FinishReason != "" {
				finishReason = ch.FinishReason
			}
		}

		if err := stream.Err(); err != nil {
			yield(llm.StreamEvent{}, mapError(p.name, err))
			return
		}
		if finishReason == "" {
			if ctxErr := ctx.Err(); ctxErr != nil {
				yield(llm.StreamEvent{}, ctxErr)
				return
			}
			yield(llm.StreamEvent{}, &llm.Error{
				Provider: p.name,
				Kind:     llm.ErrStreamTrunc,
				Message:  "Chat Completions stream ended without a finish_reason; the response is incomplete.",
			})
			return
		}

		slices.Sort(callOrder)
		var parts []llm.Part
		if thinkingBuf.Len() > 0 {
			parts = append(parts, llm.Part{Kind: llm.PartThinking, Text: thinkingBuf.String()})
		}
		if textBuf.Len() > 0 {
			parts = append(parts, llm.Part{Kind: llm.PartText, Text: textBuf.String()})
		}
		for _, idx := range callOrder {
			slot := calls[idx]
			callPart := llm.Part{
				Kind:       llm.PartToolCall,
				ToolCallID: slot.id,
				ToolName:   slot.name.String(),
				ToolArgs:   adapterutil.ParseToolArgs(slot.args.String()),
			}
			parts = append(parts, callPart)
			cp := callPart
			if !yield(llm.StreamEvent{Type: llm.EventToolCall, ToolCall: &cp}, nil) {
				return
			}
		}

		finalMsg := llm.Message{Role: llm.RoleAssistant, Parts: parts}
		finalUsage := usage
		yield(llm.StreamEvent{
			Type:       llm.EventDone,
			Usage:      &finalUsage,
			StopReason: mapStopReason(finishReason),
			Message:    &finalMsg,
		}, nil)
	}
}

func extractUsage(u sdk.CompletionUsage) llm.Usage {
	var cached *int64
	if u.PromptTokensDetails.JSON.CachedTokens.Valid() {
		v := u.PromptTokensDetails.CachedTokens
		cached = &v
	} else if raw, ok := extraFieldRaw(u.JSON.ExtraFields, "prompt_cache_hit_tokens"); ok {
		var v int64
		if json.Unmarshal([]byte(raw), &v) == nil {
			cached = &v
		}
	}
	var cachedVal int64
	if cached != nil {
		cachedVal = *cached
	}
	return llm.Usage{
		InputTokens:     adapterutil.UncachedInput(u.PromptTokens, cachedVal),
		OutputTokens:    u.CompletionTokens,
		CachedTokens:    cached,
		ReasoningTokens: u.CompletionTokensDetails.ReasoningTokens,
	}
}

func extraFieldRaw(extra map[string]respjson.Field, key string) (string, bool) {
	f, ok := extra[key]
	if !ok {
		return "", false
	}
	raw := strings.TrimSpace(f.Raw())
	if raw == "" || raw == respjson.Null {
		return "", false
	}
	return raw, true
}

func extractStringExtra(extra map[string]respjson.Field, key string) string {
	raw, ok := extraFieldRaw(extra, key)
	if !ok {
		return ""
	}
	var s string
	if json.Unmarshal([]byte(raw), &s) == nil {
		return s
	}
	return ""
}

func parseChunkError(providerName, rawError string, cause error) error {
	var obj struct {
		Message string `json:"message"`
		Code    string `json:"code"`
	}
	if err := json.Unmarshal([]byte(rawError), &obj); err == nil && obj.Message != "" {
		return &llm.Error{
			Provider: providerName,
			Kind:     llm.ClassifyStreamError(obj.Message, obj.Code),
			Message:  obj.Message,
			Err:      cause,
		}
	}
	var msg string
	if err := json.Unmarshal([]byte(rawError), &msg); err == nil && msg != "" {
		return &llm.Error{
			Provider: providerName,
			Kind:     llm.ClassifyStreamError(msg, ""),
			Message:  msg,
			Err:      cause,
		}
	}
	return nil
}

func mapError(providerName string, err error) error {
	if err == nil {
		return nil
	}
	if apiErr, ok := errors.AsType[*sdk.Error](err); ok {
		body := readAPIErrorBody(apiErr)
		kind := llm.ClassifyHTTPStatus(apiErr.StatusCode, body)
		var retryAfter time.Duration
		if apiErr.Response != nil {
			retryAfter = adapterutil.ParseRetryAfter(apiErr.Response.Header, time.Now())
		}
		msg := adapterutil.ClipErrorBody(body, 600)
		if msg == "" {
			msg = apiErr.Error()
		}
		return &llm.Error{
			Provider:   providerName,
			Kind:       kind,
			Status:     apiErr.StatusCode,
			Message:    msg,
			RetryAfter: retryAfter,
			Err:        err,
		}
	}
	if streamErr, ok := errors.AsType[*ssestream.StreamError](err); ok {
		var env struct {
			Error json.RawMessage `json:"error"`
		}
		if json.Unmarshal(streamErr.Event.Data, &env) == nil && len(env.Error) > 0 {
			if parsed := parseChunkError(providerName, string(env.Error), err); parsed != nil {
				return parsed
			}
		}
		return &llm.Error{
			Provider: providerName,
			Kind:     llm.ClassifyStreamError(streamErr.Message, ""),
			Message:  streamErr.Message,
			Err:      err,
		}
	}
	return err
}

func readAPIErrorBody(apiErr *sdk.Error) string {
	if apiErr.Response != nil && apiErr.Response.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(apiErr.Response.Body, 16*1024))
		if err == nil {
			apiErr.Response.Body = io.NopCloser(bytes.NewReader(raw))
			if trimmed := strings.TrimSpace(string(raw)); trimmed != "" {
				return trimmed
			}
		}
	}
	return strings.TrimSpace(apiErr.RawJSON())
}

// withAuth returns a copy of base whose transport is authTransport.
func withAuth(base *http.Client, origin *url.URL, auth string) *http.Client {
	cp := *base
	next := cp.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	cp.Transport = &authTransport{origin: origin, auth: auth, base: next}
	return &cp
}

// authTransport is where the adapter's credentials go on, instead of in the SDK (why: runtime/AGENTS.md).
// Authorization is auth on requests to origin and absent from any other: net/http calls the transport again
// for each redirect hop.
type authTransport struct {
	origin *url.URL
	auth   string
	base   http.RoundTripper
}

func (t *authTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context()) // a RoundTripper must not change the request it is given
	if t.auth != "" && sameOrigin(t.origin, req.URL) {
		req.Header.Set("Authorization", t.auth)
	} else {
		req.Header.Del("Authorization")
	}
	return t.base.RoundTrip(req)
}

// sameOrigin compares scheme and host as written: a hop that spells out the default port counts as another
// origin, and goes without the credentials.
func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}
