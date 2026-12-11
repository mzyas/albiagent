package provider

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/fsutil"
	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/pkg/llm"
	llmgemini "github.com/mzyas/albiagent/runtime/pkg/llm/gemini"
	"google.golang.org/genai"
)

// Gemini caches nothing you did not ask for, beyond what it does by itself ("implicit" caching, which needs
// nothing from us). The explicit kind is a `cachedContents` resource: you upload a prefix of the request, get a
// name back, and send that name with the rest of the request. The resource is immutable and bills for storage
// while it lives, so what follows is built around two facts.
//
//   - A conversation only ever grows at the end, so a cache is named by a hash of everything in it (the model,
//     the system instruction, the tools and the turns). Any later request that starts with the same turns finds
//     it again, whichever session sent it, and sends only the turns after it.
//   - A new cache re-uploads the whole prefix, so it is only worth making when what the old one misses has grown
//     to half its size (see googleCacheWorthGrowing). That keeps the uploads to a fixed fraction of what the
//     caches serve, and at least two thirds of every prompt comes from a cache.
//
// Caches are never deleted. They expire after googleCacheTTL, and every use that finds one past half of it asks
// for another googleCacheTTL, so a conversation in progress keeps a single cache alive and an abandoned one
// stops costing within minutes.
//
// Everything here is best effort. A cache that cannot be made or used (the prompt is under the model's minimum,
// the endpoint has no such resource, it expired early) costs one failed call and the request goes out as it
// would have without any of this; holdOff then keeps the next requests from trying again until the prompt has
// doubled.

const (
	googleCacheTTL = 5 * time.Minute

	// googleCacheMinTokens is the estimated size below which no cache is attempted. The models' minimums are
	// between one and four thousand tokens; this is the highest, so a prompt under it is never worth the call.
	googleCacheMinTokens = 4096

	// googleImageTokens is what an image counts for when sizing a prompt: the model bills a small fixed amount
	// per image, whereas its base64 is far longer than that.
	googleImageTokens = 1000

	googleCacheMaxEntries = 64
	googleCacheCallLimit  = 30 * time.Second

	// googleCacheExpiryMargin keeps a request from being sent with a cache that expires on the way.
	googleCacheExpiryMargin = 10 * time.Second
)

// googleCacheName / vertexCacheName are what the APIs name a cache: the name goes into later URLs, so anything else is refused.
var (
	googleCacheName = regexp.MustCompile(`^cachedContents/[A-Za-z0-9_-]+$`)
	vertexCacheName = regexp.MustCompile(`^projects/[A-Za-z0-9][A-Za-z0-9._:-]*/locations/[A-Za-z0-9][A-Za-z0-9_-]*/cachedContents/[A-Za-z0-9_-]+$`)
)

func isValidGoogleCacheName(name string, isVertex bool) bool {
	if strings.Contains(name, "..") {
		return false
	}
	if isVertex {
		return vertexCacheName.MatchString(name)
	}
	return googleCacheName.MatchString(name)
}

type googleCacheEntry struct {
	name    string
	expires time.Time
}

// googleCacheIndex remembers the caches this provider made, by the hash of the prefix each holds. A provider is
// shared by every session that uses it, so the index is too.
type googleCacheIndex struct {
	mu      sync.Mutex
	entries map[string]googleCacheEntry
	// retryAt holds, per request shape (model, system instruction and tools), how big the prompt must be before
	// another cache is attempted after one failed.
	retryAt map[string]int
	now     func() time.Time
}

func newGoogleCacheIndex() *googleCacheIndex {
	return &googleCacheIndex{
		entries: make(map[string]googleCacheEntry),
		retryAt: make(map[string]int),
		now:     time.Now,
	}
}

// find returns the cache for key unless it is gone or about to be.
func (c *googleCacheIndex) find(key string) (googleCacheEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if ok && !c.now().Add(googleCacheExpiryMargin).Before(e.expires) {
		delete(c.entries, key)
		return googleCacheEntry{}, false
	}
	return e, ok
}

func (c *googleCacheIndex) store(key string, e googleCacheEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	for k, old := range c.entries {
		if !now.Before(old.expires) {
			delete(c.entries, k)
		}
	}
	for len(c.entries) >= googleCacheMaxEntries {
		oldest, first := "", true
		for k, old := range c.entries {
			if first || old.expires.Before(c.entries[oldest].expires) {
				oldest, first = k, false
			}
		}
		delete(c.entries, oldest)
	}
	c.entries[key] = e
}

// extend records that key's cache was asked to live another googleCacheTTL.
func (c *googleCacheIndex) extend(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.entries[key]; ok {
		e.expires = c.now().Add(googleCacheTTL)
		c.entries[key] = e
	}
}

func (c *googleCacheIndex) forget(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, key)
}

// holdOff keeps shape from trying another cache until its prompt is twice tokens.
func (c *googleCacheIndex) holdOff(shape string, tokens int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.retryAt) >= 4*googleCacheMaxEntries {
		clear(c.retryAt)
	}
	c.retryAt[shape] = 2 * tokens
}

func (c *googleCacheIndex) mayTry(shape string, tokens int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return tokens >= c.retryAt[shape]
}

func (c *googleCacheIndex) clearHoldOff(shape string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.retryAt, shape)
}

// googleStatusError is an answer other than success from the API.
type googleStatusError struct {
	status   int
	detail   string
	overflow bool
}

func newGoogleStatusError(status int, body string) *googleStatusError {
	detail := body
	if runes := []rune(detail); len(runes) > 600 {
		detail = string(runes[:600])
	}
	return &googleStatusError{status: status, detail: detail, overflow: isContextOverflow(status, body)}
}

// Is reports whether the API turned the request down for not fitting the model's context window.
func (e *googleStatusError) Is(target error) bool {
	return e.overflow && target == types.ErrContextOverflow
}

func (e *googleStatusError) Error() string {
	if e.detail != "" {
		return fmt.Sprintf("Google API error (%d): %s", e.status, e.detail)
	}
	return fmt.Sprintf("Google API error (%d).", e.status)
}

// googleCacheRejected reports whether err says the cache a request named cannot be used (it expired early, was
// deleted, or does not fit the model), as opposed to anything else being wrong with the request.
func googleCacheRejected(err error) bool {
	if se, ok := errors.AsType[*googleStatusError](err); ok {
		switch se.status {
		case http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound:
			lower := strings.ToLower(se.detail)
			return strings.Contains(lower, "cache") || strings.Contains(lower, "caching")
		}
		return false
	}
	if llmErr, ok := errors.AsType[*llm.Error](err); ok {
		switch llmErr.Status {
		case http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound:
			lower := strings.ToLower(llmErr.Message)
			return strings.Contains(lower, "cache") || strings.Contains(lower, "caching")
		}
	}
	return false
}

// googleCacheUse says which cache a request was rewritten to use, so it can be dropped if the API refuses it.
type googleCacheUse struct {
	key   string // the cached prefix, as the index knows it
	shape string
	size  int // estimated tokens in the cached prefix
}

// googlePrefixes is a request cut at every turn: what each prefix of its contents is called and how big it is.
type googlePrefixes struct {
	shape string
	// keys[i] and sizes[i] describe the system instruction, the tools and contents[:i+1].
	keys  []string
	sizes []int
}

type geminiCacheTurn struct {
	msgs    []llm.Message
	content *genai.Content
}

// groupLLMMessagesForGemini pairs neutral messages into the exact turn list that
// llmgemini.BuildContents produces so cache prefix boundaries align 1-to-1 with
// tail messages sent over the wire.
func groupLLMMessagesForGemini(messages []llm.Message) []geminiCacheTurn {
	var turns []geminiCacheTurn
	var pendingUser []llm.Message

	flushUser := func() {
		if len(pendingUser) == 0 {
			return
		}
		if built := llmgemini.BuildContents(pendingUser); len(built) > 0 {
			turns = append(turns, geminiCacheTurn{msgs: pendingUser, content: built[0]})
		}
		pendingUser = nil
	}

	for _, m := range messages {
		if m.Role == llm.RoleAssistant {
			flushUser()
			if built := llmgemini.BuildContents([]llm.Message{m}); len(built) > 0 {
				turns = append(turns, geminiCacheTurn{msgs: []llm.Message{m}, content: built[0]})
			}
			continue
		}
		if len(llmgemini.BuildContents([]llm.Message{m})) > 0 {
			pendingUser = append(pendingUser, m)
		}
	}
	flushUser()
	return turns
}

func buildGoogleSystemPayload(system string) map[string]any {
	if system == "" {
		return nil
	}
	return map[string]any{
		"parts": []map[string]any{{"text": system}},
	}
}

func buildGoogleToolsPayload(tools []llm.ToolDef) []map[string]any {
	if len(tools) == 0 {
		return nil
	}
	decls := make([]map[string]any, len(tools))
	for i, t := range tools {
		var schema any
		if len(t.Parameters) > 0 {
			_ = json.Unmarshal(t.Parameters, &schema)
		}
		decl := map[string]any{
			"name":        t.Name,
			"description": t.Description,
		}
		if schema != nil {
			decl["parametersJsonSchema"] = schema
		}
		decls[i] = decl
	}
	return []map[string]any{{"functionDeclarations": decls}}
}

// newGooglePrefixes describes every prefix of turns that leaves its last turn out. It reports false when the
// request cannot be hashed, which is as good as not being cacheable.
func newGooglePrefixes(model string, sysPayload, toolsPayload any, turns []geminiCacheTurn) (googlePrefixes, bool) {
	system, err := fsutil.MarshalJSONNoEscape(sysPayload)
	if err != nil {
		return googlePrefixes{}, false
	}
	tools, err := fsutil.MarshalJSONNoEscape(toolsPayload)
	if err != nil {
		return googlePrefixes{}, false
	}
	h := sha256.New()
	for _, part := range [][]byte{[]byte(cleanGoogleModelID(model)), system, tools} {
		h.Write(part)
		h.Write([]byte{0})
	}
	chain := h.Sum(nil)
	out := googlePrefixes{shape: string(chain)}
	size := (len(system) + len(tools)) / 4
	for _, t := range turns[:len(turns)-1] {
		enc, err := fsutil.MarshalJSONNoEscape(t.content)
		if err != nil {
			return googlePrefixes{}, false
		}
		h.Reset()
		h.Write(chain)
		h.Write(enc)
		chain = h.Sum(nil)
		size += estimateGoogleTokens(t.content, enc)
		out.keys = append(out.keys, string(chain))
		out.sizes = append(out.sizes, size)
	}
	return out, true
}

// estimateGoogleTokens guesses the tokens in one turn from its JSON: about four bytes to a token, except for
// images, which cost a fixed amount whatever their base64 weighs.
func estimateGoogleTokens(c *genai.Content, encoded []byte) int {
	n := len(encoded) / 4
	if c != nil {
		for _, part := range c.Parts {
			if part != nil && part.InlineData != nil && len(part.InlineData.Data) > 0 {
				b64Len := ((len(part.InlineData.Data) + 2) / 3) * 4
				n += googleImageTokens - b64Len/4
			}
		}
	}
	return max(n, 1)
}

// googleCacheWorthGrowing reports whether a prompt of size tokens should get a cache of its own, given that
// the longest cache it can use covers held tokens (none: 0). The first cache is made as soon as the prompt
// is big enough; after that the missed tail must be half the cached prefix, and no smaller than the least a
// cache can be.
func googleCacheWorthGrowing(size, held int) bool {
	if size < googleCacheMinTokens {
		return false
	}
	return held == 0 || size-held >= max(googleCacheMinTokens, held/2)
}

// useExplicitCache rewrites a request to name a cache holding the start of it, making or extending the cache
// first when that is worth it. It returns empty cacheName and the original messages when no cache applies.
func (p *GoogleProvider) useExplicitCache(ctx context.Context, model string, ov *GoogleModelOverride, system string, tools []llm.ToolDef, messages []llm.Message) (string, []llm.Message, googleCacheUse) {
	turns := groupLLMMessagesForGemini(messages)
	if len(turns) < 2 {
		return "", messages, googleCacheUse{}
	}
	sysPayload := buildGoogleSystemPayload(system)
	toolsPayload := buildGoogleToolsPayload(tools)
	pre, ok := newGooglePrefixes(model, sysPayload, toolsPayload, turns)
	if !ok {
		return "", messages, googleCacheUse{}
	}
	last := len(turns) - 1 // the final turn is never cached: it is what this request is about

	var held int
	var entry googleCacheEntry
	for k := last; k >= 1; k-- {
		if e, ok := p.cache.find(pre.keys[k-1]); ok {
			held, entry = k, e
			break
		}
	}
	if held > 0 && entry.expires.Sub(p.cache.now()) <= googleCacheTTL/2 {
		if err := p.renewGoogleCache(ctx, ov, entry.name); err != nil {
			p.cache.forget(pre.keys[held-1])
			held = 0
		} else {
			p.cache.extend(pre.keys[held-1])
		}
	}

	heldSize := 0
	if held > 0 {
		heldSize = pre.sizes[held-1]
	}
	size := pre.sizes[last-1]
	if googleCacheWorthGrowing(size, heldSize) && p.cache.mayTry(pre.shape, size) {
		prefixContents := make([]*genai.Content, last)
		for i := range last {
			prefixContents[i] = turns[i].content
		}
		created, err := p.createGoogleCache(ctx, model, ov, sysPayload, toolsPayload, prefixContents)
		switch {
		case err == nil:
			p.cache.store(pre.keys[last-1], created)
			p.cache.clearHoldOff(pre.shape)
			held, entry = last, created
		case ctx.Err() == nil:
			p.cache.holdOff(pre.shape, size)
		}
	}
	if held == 0 {
		return "", messages, googleCacheUse{}
	}

	var tail []llm.Message
	for _, t := range turns[held:] {
		tail = append(tail, t.msgs...)
	}
	return entry.name, tail, googleCacheUse{key: pre.keys[held-1], shape: pre.shape, size: pre.sizes[held-1]}
}

// dropGoogleCache is for a cache the API refused: it is forgotten, and no new one is attempted until the prompt
// has grown, so a cache that keeps failing does not cost a failed call on every turn.
func (p *GoogleProvider) dropGoogleCache(use googleCacheUse) {
	p.cache.forget(use.key)
	p.cache.holdOff(use.shape, use.size)
}

func googleCacheTTLField() string {
	return fmt.Sprintf("%ds", int(googleCacheTTL/time.Second))
}

func (p *GoogleProvider) createGoogleCache(ctx context.Context, model string, ov *GoogleModelOverride, sysPayload, toolsPayload any, prefix []*genai.Content) (googleCacheEntry, error) {
	ep, err := parseGoogleBaseURL(p.baseURL)
	if err != nil {
		return googleCacheEntry{}, err
	}
	payload := map[string]any{
		"model":    ep.cacheModelName(model),
		"contents": prefix,
		"ttl":      googleCacheTTLField(),
	}
	if sysPayload != nil {
		payload["systemInstruction"] = sysPayload
	}
	if toolsPayload != nil {
		payload["tools"] = toolsPayload
	}
	var out struct {
		Name string `json:"name"`
	}
	if err := p.googleCacheCall(ctx, http.MethodPost, ep.createCacheURL(), payload, ov, &out); err != nil {
		return googleCacheEntry{}, err
	}
	if !isValidGoogleCacheName(out.Name, ep.isVertex) {
		return googleCacheEntry{}, fmt.Errorf("Google API named a cache %q", out.Name)
	}
	return googleCacheEntry{name: out.Name, expires: p.cache.now().Add(googleCacheTTL)}, nil
}

// renewGoogleCache asks for the cache to live another googleCacheTTL.
func (p *GoogleProvider) renewGoogleCache(ctx context.Context, ov *GoogleModelOverride, name string) error {
	ep, err := parseGoogleBaseURL(p.baseURL)
	if err != nil {
		return err
	}
	return p.googleCacheCall(ctx, http.MethodPatch, ep.renewCacheURL(name), map[string]any{"ttl": googleCacheTTLField()}, ov, nil)
}

// googleCacheCall sends one request about a cache. Its failures are never shown to the user: the caller falls
// back to a request without the cache.
func (p *GoogleProvider) googleCacheCall(ctx context.Context, method, endpoint string, payload any, ov *GoogleModelOverride, out any) error {
	ctx, cancel := context.WithTimeout(ctx, googleCacheCallLimit)
	defer cancel()
	body, err := fsutil.MarshalJSONNoEscape(payload)
	if err != nil {
		return err
	}
	req, err := p.newRequest(ctx, method, endpoint, body, ov, "")
	if err != nil {
		return err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return newGoogleStatusError(resp.StatusCode, readErrorBody(resp.Body))
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}
