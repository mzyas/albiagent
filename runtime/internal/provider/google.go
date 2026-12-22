package provider

import (
	"bytes"
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/internal/vault"
	"github.com/mzyas/albiagent/runtime/pkg/llm"
	llmgemini "github.com/mzyas/albiagent/runtime/pkg/llm/gemini"
)

const googleMaxToolID = 64

// GoogleCompat configures Google Generative AI (`streamGenerateContent`) wire behavior.
type GoogleCompat struct {
	SchemaField     string // retained for persisted config schema compatibility; Official SDK always sends standard JSON Schema
	IncludeThoughts *bool
	ThinkingBudget  *int
	ThinkingLevel   string
	// ExplicitCaching keeps the start of the prompt in a `cachedContents` resource (see google_cache.go). Off
	// unless true: the models already cache on their own for free, and the resource is billed for storage.
	ExplicitCaching *bool
}

// GoogleModelOverride configures per-model overrides for GoogleProvider.
type GoogleModelOverride struct {
	MaxTokens *int
	Headers   types.ProviderHeaders
	Compat    GoogleCompat
}

// GoogleOptions configures GoogleProvider.
type GoogleOptions struct {
	ID             string
	APIKey         string
	Auth           types.ProviderAuthMode
	BaseURL        string
	Model          string
	Headers        types.ProviderHeaders
	Compat         GoogleCompat
	ThinkingEffort string
	ModelOverrides map[string]GoogleModelOverride
	HTTPClient     *http.Client
	Retry          *llm.RetryConfig
	// AllowPlaintextCredentials lets the credentials go over plain http:// to another machine (see
	// plaintextCredentialGuard).
	AllowPlaintextCredentials bool
}

// GoogleProvider implements the google-generative-ai protocol via pkg/llm/gemini.
type GoogleProvider struct {
	id             string
	defaultModel   string
	baseURL        string
	apiKey         string
	auth           types.ProviderAuthMode
	headers        types.ProviderHeaders
	compat         GoogleCompat
	thinkingEffort string
	modelOverrides map[string]GoogleModelOverride
	client         *http.Client
	cache          *googleCacheIndex
	llmProv        llm.Provider
}

// NewGoogleProvider constructs a GoogleProvider.
func NewGoogleProvider(opts GoogleOptions) *GoogleProvider {
	id := opts.ID
	if id == "" {
		id = "google"
	}
	model := opts.Model
	if model == "" {
		model = types.GoogleDefaultModel
	}
	baseURL := opts.BaseURL
	if baseURL == "" {
		baseURL = types.GoogleDefaultBaseURL
	}
	auth := opts.Auth
	if auth == "" {
		auth = types.AuthModeAPIKey
	}

	baseHeaders := types.CloneHeaders(opts.Headers)
	httpClient := httpClientOrDefault(opts.HTTPClient)
	cfg := llmgemini.Config{
		Name:       id,
		BaseURL:    baseURL,
		HTTPClient: bridgeHTTPClient(httpClient, id, opts.AllowPlaintextCredentials),
	}
	switch auth {
	case types.AuthModeNone:
		cfg.NoAuth = true
	case types.AuthModeBearer:
		cfg.BearerToken = opts.APIKey
	default:
		cfg.APIKey = opts.APIKey
	}
	var prov llm.Provider = llmgemini.New(cfg)
	if opts.Retry != nil {
		prov = llm.WithRetry(prov, *opts.Retry)
	}

	return &GoogleProvider{
		id:             id,
		defaultModel:   model,
		baseURL:        baseURL,
		apiKey:         opts.APIKey,
		auth:           auth,
		headers:        baseHeaders,
		compat:         opts.Compat,
		thinkingEffort: opts.ThinkingEffort,
		modelOverrides: opts.ModelOverrides,
		client:         guardPlaintextCredentials(httpClient, id, opts.AllowPlaintextCredentials), // for the cache calls
		cache:          newGoogleCacheIndex(),
		llmProv:        prov,
	}
}

func (p *GoogleProvider) ID() string           { return p.id }
func (p *GoogleProvider) DefaultModel() string { return p.defaultModel }

func (p *GoogleProvider) effectiveCompat(model string) (GoogleCompat, *GoogleModelOverride) {
	var ov *GoogleModelOverride
	compat := p.compat
	applyGoogleThinkingEffortForModel(&compat, p.thinkingEffort, model)
	if p.modelOverrides != nil {
		if m, ok := p.modelOverrides[model]; ok {
			ov = &m
			if m.Compat.SchemaField != "" {
				compat.SchemaField = m.Compat.SchemaField
			}
			if m.Compat.IncludeThoughts != nil {
				compat.IncludeThoughts = m.Compat.IncludeThoughts
			}
			if m.Compat.ThinkingBudget != nil {
				compat.ThinkingBudget = m.Compat.ThinkingBudget
			}
			if m.Compat.ThinkingLevel != "" {
				compat.ThinkingLevel = m.Compat.ThinkingLevel
			}
			if m.Compat.ExplicitCaching != nil {
				compat.ExplicitCaching = m.Compat.ExplicitCaching
			}
		}
	}
	return compat, ov
}

func buildGoogleThinkingConfig(compat GoogleCompat) map[string]any {
	tc := make(map[string]any)
	if compat.IncludeThoughts != nil && *compat.IncludeThoughts {
		tc["includeThoughts"] = true
	}
	if compat.ThinkingBudget != nil {
		tc["thinkingBudget"] = *compat.ThinkingBudget
	}
	if compat.ThinkingLevel != "" {
		tc["thinkingLevel"] = strings.ToUpper(compat.ThinkingLevel)
	}
	return tc
}

func (p *GoogleProvider) RunTurn(ctx context.Context, req types.TurnRequest, onEvent func(types.StreamEvent)) (types.TurnResult, error) {
	compat, ov := p.effectiveCompat(req.Model)
	maxTokens := req.MaxTokens
	if maxTokens == nil && ov != nil {
		maxTokens = ov.MaxTokens
	}
	endpoint, err := BuildGoogleStreamURL(p.baseURL, req.Model)
	if err != nil {
		return types.TurnResult{}, err
	}

	var ovHeaders types.ProviderHeaders
	if ov != nil {
		ovHeaders = ov.Headers
	}
	merged := mergeHeaders(p.headers, ovHeaders)
	callCtx := withBridgeCallOverride(ctx, endpoint, merged)

	target := HistoryTarget{
		Provider: p.id,
		Model:    req.Model,
		API:      string(types.WireAPIGoogleGenerativeAI),
	}
	messages := typesMessagesToLLM(req.Messages, target, googleMaxToolID)
	tools := toolSpecsToLLM(req.Tools)
	thinkingCfg := buildGoogleThinkingConfig(compat)
	needsPlaceholder := geminiNeedsThoughtSignatures(req.Model)

	runOnce := func(cachedName string, msgs []llm.Message) (types.TurnResult, error) {
		extra := make(map[string]any)
		if needsPlaceholder {
			extra["placeholder_thought_signatures"] = true
		}
		if len(thinkingCfg) > 0 {
			extra["thinking_config"] = thinkingCfg
		}
		llmReq := &llm.Request{
			Model:    req.Model,
			Messages: msgs,
			Extra:    extra,
		}
		if maxTokens != nil {
			llmReq.MaxTokens = *maxTokens
		}
		if cachedName != "" {
			extra["cached_content"] = cachedName
		} else {
			llmReq.System = req.System
			llmReq.Tools = tools
		}
		return runLLMTurn(callCtx, p.llmProv, llmReq, turnBridgeMeta{
			ProviderID:     p.id,
			Model:          req.Model,
			WireAPI:        types.WireAPIGoogleGenerativeAI,
			APILabel:       "Google API error",
			PreserveNative: true,
		}, onEvent)
	}

	if compat.ExplicitCaching != nil && *compat.ExplicitCaching {
		cachedName, tailMsgs, use := p.useExplicitCache(ctx, req.Model, ov, req.System, tools, messages)
		if cachedName != "" {
			res, err := runOnce(cachedName, tailMsgs)
			if err != nil && use.key != "" && googleCacheRejected(err) {
				// The cache is gone or does not fit: ask again with the whole prompt, and stop using it.
				p.dropGoogleCache(use)
				return runOnce("", messages)
			}
			return res, err
		}
	}
	return runOnce("", messages)
}

// newRequest builds a request to the API with the provider's authentication and headers. accept, when set, is
// sent before the configured headers so those can still override it.
func (p *GoogleProvider) newRequest(ctx context.Context, method, endpoint string, body []byte, ov *GoogleModelOverride, accept string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("content-type", "application/json")
	if accept != "" {
		req.Header.Set("accept", accept)
	}
	switch p.auth {
	case types.AuthModeNone:
		// No auth header
	case types.AuthModeBearer:
		if p.apiKey != "" {
			req.Header.Set("authorization", "Bearer "+p.apiKey)
		}
	default:
		if p.apiKey != "" {
			req.Header.Set("x-goog-api-key", p.apiKey)
		}
	}
	var ovHeaders types.ProviderHeaders
	if ov != nil {
		ovHeaders = ov.Headers
	}
	applyHeaders(req.Header, p.headers, ovHeaders)
	return req, nil
}

var (
	vertexBasePathRe       = regexp.MustCompile(`^(.*)/projects/([A-Za-z0-9][A-Za-z0-9._:-]*)/locations/([A-Za-z0-9][A-Za-z0-9_-]*)(?:/publishers/([A-Za-z0-9][A-Za-z0-9_-]*))?$`)
	googleVersionSegmentRe = regexp.MustCompile(`^v\d+(?:alpha\d*|beta\d*)?$`)
	googlePublisherPathRe  = regexp.MustCompile(`/publishers/[A-Za-z0-9][A-Za-z0-9_-]*$`)
)

// normalizeGoogleAPIBasePath appends "/v1beta" to a non-Vertex Gemini base path when no version
// segment (e.g. "v1", "v1beta", "v1alpha") or publisher path (e.g. Vertex Express Mode
// "/v1/publishers/google") is present, matching GOOGLE_GEMINI_BASE_URL and Google GenAI SDKs.
func normalizeGoogleAPIBasePath(basePath string) (string, bool) {
	trimmed := strings.TrimRight(basePath, "/")
	if googlePublisherPathRe.MatchString(trimmed) {
		return trimmed, false
	}
	lastSeg := trimmed
	if _, after, ok := strings.CutLast(trimmed, "/"); ok {
		lastSeg = after
	}
	if googleVersionSegmentRe.MatchString(lastSeg) {
		return trimmed, false
	}
	return trimmed + "/v1beta", true
}

type vertexEndpoint struct {
	apiRoot   string // path prefix before "/projects/..." (e.g. "/v1", "/v1beta1"), trimmed of trailing "/"
	project   string
	location  string
	publisher string // defaults to "google" when omitted in baseURL
}

func (v vertexEndpoint) parent() string        { return "projects/" + v.project + "/locations/" + v.location }
func (v vertexEndpoint) publisherPath() string { return v.parent() + "/publishers/" + v.publisher }

func parseVertexBasePath(basePath string) (vertexEndpoint, bool) {
	trimmed := strings.TrimRight(basePath, "/")
	m := vertexBasePathRe.FindStringSubmatch(trimmed)
	if m == nil || strings.Contains(m[2], "..") {
		return vertexEndpoint{}, false
	}
	pub := m[4]
	if pub == "" {
		pub = "google"
	}
	return vertexEndpoint{
		apiRoot:   strings.TrimRight(m[1], "/"),
		project:   m[2],
		location:  m[3],
		publisher: pub,
	}, true
}

func cleanGoogleModelID(model string) string {
	if _, after, ok := strings.CutLast(model, "/models/"); ok && after != "" {
		return after
	}
	return strings.TrimPrefix(model, "models/")
}

type googleEndpoint struct {
	base         *url.URL
	rawBasePath  string
	apiBase      string
	vertex       vertexEndpoint
	isVertex     bool
	defaultedVer bool
}

func parseGoogleBaseURL(baseURL string) (googleEndpoint, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return googleEndpoint{}, err
	}
	rawBasePath := strings.TrimRight(u.Path, "/")
	ep := googleEndpoint{
		base:        u,
		rawBasePath: rawBasePath,
	}
	if v, ok := parseVertexBasePath(rawBasePath); ok {
		ep.isVertex = true
		ep.vertex = v
		return ep, nil
	}
	ep.apiBase, ep.defaultedVer = normalizeGoogleAPIBasePath(rawBasePath)
	return ep, nil
}

func (e googleEndpoint) cloneURL(path string) *url.URL {
	u := *e.base
	u.Path = path
	u.RawPath = ""
	return &u
}

func (e googleEndpoint) streamURL(model string) string {
	cleanModel := cleanGoogleModelID(model)
	escapedModel := url.PathEscape(cleanModel)
	var pathPrefix string
	if e.isVertex {
		pathPrefix = e.vertex.apiRoot + "/" + e.vertex.publisherPath()
	} else {
		pathPrefix = e.apiBase
	}
	u := *e.base
	u.Path = pathPrefix + "/models/" + cleanModel + ":streamGenerateContent"
	u.RawPath = pathPrefix + "/models/" + escapedModel + ":streamGenerateContent"
	q := u.Query()
	q.Set("alt", "sse")
	u.RawQuery = q.Encode()
	return u.String()
}

func (e googleEndpoint) createCacheURL() string {
	if e.isVertex {
		return e.cloneURL(e.vertex.apiRoot + "/" + e.vertex.parent() + "/cachedContents").String()
	}
	return e.cloneURL(e.apiBase + "/cachedContents").String()
}

func (e googleEndpoint) cacheModelName(model string) string {
	cleanModel := cleanGoogleModelID(model)
	if e.isVertex {
		return e.vertex.publisherPath() + "/models/" + cleanModel
	}
	return "models/" + cleanModel
}

func (e googleEndpoint) renewCacheURL(name string) string {
	if e.isVertex {
		u := e.cloneURL(e.vertex.apiRoot + "/" + name)
		q := u.Query()
		q.Set("updateMask", "ttl")
		u.RawQuery = q.Encode()
		return u.String()
	}
	return e.cloneURL(e.apiBase + "/" + name).String()
}

func (e googleEndpoint) hasModelsFallback() bool {
	return e.isVertex || e.defaultedVer
}

func (e googleEndpoint) modelsURL(cursor string, fallback bool) string {
	var path string
	switch {
	case e.isVertex && fallback:
		path = e.vertex.apiRoot + "/models"
	case e.isVertex:
		path = e.vertex.apiRoot + "/" + e.vertex.publisherPath() + "/models"
	case fallback:
		path = e.rawBasePath + "/models"
	default:
		path = e.apiBase + "/models"
	}
	u := e.cloneURL(path)
	q := u.Query()
	q.Set("pageSize", "1000")
	if cursor != "" {
		q.Set("pageToken", cursor)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// BuildGoogleStreamURL constructs the Gemini SSE streaming endpoint URL while preserving query params.
func BuildGoogleStreamURL(baseURL, model string) (string, error) {
	ep, err := parseGoogleBaseURL(baseURL)
	if err != nil {
		return "", err
	}
	return ep.streamURL(model), nil
}

func googleCompatFromVault(c vault.ProviderCompat) GoogleCompat {
	return GoogleCompat{
		SchemaField:     c.SchemaField,
		IncludeThoughts: c.IncludeThoughts,
		ThinkingBudget:  c.ThinkingBudget,
		ThinkingLevel:   c.ThinkingLevel,
		ExplicitCaching: c.ExplicitCaching,
	}
}
