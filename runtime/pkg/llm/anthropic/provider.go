// Package anthropic implements llm.Provider using the official Anthropic Go SDK
// (github.com/anthropics/anthropic-sdk-go/v2).
package anthropic

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"iter"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/mzyas/albiagent/runtime/pkg/llm"
	"github.com/mzyas/albiagent/runtime/pkg/llm/internal/adapterutil"
)

const (
	defaultBaseURL         = "https://api.anthropic.com"
	defaultMaxTokens       = 64000
	defaultGenerateTimeout = 10 * time.Minute
)

// Config configures an Anthropic Messages Provider.
type Config struct {
	Name             string
	APIKey           string
	AuthToken        string
	NoAuth           bool
	BaseURL          string
	DefaultMaxTokens int
	HTTPClient       *http.Client
	Headers          map[string]*string
	UserAgent        string
}

// Provider implements llm.Provider on top of github.com/anthropics/anthropic-sdk-go/v2.
type Provider struct {
	name             string
	defaultMaxTokens int
	httpTimeout      time.Duration
	client           sdk.Client
}

var _ llm.Provider = (*Provider)(nil)

// New constructs an Anthropic Provider with internal SDK retries disabled and
// environment-variable credential fallbacks disabled.
func New(cfg Config) *Provider {
	name := cmp.Or(cfg.Name, "anthropic")
	baseURL := cmp.Or(cfg.BaseURL, defaultBaseURL)
	maxTokens := cfg.DefaultMaxTokens
	if maxTokens <= 0 {
		maxTokens = defaultMaxTokens
	}

	cleanBaseURL, baseQuery := adapterutil.SplitBaseURLQuery(baseURL)
	httpClient := cloneHTTPClient(cfg.HTTPClient, cfg)

	opts := []option.RequestOption{
		option.WithoutEnvironmentDefaults(),
		option.WithBaseURL(cleanBaseURL),
		option.WithMaxRetries(0),
	}
	if httpClient != nil {
		opts = append(opts, option.WithHTTPClient(httpClient))
	}

	if cfg.NoAuth || (cfg.AuthToken == "" && cfg.APIKey == "") {
		opts = append(opts, option.WithHeaderDel("X-Api-Key"), option.WithHeaderDel("Authorization"))
	} else if cfg.AuthToken != "" {
		opts = append(opts, option.WithAuthToken(cfg.AuthToken))
	} else {
		// In anthropic-sdk-go v2, option.WithAPIKey sends Authorization: Bearer;
		// set x-api-key explicitly to preserve standard x-api-key semantics.
		opts = append(opts, option.WithHeader("x-api-key", cfg.APIKey))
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
			v := cfg.Headers[k]
			if v == nil {
				opts = append(opts, option.WithHeaderDel(k))
			} else {
				opts = append(opts, option.WithHeader(k, *v))
			}
		}
	}

	var httpTimeout time.Duration
	if cfg.HTTPClient != nil {
		httpTimeout = cfg.HTTPClient.Timeout
	}

	return &Provider{
		name:             name,
		defaultMaxTokens: maxTokens,
		httpTimeout:      httpTimeout,
		client:           sdk.NewClient(opts...),
	}
}

func (p *Provider) Name() string { return p.name }

func nonStreamingTimeout(ctx context.Context, clientTimeout time.Duration) time.Duration {
	if dl, ok := ctx.Deadline(); ok {
		if rem := time.Until(dl); rem > 0 {
			return rem
		}
		return time.Millisecond
	}
	if clientTimeout > 0 {
		return clientTimeout
	}
	return defaultGenerateTimeout
}

func (p *Provider) Generate(ctx context.Context, req *llm.Request) (*llm.Response, error) {
	params, reqOpts, err := buildParams(req, p.defaultMaxTokens)
	if err != nil {
		return nil, &llm.Error{Provider: p.name, Kind: llm.ErrInvalidReq, Message: err.Error(), Err: err}
	}
	// Supply an explicit request timeout so the SDK's non-streaming safety guard
	// accepts large defaultMaxTokens (e.g. 64000) while honoring caller deadlines
	// and configured HTTPClient.Timeout values.
	callOpts := append([]option.RequestOption{option.WithRequestTimeout(nonStreamingTimeout(ctx, p.httpTimeout))}, reqOpts...)

	msg, err := p.client.Messages.New(ctx, params, callOpts...)
	if err != nil {
		return nil, mapError(p.name, err)
	}

	boundary := 0
	for i, blk := range msg.Content {
		if blk.Type == "fallback" {
			boundary = i
		}
	}

	parts := make([]llm.Part, 0, len(msg.Content))
	for i, blk := range msg.Content {
		if i < boundary && declinedByFallback(blk.Type) {
			continue
		}
		switch blk.Type {
		case "text":
			tb := blk.AsText()
			parts = append(parts, llm.Part{Kind: llm.PartText, Text: tb.Text})
		case "thinking":
			th := blk.AsThinking()
			parts = append(parts, llm.Part{Kind: llm.PartThinking, Text: th.Thinking, Signature: th.Signature})
		case "tool_use":
			tu := blk.AsToolUse()
			parts = append(parts, llm.Part{
				Kind:       llm.PartToolCall,
				ToolCallID: tu.ID,
				ToolName:   tu.Name,
				ToolArgs:   adapterutil.ParseToolArgs(string(tu.Input)),
			})
		default:
			parts = append(parts, llm.Part{Kind: llm.PartOpaque, Raw: json.RawMessage(blk.RawJSON())})
		}
	}

	var cached *int64
	if msg.Usage.JSON.CacheReadInputTokens.Valid() {
		v := msg.Usage.CacheReadInputTokens
		cached = &v
	}

	return &llm.Response{
		Message:    llm.Message{Role: llm.RoleAssistant, Parts: parts},
		StopReason: mapStopReason(string(msg.StopReason)),
		Usage: llm.Usage{
			InputTokens:  msg.Usage.InputTokens + msg.Usage.CacheCreationInputTokens,
			OutputTokens: msg.Usage.OutputTokens,
			CachedTokens: cached,
		},
	}, nil
}

func (p *Provider) Stream(ctx context.Context, req *llm.Request) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		params, reqOpts, err := buildParams(req, p.defaultMaxTokens)
		if err != nil {
			yield(llm.StreamEvent{}, &llm.Error{Provider: p.name, Kind: llm.ErrInvalidReq, Message: err.Error(), Err: err})
			return
		}

		stream := p.client.Messages.NewStreaming(ctx, params, reqOpts...)
		defer func() { _ = stream.Close() }()

		type accBlock struct {
			typ       string
			id        string
			name      string
			text      strings.Builder
			thinking  strings.Builder
			signature strings.Builder
			inputJSON strings.Builder
			// raw is the block as content_block_start sent it, replayed for
			// types this adapter does not interpret. redacted_thinking and
			// fallback arrive whole there, with no deltas.
			raw string
		}

		blocks := make(map[int64]*accBlock)
		var blockOrder []int64
		ensureBlock := func(idx int64) (*accBlock, error) {
			if err := adapterutil.CheckStreamIndex("Anthropic", int(idx)); err != nil {
				return nil, err
			}
			blk, ok := blocks[idx]
			if !ok {
				blk = &accBlock{}
				blocks[idx] = blk
				blockOrder = append(blockOrder, idx)
			}
			return blk, nil
		}

		var stopReason string
		var inputTokens, outputTokens, cacheWrite int64
		var cached *int64
		stopped := false

		for stream.Next() {
			ev := stream.Current()
			switch v := ev.AsAny().(type) {
			case sdk.MessageStartEvent:
				u := v.Message.Usage
				inputTokens = u.InputTokens
				if u.OutputTokens > 0 {
					outputTokens = u.OutputTokens
				}
				if u.JSON.CacheReadInputTokens.Valid() {
					c := u.CacheReadInputTokens
					cached = &c
				}
				if u.JSON.CacheCreationInputTokens.Valid() {
					cacheWrite = u.CacheCreationInputTokens
				}
				if v.Message.StopReason != "" {
					stopReason = string(v.Message.StopReason)
				}

			case sdk.ContentBlockStartEvent:
				blk, err := ensureBlock(v.Index)
				if err != nil {
					yield(llm.StreamEvent{}, &llm.Error{Provider: p.name, Kind: llm.ErrInvalidReq, Message: err.Error(), Err: err})
					return
				}
				blk.typ = v.ContentBlock.Type
				blk.raw = v.ContentBlock.RawJSON()
				blk.id = v.ContentBlock.ID
				blk.name = v.ContentBlock.Name
				if v.ContentBlock.Signature != "" {
					blk.signature.WriteString(v.ContentBlock.Signature)
				}
				if blk.typ == "tool_use" && !yield(llm.StreamEvent{Type: llm.EventToolCallStart}, nil) {
					return
				}
				if v.ContentBlock.Text != "" {
					blk.text.WriteString(v.ContentBlock.Text)
					if !yield(llm.StreamEvent{Type: llm.EventTextDelta, Delta: v.ContentBlock.Text}, nil) {
						return
					}
				}
				if v.ContentBlock.Thinking != "" {
					blk.thinking.WriteString(v.ContentBlock.Thinking)
					if !yield(llm.StreamEvent{Type: llm.EventThinkingDelta, Delta: v.ContentBlock.Thinking}, nil) {
						return
					}
				}

			case sdk.ContentBlockDeltaEvent:
				blk, err := ensureBlock(v.Index)
				if err != nil {
					yield(llm.StreamEvent{}, &llm.Error{Provider: p.name, Kind: llm.ErrInvalidReq, Message: err.Error(), Err: err})
					return
				}
				switch d := v.Delta.AsAny().(type) {
				case sdk.TextDelta:
					if d.Text != "" {
						blk.text.WriteString(d.Text)
						if !yield(llm.StreamEvent{Type: llm.EventTextDelta, Delta: d.Text}, nil) {
							return
						}
					}
				case sdk.ThinkingDelta:
					if d.Thinking != "" {
						blk.thinking.WriteString(d.Thinking)
						if !yield(llm.StreamEvent{Type: llm.EventThinkingDelta, Delta: d.Thinking}, nil) {
							return
						}
					}
				case sdk.SignatureDelta:
					blk.signature.WriteString(d.Signature)
				case sdk.InputJSONDelta:
					blk.inputJSON.WriteString(d.PartialJSON)
				}

			case sdk.MessageDeltaEvent:
				if v.Delta.StopReason != "" {
					stopReason = string(v.Delta.StopReason)
				}
				if v.Usage.JSON.OutputTokens.Valid() {
					outputTokens = v.Usage.OutputTokens
				}
				if v.Usage.JSON.CacheCreationInputTokens.Valid() {
					cacheWrite = v.Usage.CacheCreationInputTokens
				}
				if v.Usage.JSON.InputTokens.Valid() {
					inputTokens = v.Usage.InputTokens
				}
				if v.Usage.JSON.CacheReadInputTokens.Valid() {
					c := v.Usage.CacheReadInputTokens
					cached = &c
				}

			case sdk.MessageStopEvent:
				stopped = true
			}
		}

		if err := stream.Err(); err != nil {
			yield(llm.StreamEvent{}, mapError(p.name, err))
			return
		}
		if !stopped {
			if ctxErr := ctx.Err(); ctxErr != nil {
				yield(llm.StreamEvent{}, ctxErr)
				return
			}
			yield(llm.StreamEvent{}, &llm.Error{
				Provider: p.name,
				Kind:     llm.ErrStreamTrunc,
				Message:  "Anthropic stream ended without message_stop; the response is incomplete.",
			})
			return
		}

		slices.Sort(blockOrder)
		boundary := 0
		for i, idx := range blockOrder {
			if blocks[idx].typ == "fallback" {
				boundary = i
			}
		}

		// Tool calls are reported only now: a mid-output fallback closes the
		// declined model's tool_use block before the fallback block arrives.
		parts := make([]llm.Part, 0, len(blockOrder))
		for i, idx := range blockOrder {
			blk := blocks[idx]
			if i < boundary && declinedByFallback(blk.typ) {
				continue
			}
			switch blk.typ {
			case "text":
				parts = append(parts, llm.Part{Kind: llm.PartText, Text: blk.text.String()})
			case "thinking":
				parts = append(parts, llm.Part{
					Kind:      llm.PartThinking,
					Text:      blk.thinking.String(),
					Signature: blk.signature.String(),
				})
			case "tool_use":
				callPart := llm.Part{
					Kind:       llm.PartToolCall,
					ToolCallID: blk.id,
					ToolName:   blk.name,
					ToolArgs:   adapterutil.ParseToolArgs(blk.inputJSON.String()),
				}
				parts = append(parts, callPart)
				if !yield(llm.StreamEvent{Type: llm.EventToolCall, ToolCall: &callPart}, nil) {
					return
				}
			default:
				if blk.raw != "" {
					parts = append(parts, llm.Part{Kind: llm.PartOpaque, Raw: json.RawMessage(blk.raw)})
				}
			}
		}

		finalMsg := llm.Message{Role: llm.RoleAssistant, Parts: parts}
		finalUsage := llm.Usage{
			InputTokens:  inputTokens + cacheWrite,
			OutputTokens: outputTokens,
			CachedTokens: cached,
		}
		yield(llm.StreamEvent{
			Type:       llm.EventDone,
			Usage:      &finalUsage,
			StopReason: mapStopReason(stopReason),
			Message:    &finalMsg,
		}, nil)
	}
}

// declinedByFallback reports whether a block that precedes the last "fallback"
// block must be neither run nor sent back. After a mid-output server-side
// fallback it belongs to the model that declined; text and the fallback block
// itself are kept where they are.
//
// Server tool blocks have their own pairing rule and are not handled, since this
// project declares no server tools.
func declinedByFallback(blockType string) bool {
	switch blockType {
	case "thinking", "redacted_thinking", "connector_text", "tool_use":
		return true
	}
	return false
}

func mapError(providerName string, err error) error {
	if err == nil {
		return nil
	}
	if apiErr, ok := errors.AsType[*sdk.Error](err); ok {
		rawBody := strings.TrimSpace(apiErr.RawJSON())
		if apiErr.StatusCode >= 400 {
			var retryAfter time.Duration
			if apiErr.Response != nil {
				retryAfter = adapterutil.ParseRetryAfter(apiErr.Response.Header, time.Now())
			}
			msg := adapterutil.ClipErrorBody(rawBody, 600)
			if msg == "" {
				msg = apiErr.Message
			}
			if msg == "" {
				msg = apiErr.Error()
			}
			return &llm.Error{
				Provider:   providerName,
				Kind:       llm.ClassifyHTTPStatus(apiErr.StatusCode, rawBody),
				Status:     apiErr.StatusCode,
				Message:    msg,
				RetryAfter: retryAfter,
				Err:        err,
			}
		}

		// Mid-stream SSE error events arrive on an HTTP 200 response.
		msg := apiErr.Message
		if msg == "" {
			msg = adapterutil.ClipErrorBody(rawBody, 600)
		}
		if msg == "" {
			msg = "Anthropic API stream error."
		}
		return &llm.Error{
			Provider: providerName,
			Kind:     llm.ClassifyStreamError(msg, string(apiErr.Type())),
			Message:  msg,
			Err:      err,
		}
	}
	return err
}

func cloneHTTPClient(base *http.Client, cfg Config) *http.Client {
	noAuth := cfg.NoAuth || (cfg.APIKey == "" && cfg.AuthToken == "")
	stripAPI := noAuth && !adapterutil.HasHeader(cfg.Headers, "x-api-key")
	stripAuth := noAuth && !adapterutil.HasHeader(cfg.Headers, "authorization")
	if !stripAPI && !stripAuth {
		return base
	}
	src := base
	if src == nil {
		src = http.DefaultClient
	}
	cp := *src
	baseTransport := cp.Transport
	if baseTransport == nil {
		baseTransport = http.DefaultTransport
	}
	cp.Transport = &noAuthTransport{
		base:      baseTransport,
		stripAPI:  stripAPI,
		stripAuth: stripAuth,
	}
	return &cp
}

type noAuthTransport struct {
	base      http.RoundTripper
	stripAPI  bool
	stripAuth bool
}

func (t *noAuthTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	cloned := false
	cloneOnce := func() {
		if !cloned {
			req = req.Clone(req.Context())
			cloned = true
		}
	}
	if t.stripAPI && req.Header.Get("X-Api-Key") != "" {
		cloneOnce()
		req.Header.Del("X-Api-Key")
	}
	if t.stripAuth && req.Header.Get("Authorization") != "" {
		cloneOnce()
		req.Header.Del("Authorization")
	}
	return t.base.RoundTrip(req)
}
