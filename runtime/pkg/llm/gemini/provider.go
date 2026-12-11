// Package gemini implements llm.Provider using the official Google GenAI Go SDK
// (google.golang.org/genai).
package gemini

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/mzyas/albiagent/runtime/pkg/llm"
	"github.com/mzyas/albiagent/runtime/pkg/llm/internal/adapterutil"
	"google.golang.org/genai"
)

const (
	defaultBaseURL = "https://generativelanguage.googleapis.com/v1beta"
	noKeySentinel  = "albiagent-no-api-key"
)

var versionSegmentRe = regexp.MustCompile(`^v\d+(?:alpha\d*|beta\d*)?$`)

// Config configures a Google Gemini Provider.
type Config struct {
	Name        string
	APIKey      string
	BearerToken string
	NoAuth      bool
	BaseURL     string
	APIVersion  string
	Backend     genai.Backend
	Project     string
	Location    string
	HTTPClient  *http.Client
	Headers     map[string]*string
	UserAgent   string
}

// Provider implements llm.Provider on top of google.golang.org/genai.
type Provider struct {
	name      string
	headers   map[string]*string
	client    *genai.Client
	initError error
}

var _ llm.Provider = (*Provider)(nil)

// New constructs a Google Gemini Provider with internal SDK retries disabled and
// environment-variable fallbacks neutralized.
func New(cfg Config) *Provider {
	name := cmp.Or(cfg.Name, "gemini")
	rawBase := cmp.Or(cfg.BaseURL, defaultBaseURL)

	rootURL, inferredVer, baseQuery := parseGeminiBaseURL(rawBase)
	apiVer := cmp.Or(cfg.APIVersion, inferredVer)
	backend := cfg.Backend
	if backend == genai.BackendUnspecified {
		backend = genai.BackendGeminiAPI
	}

	httpClient := cloneHTTPClient(cfg.HTTPClient, cfg, baseQuery)

	apiKey := cfg.APIKey
	if cfg.NoAuth || cfg.BearerToken != "" || apiKey == "" {
		// Prevent genai.NewClient from reading GEMINI_API_KEY / GOOGLE_API_KEY env vars;
		// geminiTransport strips this placeholder before sending the request.
		apiKey = noKeySentinel
	}

	cc := &genai.ClientConfig{
		APIKey:     apiKey,
		Backend:    backend,
		Project:    cfg.Project,
		Location:   cfg.Location,
		HTTPClient: httpClient,
		HTTPOptions: genai.HTTPOptions{
			BaseURL:      rootURL,
			APIVersion:   apiVer,
			RetryOptions: &genai.HTTPRetryOptions{Attempts: genai.Ptr[int32](1)},
		},
	}

	client, err := genai.NewClient(context.Background(), cc)
	return &Provider{
		name:      name,
		headers:   maps.Clone(cfg.Headers),
		client:    client,
		initError: err,
	}
}

func (p *Provider) Name() string { return p.name }

func (p *Provider) Generate(ctx context.Context, req *llm.Request) (*llm.Response, error) {
	if p.initError != nil {
		return nil, &llm.Error{Provider: p.name, Kind: llm.ErrInvalidReq, Message: p.initError.Error(), Err: p.initError}
	}
	model, contents, cfg, err := buildParams(req, p.headers)
	if err != nil {
		return nil, &llm.Error{Provider: p.name, Kind: llm.ErrInvalidReq, Message: err.Error(), Err: err}
	}

	var capState httpErrorCapture
	callCtx := withHTTPErrorCapture(ctx, &capState)

	resp, err := p.client.Models.GenerateContent(callCtx, model, contents, cfg)
	if err != nil {
		statusFallback, delay := capState.load()
		return nil, mapError(p.name, err, statusFallback, delay)
	}

	var parts []llm.Part
	var finishReason genai.FinishReason
	hasToolCall := false
	promptBlocked := resp.PromptFeedback != nil && resp.PromptFeedback.BlockReason != ""
	callSeq := 0

	if len(resp.Candidates) > 0 && resp.Candidates[0] != nil {
		cand := resp.Candidates[0]
		finishReason = cand.FinishReason
		if cand.Content != nil {
			for _, part := range cand.Content.Parts {
				if part == nil {
					continue
				}
				converted, isCall := convertResponsePart(part, &callSeq)
				if isCall {
					hasToolCall = true
				}
				if converted != nil {
					parts = append(parts, *converted)
				}
			}
		}
	}

	return &llm.Response{
		Message:    llm.Message{Role: llm.RoleAssistant, Parts: parts},
		StopReason: mapFinishReason(finishReason, hasToolCall, promptBlocked),
		Usage:      extractUsage(resp.UsageMetadata),
	}, nil
}

func (p *Provider) Stream(ctx context.Context, req *llm.Request) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		if p.initError != nil {
			yield(llm.StreamEvent{}, &llm.Error{Provider: p.name, Kind: llm.ErrInvalidReq, Message: p.initError.Error(), Err: p.initError})
			return
		}
		model, contents, cfg, err := buildParams(req, p.headers)
		if err != nil {
			yield(llm.StreamEvent{}, &llm.Error{Provider: p.name, Kind: llm.ErrInvalidReq, Message: err.Error(), Err: err})
			return
		}

		var capState httpErrorCapture
		callCtx := withHTTPErrorCapture(ctx, &capState)

		parts := streamPartBuilder{activeIdx: -1}
		var finishReason genai.FinishReason
		var usage llm.Usage
		sawCandidate := false
		promptBlocked := false
		hasToolCall := false
		callSeq := 0

		for chunk, err := range p.client.Models.GenerateContentStream(callCtx, model, contents, cfg) {
			if err != nil {
				statusFallback, delay := capState.load()
				yield(llm.StreamEvent{}, mapError(p.name, err, statusFallback, delay))
				return
			}
			if chunk == nil {
				continue
			}
			if chunk.UsageMetadata != nil {
				usage = mergeUsage(usage, extractUsage(chunk.UsageMetadata))
			}
			if chunk.PromptFeedback != nil && chunk.PromptFeedback.BlockReason != "" {
				promptBlocked = true
			}
			if len(chunk.Candidates) == 0 || chunk.Candidates[0] == nil {
				continue
			}
			sawCandidate = true
			cand := chunk.Candidates[0]
			if cand.FinishReason != "" {
				finishReason = cand.FinishReason
			}
			if cand.Content == nil {
				continue
			}
			for _, part := range cand.Content.Parts {
				if part == nil {
					continue
				}
				converted, isCall := parts.add(part, &callSeq)
				if converted == nil {
					continue
				}
				switch {
				case isCall:
					hasToolCall = true
					cp := *converted
					if !yield(llm.StreamEvent{Type: llm.EventToolCall, ToolCall: &cp}, nil) {
						return
					}
				case converted.Kind == llm.PartThinking && converted.Text != "":
					if !yield(llm.StreamEvent{Type: llm.EventThinkingDelta, Delta: converted.Text}, nil) {
						return
					}
				case converted.Kind == llm.PartText && converted.Text != "":
					if !yield(llm.StreamEvent{Type: llm.EventTextDelta, Delta: converted.Text}, nil) {
						return
					}
				}
			}
		}

		if finishReason == "" && !(promptBlocked && !sawCandidate) {
			if ctxErr := ctx.Err(); ctxErr != nil {
				yield(llm.StreamEvent{}, ctxErr)
				return
			}
			yield(llm.StreamEvent{}, &llm.Error{
				Provider: p.name,
				Kind:     llm.ErrStreamTrunc,
				Message:  "Google stream ended without a finishReason; the response is incomplete.",
			})
			return
		}

		finalMsg := llm.Message{Role: llm.RoleAssistant, Parts: parts.build()}
		finalUsage := usage
		yield(llm.StreamEvent{
			Type:       llm.EventDone,
			Usage:      &finalUsage,
			StopReason: mapFinishReason(finishReason, hasToolCall, promptBlocked),
			Message:    &finalMsg,
		}, nil)
	}
}

func convertResponsePart(part *genai.Part, callSeq *int) (*llm.Part, bool) {
	if part.FunctionCall != nil && part.FunctionCall.Name != "" {
		cp := buildToolCallPart(part, callSeq)
		return &cp, true
	}
	if part.Thought && (part.Text != "" || len(part.ThoughtSignature) > 0) {
		return &llm.Part{
			Kind:      llm.PartThinking,
			Text:      part.Text,
			Signature: encodeSignature(part.ThoughtSignature),
		}, false
	}
	if part.Text != "" || len(part.ThoughtSignature) > 0 {
		return &llm.Part{
			Kind:      llm.PartText,
			Text:      part.Text,
			Signature: encodeSignature(part.ThoughtSignature),
		}, false
	}
	return nil, false
}

func buildToolCallPart(part *genai.Part, callSeq *int) llm.Part {
	fc := part.FunctionCall
	id := fc.ID
	if id == "" {
		*callSeq++
		id = fmt.Sprintf("gemini_call_%d", *callSeq)
	}
	var argsAny any = fc.Args
	if fc.Args == nil {
		argsAny = map[string]any{}
	}
	argsBytes, _ := adapterutil.MarshalJSONNoEscape(argsAny)
	return llm.Part{
		Kind:       llm.PartToolCall,
		ToolCallID: id,
		ToolName:   fc.Name,
		ToolArgs:   argsBytes,
		Signature:  encodeSignature(part.ThoughtSignature),
	}
}

func extractUsage(m *genai.GenerateContentResponseUsageMetadata) llm.Usage {
	if m == nil {
		return llm.Usage{}
	}
	var cached *int64
	var cachedVal int64
	if m.CachedContentTokenCount > 0 {
		v := int64(m.CachedContentTokenCount)
		cached = &v
		cachedVal = v
	}
	cand := int64(m.CandidatesTokenCount)
	thoughts := int64(m.ThoughtsTokenCount)
	return llm.Usage{
		InputTokens:     adapterutil.UncachedInput(int64(m.PromptTokenCount), cachedVal),
		OutputTokens:    cand + thoughts,
		CachedTokens:    cached,
		ReasoningTokens: thoughts,
	}
}

func mergeUsage(prev, next llm.Usage) llm.Usage {
	out := prev
	if next.InputTokens > 0 || next.CachedTokens != nil {
		out.InputTokens = next.InputTokens
	}
	if next.OutputTokens > 0 {
		out.OutputTokens = next.OutputTokens
	}
	if next.ReasoningTokens > 0 {
		out.ReasoningTokens = next.ReasoningTokens
	}
	if next.CachedTokens != nil {
		v := *next.CachedTokens
		out.CachedTokens = &v
	}
	return out
}

// streamPartBuilder coalesces adjacent unsigned text or thinking chunks in
// linear time while keeping signed parts and tool calls intact for replay.
type streamPartBuilder struct {
	parts     []llm.Part
	text      strings.Builder
	activeIdx int
	active    llm.PartKind
}

func (b *streamPartBuilder) flush() {
	if b.activeIdx < 0 {
		return
	}
	b.parts[b.activeIdx].Text = b.text.String()
	b.text.Reset()
	b.activeIdx = -1
}

func (b *streamPartBuilder) add(part *genai.Part, callSeq *int) (*llm.Part, bool) {
	converted, isCall := convertResponsePart(part, callSeq)
	if converted == nil {
		return nil, false
	}
	if !isCall && converted.Signature == "" && (converted.Kind == llm.PartText || converted.Kind == llm.PartThinking) {
		if b.activeIdx >= 0 && b.active == converted.Kind {
			b.text.WriteString(converted.Text)
			return converted, false
		}
		b.flush()
		b.parts = append(b.parts, llm.Part{Kind: converted.Kind})
		b.activeIdx = len(b.parts) - 1
		b.active = converted.Kind
		b.text.Reset()
		b.text.WriteString(converted.Text)
		return converted, false
	}
	b.flush()
	b.parts = append(b.parts, *converted)
	return converted, isCall
}

func (b *streamPartBuilder) build() []llm.Part {
	b.flush()
	return b.parts
}

func mapError(providerName string, err error, statusFallback int, retryAfter time.Duration) error {
	if err == nil {
		return nil
	}
	var apiErr genai.APIError
	if e, ok := errors.AsType[genai.APIError](err); ok {
		apiErr = e
	} else if ep, ok := errors.AsType[*genai.APIError](err); ok && ep != nil {
		apiErr = *ep
	} else {
		return err
	}

	status := apiErr.Code
	if status <= 0 {
		status = statusFallback
	}

	rawJSON, _ := json.Marshal(map[string]any{
		"error": map[string]any{
			"code":    status,
			"message": apiErr.Message,
			"status":  apiErr.Status,
		},
	})
	kind := llm.ClassifyHTTPStatus(status, string(rawJSON))
	if kind == llm.ErrUnknown && apiErr.Status == "RESOURCE_EXHAUSTED" {
		kind = llm.ErrRateLimit
	}
	msg := adapterutil.ClipErrorBody(apiErr.Message, 600)
	if msg == "" {
		msg = apiErr.Error()
	}
	return &llm.Error{
		Provider:   providerName,
		Kind:       kind,
		Status:     status,
		Message:    msg,
		RetryAfter: retryAfter,
		Err:        err,
	}
}

type httpErrorCapture struct {
	mu     sync.Mutex
	status int
	delay  time.Duration
}

func (c *httpErrorCapture) store(status int, d time.Duration) {
	if c == nil || (status <= 0 && d <= 0) {
		return
	}
	c.mu.Lock()
	if status > 0 {
		c.status = status
	}
	if d > 0 {
		c.delay = d
	}
	c.mu.Unlock()
}

func (c *httpErrorCapture) load() (int, time.Duration) {
	if c == nil {
		return 0, 0
	}
	c.mu.Lock()
	status, delay := c.status, c.delay
	c.mu.Unlock()
	return status, delay
}

type httpErrorCaptureKey struct{}

func withHTTPErrorCapture(ctx context.Context, capState *httpErrorCapture) context.Context {
	return context.WithValue(ctx, httpErrorCaptureKey{}, capState)
}

func parseGeminiBaseURL(raw string) (rootURL, apiVersion string, query url.Values) {
	u, err := url.Parse(raw)
	if err != nil {
		return raw, "v1beta", nil
	}
	query = u.Query()
	u.RawQuery = ""
	u.Fragment = ""

	trimmedPath := strings.TrimRight(u.Path, "/")
	lastSeg := trimmedPath
	prefix := ""
	if p, after, ok := strings.CutLast(trimmedPath, "/"); ok {
		prefix = p
		lastSeg = after
	}
	if versionSegmentRe.MatchString(lastSeg) {
		apiVersion = lastSeg
		u.Path = prefix
		if u.Path == "" {
			u.Path = "/"
		}
	} else {
		apiVersion = "v1beta"
	}
	return u.String(), apiVersion, query
}

func httpHeaderFromConfig(headers map[string]*string) http.Header {
	out := http.Header{}
	for k, v := range headers {
		if v != nil {
			out.Set(k, *v)
		}
	}
	return out
}

func cloneHTTPClient(base *http.Client, cfg Config, baseQuery url.Values) *http.Client {
	src := base
	if src == nil {
		src = http.DefaultClient
	}
	cp := *src
	baseTransport := cp.Transport
	if baseTransport == nil {
		baseTransport = http.DefaultTransport
	}
	cp.Transport = &geminiTransport{
		base:        baseTransport,
		noAuth:      cfg.NoAuth,
		bearerToken: cfg.BearerToken,
		apiKey:      cfg.APIKey,
		userAgent:   cfg.UserAgent,
		headers:     maps.Clone(cfg.Headers),
		baseQuery:   baseQuery,
	}
	return &cp
}

type geminiTransport struct {
	base        http.RoundTripper
	noAuth      bool
	bearerToken string
	apiKey      string
	userAgent   string
	headers     map[string]*string
	baseQuery   url.Values
}

func (t *geminiTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	cloned := req.Clone(req.Context())
	// Replace SDK telemetry headers unless caller explicitly configured them.
	cloned.Header.Del("x-goog-api-client")
	if t.userAgent != "" {
		cloned.Header.Set("User-Agent", t.userAgent)
	} else {
		cloned.Header.Del("User-Agent")
	}

	switch {
	case t.noAuth:
		cloned.Header.Del("x-goog-api-key")
		cloned.Header.Del("Authorization")
	case t.bearerToken != "":
		cloned.Header.Del("x-goog-api-key")
		cloned.Header.Set("Authorization", "Bearer "+t.bearerToken)
	case t.apiKey == "":
		cloned.Header.Del("x-goog-api-key")
	}

	for k, v := range t.headers {
		if v == nil {
			cloned.Header.Del(k)
		} else {
			cloned.Header.Set(k, *v)
		}
	}

	if len(t.baseQuery) > 0 {
		q := cloned.URL.Query()
		for k, vals := range t.baseQuery {
			if !q.Has(k) {
				for _, val := range vals {
					q.Add(k, val)
				}
			}
		}
		cloned.URL.RawQuery = q.Encode()
	}

	resp, err := t.base.RoundTrip(cloned)
	if err != nil || resp == nil {
		return resp, err
	}
	if resp.StatusCode >= 400 {
		if capState, ok := req.Context().Value(httpErrorCaptureKey{}).(*httpErrorCapture); ok {
			capState.store(resp.StatusCode, adapterutil.ParseRetryAfter(resp.Header, time.Now()))
		}
	}
	return resp, nil
}
