package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/fsutil"
	"github.com/mzyas/albiagent/runtime/internal/types"
	"google.golang.org/genai"
)

type recordedGoogleCall struct {
	method string
	path   string
	query  string
	header http.Header
	body   map[string]any
}

type googleCacheFakeServer struct {
	t   *testing.T
	srv *httptest.Server

	mu            sync.Mutex
	calls         []recordedGoogleCall
	createSeq     int
	createHandler func(call recordedGoogleCall) (status int, body string)
	patchHandler  func(call recordedGoogleCall) (status int, body string)
	streamHandler func(call recordedGoogleCall) (status int, body string, events []string)
}

func newGoogleCacheFakeServer(t *testing.T) *googleCacheFakeServer {
	t.Helper()
	f := &googleCacheFakeServer{t: t}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
			http.Error(w, "read error", http.StatusInternalServerError)
			return
		}
		var body map[string]any
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Errorf("invalid JSON body on %s %s: %v", r.Method, r.URL.Path, err)
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
		}
		call := recordedGoogleCall{
			method: r.Method,
			path:   r.URL.Path,
			query:  r.URL.RawQuery,
			header: r.Header.Clone(),
			body:   body,
		}

		f.mu.Lock()
		f.calls = append(f.calls, call)
		createHandler := f.createHandler
		patchHandler := f.patchHandler
		streamHandler := f.streamHandler
		f.mu.Unlock()

		switch {
		case r.Method == http.MethodDelete:
			t.Errorf("unexpected DELETE request to %s", r.URL.Path)
			http.Error(w, "delete not allowed", http.StatusMethodNotAllowed)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/cachedContents"):
			if createHandler != nil {
				status, respBody := createHandler(call)
				w.Header().Set("content-type", "application/json")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, respBody)
				return
			}
			f.mu.Lock()
			f.createSeq++
			name := fmt.Sprintf("cachedContents/cache-%d", f.createSeq)
			if v, ok := parseVertexBasePath(strings.TrimSuffix(r.URL.Path, "/cachedContents")); ok {
				name = fmt.Sprintf("projects/123456789/locations/%s/cachedContents/cache-%d", v.location, f.createSeq)
			}
			f.mu.Unlock()
			w.Header().Set("content-type", "application/json")
			_, _ = fmt.Fprintf(w, `{"name":%q}`, name)
		case r.Method == http.MethodPatch && strings.Contains(r.URL.Path, "/cachedContents/"):
			if patchHandler != nil {
				status, respBody := patchHandler(call)
				w.Header().Set("content-type", "application/json")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, respBody)
				return
			}
			w.Header().Set("content-type", "application/json")
			_, _ = io.WriteString(w, `{}`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, ":streamGenerateContent"):
			if streamHandler != nil {
				status, errBody, events := streamHandler(call)
				if status != 0 && (status < 200 || status >= 300) {
					w.WriteHeader(status)
					_, _ = io.WriteString(w, errBody)
					return
				}
				writeGoogleSSE(w, events...)
				return
			}
			writeGoogleSSE(w, `{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`)
		default:
			t.Errorf("unexpected request %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
			http.Error(w, "unexpected", http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func writeGoogleSSE(w http.ResponseWriter, events ...string) {
	w.Header().Set("content-type", "text/event-stream")
	if len(events) == 0 {
		events = []string{`{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`}
	}
	for _, ev := range events {
		_, _ = io.WriteString(w, "data: "+ev+"\n\n")
	}
}

func (f *googleCacheFakeServer) takeCalls() []recordedGoogleCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.calls
	f.calls = nil
	return out
}

func googleCacheCallsOf(calls []recordedGoogleCall, suffix string, method string) []recordedGoogleCall {
	var out []recordedGoogleCall
	for _, c := range calls {
		if (method == "" || c.method == method) && strings.HasSuffix(c.path, suffix) {
			out = append(out, c)
		}
	}
	return out
}

func runGoogleCacheTurn(t *testing.T, p *GoogleProvider, req types.TurnRequest) {
	t.Helper()
	if _, err := p.RunTurn(context.Background(), req, func(types.StreamEvent) {}); err != nil {
		t.Fatalf("RunTurn failed: %v", err)
	}
}

func largeGoogleHistory(prefixSizeBytes int) []types.Message {
	return []types.Message{
		userText(strings.Repeat("x", prefixSizeBytes)),
		assistantText("noted"),
		userText("latest question"),
	}
}

func TestGoogleCacheOffAndFloorAndSingleTurn(t *testing.T) {
	srv := newGoogleCacheFakeServer(t)
	largeReq := types.TurnRequest{
		Model:    "gemini-2.5-pro",
		System:   "You are helpful.",
		Tools:    []types.ToolSpec{{Name: "read_file", Description: "Read a file", InputSchema: map[string]any{"type": "object"}}},
		Messages: largeGoogleHistory(20_000),
	}

	off := false
	on := true
	cases := []struct {
		name string
		opts GoogleOptions
	}{
		{
			name: "default nil leaves explicit caching off",
			opts: GoogleOptions{APIKey: "k", BaseURL: srv.srv.URL + "/v1beta"},
		},
		{
			name: "explicit false turns caching off",
			opts: GoogleOptions{APIKey: "k", BaseURL: srv.srv.URL + "/v1beta", Compat: GoogleCompat{ExplicitCaching: &off}},
		},
		{
			name: "per-model override turns caching off",
			opts: GoogleOptions{
				APIKey:  "k",
				BaseURL: srv.srv.URL + "/v1beta",
				Compat:  GoogleCompat{ExplicitCaching: &on},
				ModelOverrides: map[string]GoogleModelOverride{
					"gemini-2.5-pro": {Compat: GoogleCompat{ExplicitCaching: &off}},
				},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv.takeCalls()
			p := NewGoogleProvider(tc.opts)
			runGoogleCacheTurn(t, p, largeReq)
			calls := srv.takeCalls()
			if len(calls) != 1 || !strings.HasSuffix(calls[0].path, ":streamGenerateContent") {
				t.Fatalf("expected only streamGenerateContent, got %+v", calls)
			}
			body := calls[0].body
			if _, has := body["cachedContent"]; has {
				t.Fatalf("unexpected cachedContent in request: %v", body["cachedContent"])
			}
			if _, has := body["systemInstruction"]; !has {
				t.Fatal("expected full systemInstruction when caching is off")
			}
			if _, has := body["tools"]; !has {
				t.Fatal("expected full tools when caching is off")
			}
		})
	}

	t.Run("per-model override enables caching when provider default is off", func(t *testing.T) {
		srv.takeCalls()
		p := NewGoogleProvider(GoogleOptions{
			APIKey:  "k",
			BaseURL: srv.srv.URL + "/v1beta",
			ModelOverrides: map[string]GoogleModelOverride{
				"gemini-2.5-pro": {Compat: GoogleCompat{ExplicitCaching: &on}},
			},
		})
		runGoogleCacheTurn(t, p, largeReq)
		calls := srv.takeCalls()
		if len(googleCacheCallsOf(calls, "/cachedContents", http.MethodPost)) != 1 {
			t.Fatalf("expected per-model override to create cache, got %+v", calls)
		}
	})

	t.Run("single-turn prompt never creates a cache even when large", func(t *testing.T) {
		srv.takeCalls()
		p := NewGoogleProvider(GoogleOptions{
			APIKey:  "k",
			BaseURL: srv.srv.URL + "/v1beta",
			Compat:  GoogleCompat{ExplicitCaching: &on},
		})
		runGoogleCacheTurn(t, p, types.TurnRequest{
			Model:    "gemini-2.5-pro",
			System:   "sys",
			Messages: []types.Message{userText(strings.Repeat("y", 25_000))},
		})
		calls := srv.takeCalls()
		if len(calls) != 1 || !strings.HasSuffix(calls[0].path, ":streamGenerateContent") {
			t.Fatalf("single-turn prompt must not touch cachedContents, got %+v", calls)
		}
	})

	t.Run("multi-turn prompt below size floor does not create a cache", func(t *testing.T) {
		srv.takeCalls()
		p := NewGoogleProvider(GoogleOptions{
			APIKey:  "k",
			BaseURL: srv.srv.URL + "/v1beta",
			Compat:  GoogleCompat{ExplicitCaching: &on},
		})
		runGoogleCacheTurn(t, p, types.TurnRequest{
			Model:    "gemini-2.5-pro",
			System:   "sys",
			Messages: largeGoogleHistory(2_000),
		})
		calls := srv.takeCalls()
		if len(calls) != 1 || !strings.HasSuffix(calls[0].path, ":streamGenerateContent") {
			t.Fatalf("prompt below floor must not touch cachedContents, got %+v", calls)
		}
	})
}

func TestGoogleCacheCreateReuseRenewGrowAndExpiry(t *testing.T) {
	srv := newGoogleCacheFakeServer(t)
	on := true
	p := NewGoogleProvider(GoogleOptions{
		APIKey:  "secret-key",
		BaseURL: srv.srv.URL + "/v1beta?api=v1",
		Compat:  GoogleCompat{ExplicitCaching: &on},
	})
	now := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)
	p.cache.now = func() time.Time { return now }

	tools := []types.ToolSpec{{Name: "ls", Description: "List files", InputSchema: map[string]any{"type": "object"}}}
	baseMessages := largeGoogleHistory(20_000) // ~5000 tokens in prefix [0..1], tail [2]

	// 1. Create: first multi-turn request >= 4096 creates cache-1 and strips systemInstruction/tools.
	runGoogleCacheTurn(t, p, types.TurnRequest{
		Model:    "gemini-2.5-pro",
		System:   "You are helpful.",
		Tools:    tools,
		Messages: baseMessages,
	})
	calls := srv.takeCalls()
	if len(calls) != 2 {
		t.Fatalf("expected create + stream, got %d calls: %+v", len(calls), calls)
	}
	createCall, streamCall := calls[0], calls[1]
	if createCall.method != http.MethodPost || createCall.path != "/v1beta/cachedContents" || createCall.query != "api=v1" {
		t.Fatalf("unexpected create request: %s %s?%s", createCall.method, createCall.path, createCall.query)
	}
	if createCall.header.Get("x-goog-api-key") != "secret-key" {
		t.Fatalf("missing auth header on cache create: %v", createCall.header)
	}
	if createCall.body["model"] != "models/gemini-2.5-pro" || createCall.body["ttl"] != "300s" {
		t.Fatalf("unexpected create payload metadata: %v", createCall.body)
	}
	if _, has := createCall.body["systemInstruction"]; !has {
		t.Fatal("create payload must include systemInstruction")
	}
	if _, has := createCall.body["tools"]; !has {
		t.Fatal("create payload must include tools")
	}
	if createdContents, ok := createCall.body["contents"].([]any); !ok || len(createdContents) != 2 {
		t.Fatalf("expected 2 prefix turns in cachedContents, got %#v", createCall.body["contents"])
	}

	if streamCall.body["cachedContent"] != "cachedContents/cache-1" {
		t.Fatalf("stream request did not use created cache: %v", streamCall.body["cachedContent"])
	}
	for _, forbidden := range []string{"systemInstruction", "tools", "toolConfig"} {
		if _, has := streamCall.body[forbidden]; has {
			t.Fatalf("stream request with cachedContent must omit %s", forbidden)
		}
	}
	if sentContents, ok := streamCall.body["contents"].([]any); !ok || len(sentContents) != 1 {
		t.Fatalf("expected only uncached tail turn in stream request, got %#v", streamCall.body["contents"])
	}

	// 2. Reuse: appending a small turn stays below growth threshold and sends only turns after cached prefix.
	longerMessages := append(append([]types.Message{}, baseMessages...),
		assistantText("first answer"),
		userText("follow up"),
	)
	runGoogleCacheTurn(t, p, types.TurnRequest{
		Model:    "gemini-2.5-pro",
		System:   "You are helpful.",
		Tools:    tools,
		Messages: longerMessages,
	})
	calls = srv.takeCalls()
	if len(calls) != 1 || !strings.HasSuffix(calls[0].path, ":streamGenerateContent") {
		t.Fatalf("expected pure reuse without create/patch, got %+v", calls)
	}
	if calls[0].body["cachedContent"] != "cachedContents/cache-1" {
		t.Fatalf("expected reuse of cache-1, got %v", calls[0].body["cachedContent"])
	}
	if sentContents, ok := calls[0].body["contents"].([]any); !ok || len(sentContents) != 3 {
		t.Fatalf("expected 3 tail turns after cached prefix, got %#v", calls[0].body["contents"])
	}

	// Cross-session prefix match: another request sharing the same prefix reuses cache-1.
	branchMessages := []types.Message{baseMessages[0], baseMessages[1], userText("different session question")}
	runGoogleCacheTurn(t, p, types.TurnRequest{
		Model:    "gemini-2.5-pro",
		System:   "You are helpful.",
		Tools:    tools,
		Messages: branchMessages,
	})
	calls = srv.takeCalls()
	if len(calls) != 1 || calls[0].body["cachedContent"] != "cachedContents/cache-1" {
		t.Fatalf("expected cross-session reuse of cache-1, got %+v", calls)
	}

	// 3. Renew: advancing past half TTL (2.5m) triggers PATCH with ttl=300s.
	now = now.Add(googleCacheTTL/2 + time.Minute)
	runGoogleCacheTurn(t, p, types.TurnRequest{
		Model:    "gemini-2.5-pro",
		System:   "You are helpful.",
		Tools:    tools,
		Messages: longerMessages,
	})
	calls = srv.takeCalls()
	if len(calls) != 2 {
		t.Fatalf("expected PATCH + stream on renew, got %+v", calls)
	}
	patchCall := calls[0]
	if patchCall.method != http.MethodPatch || patchCall.path != "/v1beta/cachedContents/cache-1" || patchCall.query != "api=v1" {
		t.Fatalf("unexpected PATCH request: %s %s?%s", patchCall.method, patchCall.path, patchCall.query)
	}
	if patchCall.body["ttl"] != "300s" {
		t.Fatalf("unexpected PATCH ttl: %v", patchCall.body["ttl"])
	}
	if calls[1].body["cachedContent"] != "cachedContents/cache-1" {
		t.Fatalf("expected renewed cache-1 in stream, got %v", calls[1].body["cachedContent"])
	}

	// Advancing another 2m (past original 5m creation expiry, within renewed 5m TTL) does not PATCH or re-create.
	now = now.Add(2 * time.Minute)
	runGoogleCacheTurn(t, p, types.TurnRequest{
		Model:    "gemini-2.5-pro",
		System:   "You are helpful.",
		Tools:    tools,
		Messages: longerMessages,
	})
	calls = srv.takeCalls()
	if len(calls) != 1 || calls[0].body["cachedContent"] != "cachedContents/cache-1" {
		t.Fatalf("expected extended cache-1 without renew/create, got %+v", calls)
	}

	// 4. Grow: once uncached tail reaches max(googleCacheMinTokens, heldSize/2), creates cache-2.
	grownMessages := append(append([]types.Message{}, longerMessages...),
		assistantText("second answer"),
		userText(strings.Repeat("g", 20_000)),
		assistantText("third answer"),
		userText("latest after growth"),
	)
	runGoogleCacheTurn(t, p, types.TurnRequest{
		Model:    "gemini-2.5-pro",
		System:   "You are helpful.",
		Tools:    tools,
		Messages: grownMessages,
	})
	calls = srv.takeCalls()
	if len(calls) != 2 || calls[0].method != http.MethodPost || calls[0].path != "/v1beta/cachedContents" {
		t.Fatalf("expected growth POST /cachedContents + stream, got %+v", calls)
	}
	if calls[1].body["cachedContent"] != "cachedContents/cache-2" {
		t.Fatalf("expected grown cache-2, got %v", calls[1].body["cachedContent"])
	}
	if sentContents, ok := calls[1].body["contents"].([]any); !ok || len(sentContents) != 1 {
		t.Fatalf("expected only last turn after grown cache, got %#v", calls[1].body["contents"])
	}

	// 5. Expiry margin: within googleCacheExpiryMargin of expiry, find drops the entry and creates a fresh cache.
	now = now.Add(googleCacheTTL - googleCacheExpiryMargin/2)
	runGoogleCacheTurn(t, p, types.TurnRequest{
		Model:    "gemini-2.5-pro",
		System:   "You are helpful.",
		Tools:    tools,
		Messages: grownMessages,
	})
	calls = srv.takeCalls()
	if len(calls) != 2 || calls[0].method != http.MethodPost || calls[0].path != "/v1beta/cachedContents" {
		t.Fatalf("expected new cache after expiry margin eviction, got %+v", calls)
	}
	if calls[1].body["cachedContent"] != "cachedContents/cache-3" {
		t.Fatalf("expected cache-3 after eviction, got %v", calls[1].body["cachedContent"])
	}
}

func TestGoogleCacheFallbackAndHoldOff(t *testing.T) {
	on := true

	t.Run("create failure falls back to whole request and holds off until prompt doubles", func(t *testing.T) {
		srv := newGoogleCacheFakeServer(t)
		failCreate := true
		srv.createHandler = func(_ recordedGoogleCall) (int, string) {
			if failCreate {
				return http.StatusBadRequest, `{"error":{"message":"Explicit caching not supported for model"}}`
			}
			return http.StatusOK, `{"name":"cachedContents/recovered-1"}`
		}

		p := NewGoogleProvider(GoogleOptions{
			APIKey:  "k",
			BaseURL: srv.srv.URL + "/v1beta",
			Compat:  GoogleCompat{ExplicitCaching: &on},
		})
		tools := []types.ToolSpec{{Name: "ls", Description: "List", InputSchema: map[string]any{"type": "object"}}}

		// Turn 1 (~5k prefix tokens): create fails -> falls back to full request.
		msgs1 := largeGoogleHistory(20_000)
		runGoogleCacheTurn(t, p, types.TurnRequest{Model: "gemini-4-argon", System: "sys", Tools: tools, Messages: msgs1})
		calls := srv.takeCalls()
		if len(calls) != 2 || calls[0].path != "/v1beta/cachedContents" {
			t.Fatalf("expected failed create + fallback stream, got %+v", calls)
		}
		if _, has := calls[1].body["cachedContent"]; has {
			t.Fatal("fallback stream must not carry cachedContent")
		}
		if _, has := calls[1].body["systemInstruction"]; !has {
			t.Fatal("fallback stream must carry systemInstruction")
		}
		if _, has := calls[1].body["tools"]; !has {
			t.Fatal("fallback stream must carry tools")
		}

		// Turn 2 (~7k prefix tokens < 2*5k): holdOff skips create attempt entirely.
		msgs2 := append(append([]types.Message{}, msgs1...), assistantText("a1"), userText(strings.Repeat("b", 8_000)), assistantText("a2"), userText("q2"))
		runGoogleCacheTurn(t, p, types.TurnRequest{Model: "gemini-4-argon", System: "sys", Tools: tools, Messages: msgs2})
		calls = srv.takeCalls()
		if len(calls) != 1 || !strings.HasSuffix(calls[0].path, ":streamGenerateContent") {
			t.Fatalf("expected holdOff to skip cachedContents before prompt doubles, got %+v", calls)
		}

		// Turn 3 (~11k prefix tokens >= 2*5k): holdOff expires, create succeeds.
		failCreate = false
		msgs3 := append(append([]types.Message{}, msgs2...), userText(strings.Repeat("c", 16_000)), assistantText("a3"), userText("q3"))
		runGoogleCacheTurn(t, p, types.TurnRequest{Model: "gemini-4-argon", System: "sys", Tools: tools, Messages: msgs3})
		calls = srv.takeCalls()
		if len(calls) != 2 || calls[0].path != "/v1beta/cachedContents" {
			t.Fatalf("expected create retry once prompt doubled, got %+v", calls)
		}
		if calls[1].body["cachedContent"] != "cachedContents/recovered-1" {
			t.Fatalf("expected stream to use recovered cache, got %v", calls[1].body["cachedContent"])
		}
	})

	t.Run("rejected cachedContent drops cache, retries full request, and holds off", func(t *testing.T) {
		srv := newGoogleCacheFakeServer(t)
		rejectCached := false
		srv.streamHandler = func(call recordedGoogleCall) (int, string, []string) {
			if _, ok := call.body["cachedContent"]; ok && rejectCached {
				return http.StatusNotFound, `{"error":{"message":"CachedContent not found"}}`, nil
			}
			return http.StatusOK, "", nil
		}

		p := NewGoogleProvider(GoogleOptions{
			APIKey:  "k",
			BaseURL: srv.srv.URL + "/v1beta",
			Compat:  GoogleCompat{ExplicitCaching: &on},
		})
		tools := []types.ToolSpec{{Name: "ls", Description: "List", InputSchema: map[string]any{"type": "object"}}}
		msgs1 := largeGoogleHistory(20_000)

		runGoogleCacheTurn(t, p, types.TurnRequest{Model: "gemini-2.5-pro", System: "sys", Tools: tools, Messages: msgs1})
		srv.takeCalls()

		// Turn 2: cachedContent is rejected with 404 -> retries full body without cachedContent.
		rejectCached = true
		msgs2 := append(append([]types.Message{}, msgs1...), assistantText("a1"), userText("q2"))
		runGoogleCacheTurn(t, p, types.TurnRequest{Model: "gemini-2.5-pro", System: "sys", Tools: tools, Messages: msgs2})
		calls := srv.takeCalls()
		if len(calls) != 2 {
			t.Fatalf("expected rejected stream + full retry, got %+v", calls)
		}
		if calls[0].body["cachedContent"] != "cachedContents/cache-1" {
			t.Fatalf("first attempt should have sent cachedContent, got %v", calls[0].body["cachedContent"])
		}
		if _, has := calls[1].body["cachedContent"]; has {
			t.Fatal("retry after rejection must omit cachedContent")
		}
		if _, has := calls[1].body["systemInstruction"]; !has {
			t.Fatal("retry after rejection must include systemInstruction")
		}

		// Turn 3: holdOff prevents immediately re-creating the cache while prefix hasn't doubled.
		msgs3 := append(append([]types.Message{}, msgs2...), assistantText("a2"), userText("q3"))
		runGoogleCacheTurn(t, p, types.TurnRequest{Model: "gemini-2.5-pro", System: "sys", Tools: tools, Messages: msgs3})
		calls = srv.takeCalls()
		if len(calls) != 1 || len(googleCacheCallsOf(calls, "/cachedContents", http.MethodPost)) != 0 {
			t.Fatalf("expected holdOff after rejection, got %+v", calls)
		}
	})

	t.Run("non-cache stream error is not retried and keeps cache entry", func(t *testing.T) {
		srv := newGoogleCacheFakeServer(t)
		failStream := false
		srv.streamHandler = func(_ recordedGoogleCall) (int, string, []string) {
			if failStream {
				return http.StatusBadRequest, `{"error":{"message":"invalid argument: temperature"}}`, nil
			}
			return http.StatusOK, "", nil
		}

		p := NewGoogleProvider(GoogleOptions{
			APIKey:  "k",
			BaseURL: srv.srv.URL + "/v1beta",
			Compat:  GoogleCompat{ExplicitCaching: &on},
		})
		msgs := largeGoogleHistory(20_000)
		runGoogleCacheTurn(t, p, types.TurnRequest{Model: "gemini-2.5-pro", System: "sys", Messages: msgs})
		srv.takeCalls()

		failStream = true
		_, err := p.RunTurn(context.Background(), types.TurnRequest{Model: "gemini-2.5-pro", System: "sys", Messages: msgs}, func(types.StreamEvent) {})
		if err == nil {
			t.Fatal("expected error from non-cache 400")
		}
		calls := srv.takeCalls()
		if len(calls) != 1 {
			t.Fatalf("non-cache error must not retry, got %d calls", len(calls))
		}
		if len(p.cache.entries) != 1 {
			t.Fatalf("non-cache error must keep cache entry, got %d entries", len(p.cache.entries))
		}
	})

	t.Run("renew failure forgets old cache and falls back cleanly", func(t *testing.T) {
		srv := newGoogleCacheFakeServer(t)
		srv.patchHandler = func(_ recordedGoogleCall) (int, string) {
			return http.StatusNotFound, `{"error":{"message":"not found"}}`
		}
		p := NewGoogleProvider(GoogleOptions{
			APIKey:  "k",
			BaseURL: srv.srv.URL + "/v1beta",
			Compat:  GoogleCompat{ExplicitCaching: &on},
		})
		now := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)
		p.cache.now = func() time.Time { return now }

		msgs := largeGoogleHistory(20_000)
		runGoogleCacheTurn(t, p, types.TurnRequest{Model: "gemini-2.5-pro", System: "sys", Messages: msgs})
		srv.takeCalls()

		// Now make create also fail after PATCH fails so we verify full fallback succeeds.
		srv.createHandler = func(_ recordedGoogleCall) (int, string) {
			return http.StatusInternalServerError, `{"error":{"message":"unavailable"}}`
		}
		now = now.Add(googleCacheTTL/2 + time.Minute)
		runGoogleCacheTurn(t, p, types.TurnRequest{Model: "gemini-2.5-pro", System: "sys", Messages: msgs})
		calls := srv.takeCalls()
		if len(calls) != 3 || calls[0].method != http.MethodPatch || calls[1].path != "/v1beta/cachedContents" || !strings.HasSuffix(calls[2].path, ":streamGenerateContent") {
			t.Fatalf("expected PATCH -> create attempt -> full fallback stream, got %+v", calls)
		}
		if _, has := calls[2].body["cachedContent"]; has {
			t.Fatal("fallback after failed renew+create must not include cachedContent")
		}
	})
}

func TestGoogleCacheNameValidation(t *testing.T) {
	on := true
	invalidNames := []string{
		"",
		"cachedContents/",
		"cachedContents/a/b",
		"cachedContents/../models/x",
		"cachedContents/id?alt=sse",
		"other/123",
		"cachedContents/has space",
	}

	for _, name := range invalidNames {
		t.Run(fmt.Sprintf("rejects_%q", name), func(t *testing.T) {
			srv := newGoogleCacheFakeServer(t)
			srv.createHandler = func(_ recordedGoogleCall) (int, string) {
				return http.StatusOK, fmt.Sprintf(`{"name":%q}`, name)
			}
			p := NewGoogleProvider(GoogleOptions{
				APIKey:  "k",
				BaseURL: srv.srv.URL + "/v1beta",
				Compat:  GoogleCompat{ExplicitCaching: &on},
			})
			runGoogleCacheTurn(t, p, types.TurnRequest{
				Model:    "gemini-2.5-pro",
				System:   "sys",
				Messages: largeGoogleHistory(20_000),
			})
			calls := srv.takeCalls()
			if len(calls) != 2 || !strings.HasSuffix(calls[1].path, ":streamGenerateContent") {
				t.Fatalf("expected create + fallback stream, got %+v", calls)
			}
			if _, has := calls[1].body["cachedContent"]; has {
				t.Fatalf("invalid cache name %q leaked into stream request", name)
			}
			if len(p.cache.entries) != 0 {
				t.Fatalf("invalid cache name %q must not be stored", name)
			}
		})
	}

	t.Run("accepts valid cache name", func(t *testing.T) {
		srv := newGoogleCacheFakeServer(t)
		validName := "cachedContents/abc_123-XYZ"
		srv.createHandler = func(_ recordedGoogleCall) (int, string) {
			return http.StatusOK, fmt.Sprintf(`{"name":%q}`, validName)
		}
		p := NewGoogleProvider(GoogleOptions{
			APIKey:  "k",
			BaseURL: srv.srv.URL + "/v1beta",
			Compat:  GoogleCompat{ExplicitCaching: &on},
		})
		runGoogleCacheTurn(t, p, types.TurnRequest{
			Model:    "gemini-2.5-pro",
			System:   "sys",
			Messages: largeGoogleHistory(20_000),
		})
		calls := srv.takeCalls()
		if len(calls) != 2 || calls[1].body["cachedContent"] != validName {
			t.Fatalf("expected valid cache name %q to be used, got %+v", validName, calls)
		}
	})
}

func TestGoogleCacheImageTokenEstimate(t *testing.T) {
	largeContent := &genai.Content{
		Role:  "user",
		Parts: []*genai.Part{{InlineData: &genai.Blob{MIMEType: "image/png", Data: make([]byte, 60_000)}}},
	}
	largeEnc, err := fsutil.MarshalJSONNoEscape(largeContent)
	if err != nil {
		t.Fatal(err)
	}
	largeEst := estimateGoogleTokens(largeContent, largeEnc)
	if largeEst < googleImageTokens || largeEst >= googleImageTokens+100 {
		t.Fatalf("large image estimate = %d, want near %d (not base64 byte count %d)", largeEst, googleImageTokens, len(largeEnc)/4)
	}

	smallContent := &genai.Content{
		Role:  "user",
		Parts: []*genai.Part{{InlineData: &genai.Blob{MIMEType: "image/png", Data: []byte{1, 2, 3}}}},
	}
	smallEnc, err := fsutil.MarshalJSONNoEscape(smallContent)
	if err != nil {
		t.Fatal(err)
	}
	smallEst := estimateGoogleTokens(smallContent, smallEnc)
	if smallEst < googleImageTokens || smallEst >= googleImageTokens+100 {
		t.Fatalf("small image estimate = %d, want near %d", smallEst, googleImageTokens)
	}

	// End-to-end: a turn with a 60 KB valid PNG (~80 KB base64) stays under googleCacheMinTokens and does not cache.
	srv := newGoogleCacheFakeServer(t)
	on := true
	p := NewGoogleProvider(GoogleOptions{
		APIKey:  "k",
		BaseURL: srv.srv.URL + "/v1beta",
		Compat:  GoogleCompat{ExplicitCaching: &on},
	})
	imgData := base64.StdEncoding.EncodeToString(make([]byte, 60_000))
	runGoogleCacheTurn(t, p, types.TurnRequest{
		Model:  "gemini-2.5-pro",
		System: "sys",
		Messages: []types.Message{
			{Role: "user", Content: []types.ContentPart{{Type: "image", MimeType: "image/png", Data: imgData}}},
			assistantText("looks blank"),
			userText("check again"),
		},
	})
	calls := srv.takeCalls()
	if len(calls) != 1 || !strings.HasSuffix(calls[0].path, ":streamGenerateContent") {
		t.Fatalf("image-heavy prompt under token floor must not create cache, got %+v", calls)
	}
}

func TestGoogleVertexStreamURL(t *testing.T) {
	cases := []struct {
		name    string
		baseURL string
		model   string
		want    string
	}{
		{
			name:    "regional with publisher",
			baseURL: "https://us-central1-aiplatform.googleapis.com/v1/projects/my-proj/locations/us-central1/publishers/google",
			model:   "gemini-2.5-pro",
			want:    "https://us-central1-aiplatform.googleapis.com/v1/projects/my-proj/locations/us-central1/publishers/google/models/gemini-2.5-pro:streamGenerateContent?alt=sse",
		},
		{
			name:    "regional without publisher",
			baseURL: "https://us-central1-aiplatform.googleapis.com/v1/projects/my-proj/locations/us-central1/",
			model:   "models/gemini-2.5-pro",
			want:    "https://us-central1-aiplatform.googleapis.com/v1/projects/my-proj/locations/us-central1/publishers/google/models/gemini-2.5-pro:streamGenerateContent?alt=sse",
		},
		{
			name:    "global with and without publisher",
			baseURL: "https://aiplatform.googleapis.com/v1/projects/my-proj/locations/global",
			model:   "publishers/google/models/gemini-2.5-flash",
			want:    "https://aiplatform.googleapis.com/v1/projects/my-proj/locations/global/publishers/google/models/gemini-2.5-flash:streamGenerateContent?alt=sse",
		},
		{
			name:    "global with full vertex resource model and v1beta1",
			baseURL: "https://aiplatform.googleapis.com/v1beta1/projects/my-proj/locations/global/publishers/google",
			model:   "projects/my-proj/locations/global/publishers/google/models/gemini-2.5-pro",
			want:    "https://aiplatform.googleapis.com/v1beta1/projects/my-proj/locations/global/publishers/google/models/gemini-2.5-pro:streamGenerateContent?alt=sse",
		},
		{
			name:    "proxy prefix custom publisher and version query",
			baseURL: "https://proxy.example.com/vertex/v1/projects/example.com:my-proj/locations/europe-west4/publishers/partner?version=v1",
			model:   "partner-model",
			want:    "https://proxy.example.com/vertex/v1/projects/example.com:my-proj/locations/europe-west4/publishers/partner/models/partner-model:streamGenerateContent?alt=sse&version=v1",
		},
		{
			name:    "proxy model id with group prefix stays intact",
			baseURL: "https://generativelanguage.googleapis.com/v1beta",
			model:   "group/gemini-3.8-flash",
			want:    "https://generativelanguage.googleapis.com/v1beta/models/group%2Fgemini-3.8-flash:streamGenerateContent?alt=sse",
		},
		{
			name:    "global vertex with google-vertex model prefix",
			baseURL: "https://aiplatform.googleapis.com/v1/projects/my-proj/locations/global",
			model:   "google-vertex/gemini-3.8-flash",
			want:    "https://aiplatform.googleapis.com/v1/projects/my-proj/locations/global/publishers/google/models/google-vertex%2Fgemini-3.8-flash:streamGenerateContent?alt=sse",
		},
		{
			name:    "space in model id is single-escaped",
			baseURL: "https://gateway.example.com/v1beta",
			model:   "gemini 3.8 flash",
			want:    "https://gateway.example.com/v1beta/models/gemini%203.8%20flash:streamGenerateContent?alt=sse",
		},
		{
			name:    "path traversal characters in model id stay escaped",
			baseURL: "https://generativelanguage.googleapis.com/v1beta",
			model:   "../../evil",
			want:    "https://generativelanguage.googleapis.com/v1beta/models/..%2F..%2Fevil:streamGenerateContent?alt=sse",
		},
		{
			name:    "vertex express mode stays non-vertex path",
			baseURL: "https://aiplatform.googleapis.com/v1/publishers/google",
			model:   "gemini-2.5-pro",
			want:    "https://aiplatform.googleapis.com/v1/publishers/google/models/gemini-2.5-pro:streamGenerateContent?alt=sse",
		},
		{
			name:    "bare AI Studio root defaults to v1beta",
			baseURL: "https://generativelanguage.googleapis.com",
			model:   "gemini-2.5-pro",
			want:    "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse",
		},
		{
			name:    "bare gateway root defaults to v1beta",
			baseURL: "https://gateway.example.com",
			model:   "google-vertex/gemini-3.8-flash",
			want:    "https://gateway.example.com/v1beta/models/google-vertex%2Fgemini-3.8-flash:streamGenerateContent?alt=sse",
		},
		{
			name:    "reverse proxy prefix without version defaults to v1beta",
			baseURL: "https://proxy.example.com/gemini/",
			model:   "gemini-2.5-pro",
			want:    "https://proxy.example.com/gemini/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse",
		},
		{
			name:    "explicit v1 or v1alpha stays untouched",
			baseURL: "https://generativelanguage.googleapis.com/v1",
			model:   "gemini-2.5-pro",
			want:    "https://generativelanguage.googleapis.com/v1/models/gemini-2.5-pro:streamGenerateContent?alt=sse",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := BuildGoogleStreamURL(tc.baseURL, tc.model)
			if err != nil {
				t.Fatalf("BuildGoogleStreamURL error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}

	t.Run("wire request preserves single-escaped path and x-goog-api-key", func(t *testing.T) {
		var gotEscapedPath, gotRawQuery, gotKey string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotEscapedPath = r.URL.EscapedPath()
			gotRawQuery = r.URL.RawQuery
			gotKey = r.Header.Get("x-goog-api-key")
			writeGoogleSSE(w)
		}))
		defer srv.Close()

		p := NewGoogleProvider(GoogleOptions{
			APIKey:  "gw-secret",
			Auth:    types.AuthModeAPIKey,
			BaseURL: srv.URL + "/v1/projects/my-proj/locations/global",
		})
		runGoogleCacheTurn(t, p, types.TurnRequest{
			Model:    "google-vertex/gemini-3.8-flash",
			Messages: []types.Message{userText("hi")},
		})
		wantPath := "/v1/projects/my-proj/locations/global/publishers/google/models/google-vertex%2Fgemini-3.8-flash:streamGenerateContent"
		if gotEscapedPath != wantPath || gotRawQuery != "alt=sse" || gotKey != "gw-secret" {
			t.Fatalf("wire request: path=%q query=%q key=%q, want path=%q", gotEscapedPath, gotRawQuery, gotKey, wantPath)
		}
	})

	t.Run("bare baseURL defaults create and renew cache paths to v1beta", func(t *testing.T) {
		srv := newGoogleCacheFakeServer(t)
		on := true
		p := NewGoogleProvider(GoogleOptions{
			APIKey:  "k",
			BaseURL: srv.srv.URL,
			Compat:  GoogleCompat{ExplicitCaching: &on},
		})
		now := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)
		p.cache.now = func() time.Time { return now }

		msgs := largeGoogleHistory(20_000)
		runGoogleCacheTurn(t, p, types.TurnRequest{Model: "gemini-2.5-pro", System: "sys", Messages: msgs})
		calls := srv.takeCalls()
		if len(calls) != 2 || calls[0].path != "/v1beta/cachedContents" || calls[1].path != "/v1beta/models/gemini-2.5-pro:streamGenerateContent" {
			t.Fatalf("expected /v1beta cache create + stream for bare baseURL, got %+v", calls)
		}

		now = now.Add(googleCacheTTL/2 + time.Minute)
		runGoogleCacheTurn(t, p, types.TurnRequest{Model: "gemini-2.5-pro", System: "sys", Messages: msgs})
		calls = srv.takeCalls()
		if len(calls) != 2 || calls[0].method != http.MethodPatch || calls[0].path != "/v1beta/cachedContents/cache-1" {
			t.Fatalf("expected /v1beta cache renew for bare baseURL, got %+v", calls)
		}
	})
}

func TestGoogleVertexCacheLifecycleAndFallback(t *testing.T) {
	on := true
	tools := []types.ToolSpec{{Name: "ls", Description: "List", InputSchema: map[string]any{"type": "object"}}}
	baseMessages := largeGoogleHistory(20_000)

	t.Run("regional vertex create reuse and renew with updateMask", func(t *testing.T) {
		srv := newGoogleCacheFakeServer(t)
		p := NewGoogleProvider(GoogleOptions{
			Auth:    types.AuthModeBearer,
			APIKey:  "gcp-token",
			BaseURL: srv.srv.URL + "/v1/projects/my-proj/locations/us-central1/publishers/google?version=v1",
			Compat:  GoogleCompat{ExplicitCaching: &on},
		})
		now := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)
		p.cache.now = func() time.Time { return now }

		// Create
		runGoogleCacheTurn(t, p, types.TurnRequest{
			Model:    "gemini-2.5-pro",
			System:   "You are helpful.",
			Tools:    tools,
			Messages: baseMessages,
		})
		calls := srv.takeCalls()
		if len(calls) != 2 {
			t.Fatalf("expected create + stream, got %+v", calls)
		}
		createCall, streamCall := calls[0], calls[1]
		if createCall.method != http.MethodPost || createCall.path != "/v1/projects/my-proj/locations/us-central1/cachedContents" || createCall.query != "version=v1" {
			t.Fatalf("unexpected vertex create call: %s %s?%s", createCall.method, createCall.path, createCall.query)
		}
		if createCall.header.Get("authorization") != "Bearer gcp-token" {
			t.Fatalf("expected bearer token on vertex create, got %v", createCall.header)
		}
		if createCall.body["model"] != "projects/my-proj/locations/us-central1/publishers/google/models/gemini-2.5-pro" {
			t.Fatalf("unexpected vertex create model: %v", createCall.body["model"])
		}
		if createCall.body["ttl"] != "300s" {
			t.Fatalf("unexpected ttl: %v", createCall.body["ttl"])
		}
		if _, has := createCall.body["systemInstruction"]; !has {
			t.Fatal("vertex create must include systemInstruction")
		}
		if _, has := createCall.body["tools"]; !has {
			t.Fatal("vertex create must include tools")
		}

		if streamCall.path != "/v1/projects/my-proj/locations/us-central1/publishers/google/models/gemini-2.5-pro:streamGenerateContent" {
			t.Fatalf("unexpected vertex stream path: %s", streamCall.path)
		}
		if streamCall.body["cachedContent"] != "projects/123456789/locations/us-central1/cachedContents/cache-1" {
			t.Fatalf("unexpected vertex cachedContent: %v", streamCall.body["cachedContent"])
		}
		for _, forbidden := range []string{"systemInstruction", "tools", "toolConfig"} {
			if _, has := streamCall.body[forbidden]; has {
				t.Fatalf("vertex stream with cachedContent must omit %s", forbidden)
			}
		}
		if sentContents, ok := streamCall.body["contents"].([]any); !ok || len(sentContents) != 1 {
			t.Fatalf("expected only tail turn on stream, got %#v", streamCall.body["contents"])
		}

		// Reuse with prefixed model name sharing the same canonical model ID.
		longerMessages := append(append([]types.Message{}, baseMessages...), assistantText("a1"), userText("follow up"))
		runGoogleCacheTurn(t, p, types.TurnRequest{
			Model:    "models/gemini-2.5-pro",
			System:   "You are helpful.",
			Tools:    tools,
			Messages: longerMessages,
		})
		calls = srv.takeCalls()
		if len(calls) != 1 || calls[0].body["cachedContent"] != "projects/123456789/locations/us-central1/cachedContents/cache-1" {
			t.Fatalf("expected vertex cache reuse across prefixed model name, got %+v", calls)
		}

		// Renew past half TTL: PATCH hits /v1/projects/123456789/locations/us-central1/cachedContents/cache-1 with updateMask=ttl and version=v1.
		now = now.Add(googleCacheTTL/2 + time.Minute)
		runGoogleCacheTurn(t, p, types.TurnRequest{
			Model:    "gemini-2.5-pro",
			System:   "You are helpful.",
			Tools:    tools,
			Messages: longerMessages,
		})
		calls = srv.takeCalls()
		if len(calls) != 2 {
			t.Fatalf("expected PATCH + stream on vertex renew, got %+v", calls)
		}
		patchCall := calls[0]
		if patchCall.method != http.MethodPatch || patchCall.path != "/v1/projects/123456789/locations/us-central1/cachedContents/cache-1" {
			t.Fatalf("unexpected vertex PATCH request: %s %s", patchCall.method, patchCall.path)
		}
		if patchCall.header.Get("authorization") != "Bearer gcp-token" {
			t.Fatalf("expected bearer token on vertex PATCH, got %v", patchCall.header)
		}
		q, err := url.ParseQuery(patchCall.query)
		if err != nil {
			t.Fatalf("invalid PATCH query %q: %v", patchCall.query, err)
		}
		if q.Get("updateMask") != "ttl" || q.Get("version") != "v1" {
			t.Fatalf("unexpected vertex PATCH query: %v", q)
		}
		if patchCall.body["ttl"] != "300s" {
			t.Fatalf("unexpected PATCH ttl: %v", patchCall.body["ttl"])
		}
	})

	t.Run("global vertex without publisher suffix", func(t *testing.T) {
		srv := newGoogleCacheFakeServer(t)
		p := NewGoogleProvider(GoogleOptions{
			Auth:    types.AuthModeBearer,
			APIKey:  "gcp-token",
			BaseURL: srv.srv.URL + "/v1/projects/my-proj/locations/global",
			Compat:  GoogleCompat{ExplicitCaching: &on},
		})
		now := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC)
		p.cache.now = func() time.Time { return now }

		runGoogleCacheTurn(t, p, types.TurnRequest{
			Model:    "gemini-2.5-pro",
			System:   "You are helpful.",
			Tools:    tools,
			Messages: baseMessages,
		})
		calls := srv.takeCalls()
		if len(calls) != 2 {
			t.Fatalf("expected create + stream, got %+v", calls)
		}
		if calls[0].path != "/v1/projects/my-proj/locations/global/cachedContents" {
			t.Fatalf("unexpected global create path: %s", calls[0].path)
		}
		if calls[0].body["model"] != "projects/my-proj/locations/global/publishers/google/models/gemini-2.5-pro" {
			t.Fatalf("unexpected global model: %v", calls[0].body["model"])
		}
		if calls[1].path != "/v1/projects/my-proj/locations/global/publishers/google/models/gemini-2.5-pro:streamGenerateContent" {
			t.Fatalf("unexpected global stream path: %s", calls[1].path)
		}

		now = now.Add(googleCacheTTL/2 + time.Minute)
		runGoogleCacheTurn(t, p, types.TurnRequest{
			Model:    "gemini-2.5-pro",
			System:   "You are helpful.",
			Tools:    tools,
			Messages: baseMessages,
		})
		calls = srv.takeCalls()
		if len(calls) != 2 || calls[0].method != http.MethodPatch || calls[0].path != "/v1/projects/123456789/locations/global/cachedContents/cache-1" || calls[0].query != "updateMask=ttl" {
			t.Fatalf("unexpected global renew calls: %+v", calls)
		}
	})

	t.Run("fallback when error mentions caching", func(t *testing.T) {
		srv := newGoogleCacheFakeServer(t)
		reject := false
		srv.streamHandler = func(call recordedGoogleCall) (int, string, []string) {
			if _, ok := call.body["cachedContent"]; ok && reject {
				return http.StatusBadRequest, `{"error":{"message":"Context caching is not supported for this request"}}`, nil
			}
			return http.StatusOK, "", nil
		}
		p := NewGoogleProvider(GoogleOptions{
			Auth:    types.AuthModeBearer,
			APIKey:  "gcp-token",
			BaseURL: srv.srv.URL + "/v1/projects/my-proj/locations/us-central1",
			Compat:  GoogleCompat{ExplicitCaching: &on},
		})
		runGoogleCacheTurn(t, p, types.TurnRequest{Model: "gemini-2.5-pro", System: "sys", Tools: tools, Messages: baseMessages})
		srv.takeCalls()

		reject = true
		msgs2 := append(append([]types.Message{}, baseMessages...), assistantText("a1"), userText("q2"))
		runGoogleCacheTurn(t, p, types.TurnRequest{Model: "gemini-2.5-pro", System: "sys", Tools: tools, Messages: msgs2})
		calls := srv.takeCalls()
		if len(calls) != 2 {
			t.Fatalf("expected rejected stream + full retry, got %+v", calls)
		}
		if _, has := calls[1].body["cachedContent"]; has {
			t.Fatal("full retry after caching error must omit cachedContent")
		}
		if _, has := calls[1].body["systemInstruction"]; !has {
			t.Fatal("full retry after caching error must include systemInstruction")
		}
		if len(p.cache.entries) != 0 {
			t.Fatalf("rejected cache must be forgotten, got %d entries", len(p.cache.entries))
		}
	})
}

func TestGoogleVertexCacheNameValidation(t *testing.T) {
	on := true
	validNames := []string{
		"projects/123456789/locations/us-central1/cachedContents/abc_123-XYZ",
		"projects/my-proj/locations/global/cachedContents/cache1",
		"projects/example.com:my-proj/locations/europe-west4/cachedContents/c-9",
	}
	for _, name := range validNames {
		t.Run("accepts_"+name, func(t *testing.T) {
			srv := newGoogleCacheFakeServer(t)
			srv.createHandler = func(_ recordedGoogleCall) (int, string) {
				return http.StatusOK, fmt.Sprintf(`{"name":%q}`, name)
			}
			p := NewGoogleProvider(GoogleOptions{
				Auth:    types.AuthModeBearer,
				APIKey:  "k",
				BaseURL: srv.srv.URL + "/v1/projects/my-proj/locations/us-central1",
				Compat:  GoogleCompat{ExplicitCaching: &on},
			})
			runGoogleCacheTurn(t, p, types.TurnRequest{
				Model:    "gemini-2.5-pro",
				System:   "sys",
				Messages: largeGoogleHistory(20_000),
			})
			calls := srv.takeCalls()
			if len(calls) != 2 || calls[1].body["cachedContent"] != name {
				t.Fatalf("expected valid vertex cache name %q to be used, got %+v", name, calls)
			}
		})
	}

	invalidNames := []string{
		"",
		"cachedContents/123",
		"projects/../locations/us-central1/cachedContents/1",
		"projects/p/locations/us-central1/cachedContents/",
		"projects/p/locations/us-central1/cachedContents/1/extra",
		"projects/p/locations/us-central1/cachedContents/1?alt=sse",
		"projects/p/locations/us-central1/cachedContents/has space",
	}
	for _, name := range invalidNames {
		t.Run(fmt.Sprintf("rejects_%q", name), func(t *testing.T) {
			srv := newGoogleCacheFakeServer(t)
			srv.createHandler = func(_ recordedGoogleCall) (int, string) {
				return http.StatusOK, fmt.Sprintf(`{"name":%q}`, name)
			}
			p := NewGoogleProvider(GoogleOptions{
				Auth:    types.AuthModeBearer,
				APIKey:  "k",
				BaseURL: srv.srv.URL + "/v1/projects/my-proj/locations/us-central1",
				Compat:  GoogleCompat{ExplicitCaching: &on},
			})
			runGoogleCacheTurn(t, p, types.TurnRequest{
				Model:    "gemini-2.5-pro",
				System:   "sys",
				Messages: largeGoogleHistory(20_000),
			})
			calls := srv.takeCalls()
			if len(calls) != 2 || !strings.HasSuffix(calls[1].path, ":streamGenerateContent") {
				t.Fatalf("expected create + fallback stream, got %+v", calls)
			}
			if _, has := calls[1].body["cachedContent"]; has {
				t.Fatalf("invalid vertex cache name %q leaked into stream request", name)
			}
			if len(p.cache.entries) != 0 {
				t.Fatalf("invalid vertex cache name %q must not be stored", name)
			}
		})
	}
}

// Gemini 3 wants a thoughtSignature on the first function call of each model
// turn. History another vendor wrote has none, and the turns that go into an
// explicit cache need the placeholder as much as the ones sent directly.
func TestGoogleCachePrefixHasPlaceholderSignatures(t *testing.T) {
	srv := newGoogleCacheFakeServer(t)
	on := true
	p := NewGoogleProvider(GoogleOptions{
		APIKey:  "k",
		BaseURL: srv.srv.URL + "/v1beta",
		Compat:  GoogleCompat{ExplicitCaching: &on},
	})
	call := func(id string) types.ContentPart {
		return types.ContentPart{Type: "tool_call", ID: id, Name: "ls", Input: json.RawMessage(`{"n":9007199254740993}`)}
	}
	runGoogleCacheTurn(t, p, types.TurnRequest{
		Model: "gemini-3.8-flash",
		Messages: []types.Message{
			userText(strings.Repeat("x", 20_000)),
			{Role: "assistant", Content: []types.ContentPart{call("a"), call("b")}},
			{Role: "user", Content: []types.ContentPart{
				{Type: "tool_result", CallID: "a", Content: "ok"},
				{Type: "tool_result", CallID: "b", Content: "ok"},
			}},
			assistantText("done"),
			userText("latest question"),
		},
	})

	created := googleCacheCallsOf(srv.takeCalls(), "/cachedContents", http.MethodPost)
	if len(created) != 1 {
		t.Fatalf("cache creations = %d, want 1", len(created))
	}
	var signed []any
	for _, c := range created[0].body["contents"].([]any) {
		for _, raw := range c.(map[string]any)["parts"].([]any) {
			if part := raw.(map[string]any); part["functionCall"] != nil {
				signed = append(signed, part["thoughtSignature"])
			}
		}
	}
	// Only the first of two parallel calls carries one.
	if len(signed) != 2 || signed[0] != "skip_thought_signature_validator" || signed[1] != nil {
		t.Fatalf("cached function call signatures = %v", signed)
	}
}
