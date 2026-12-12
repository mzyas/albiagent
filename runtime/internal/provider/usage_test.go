package provider

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

func intPtr(v int) *int { return &v }

func TestUncachedInput(t *testing.T) {
	if got := uncachedInput(100, nil); got != 100 {
		t.Fatalf("no cache report must leave the total alone, got %d", got)
	}
	if got := uncachedInput(100, intPtr(40)); got != 60 {
		t.Fatalf("got %d, want 60", got)
	}
	if got := uncachedInput(100, intPtr(0)); got != 100 {
		t.Fatalf("got %d, want 100", got)
	}
	// A provider that reports more cached than total input must not produce a negative count.
	if got := uncachedInput(5, intPtr(9)); got != 0 {
		t.Fatalf("got %d, want 0", got)
	}
}

// serveSSE answers every request with the given server-sent events.
func serveSSE(t *testing.T, events ...string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("content-type", "text/event-stream")
		for _, ev := range events {
			_, _ = io.WriteString(w, "data: "+ev+"\n\n")
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func serveAnthropicSSE(t *testing.T, events ...string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("content-type", "text/event-stream")
		for _, ev := range events {
			_, _ = io.WriteString(w, formatAnthropicSSE(ev))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func runOnce(t *testing.T, p types.Provider, model string) types.Usage {
	t.Helper()
	res, err := p.RunTurn(context.Background(), types.TurnRequest{
		Model:    model,
		System:   "sys",
		Messages: []types.Message{{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}}},
	}, func(types.StreamEvent) {})
	if err != nil {
		t.Fatal(err)
	}
	return res.Usage
}

// assertUsage checks the split of a 100-token prompt: what the provider served from its cache, and the rest.
// The two always add up to the prompt, which is how the session sizes the context.
func assertUsage(t *testing.T, got types.Usage, wantInput int, wantCache *int) {
	t.Helper()
	if got.InputTokens != wantInput {
		t.Errorf("InputTokens = %d, want %d", got.InputTokens, wantInput)
	}
	switch {
	case wantCache == nil && got.CacheReadTokens != nil:
		t.Errorf("CacheReadTokens = %d, want none", *got.CacheReadTokens)
	case wantCache != nil && got.CacheReadTokens == nil:
		t.Errorf("CacheReadTokens missing, want %d", *wantCache)
	case wantCache != nil && *got.CacheReadTokens != *wantCache:
		t.Errorf("CacheReadTokens = %d, want %d", *got.CacheReadTokens, *wantCache)
	}
	cache := 0
	if got.CacheReadTokens != nil {
		cache = *got.CacheReadTokens
	}
	if got.InputTokens+cache != 100 {
		t.Errorf("input + cache = %d, want the whole 100-token prompt", got.InputTokens+cache)
	}
}

func TestOpenAICompletionsReportsCacheHitsApartFromInput(t *testing.T) {
	cases := []struct {
		name      string
		usage     string
		wantInput int
		wantCache *int
	}{
		{"OpenAI style", `{"prompt_tokens":100,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":40}}`, 60, intPtr(40)},
		{"DeepSeek style", `{"prompt_tokens":100,"completion_tokens":3,"prompt_cache_hit_tokens":70,"prompt_cache_miss_tokens":30}`, 30, intPtr(70)},
		{"the standard field wins when both are given", `{"prompt_tokens":100,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":40},"prompt_cache_hit_tokens":70}`, 60, intPtr(40)},
		{"a miss is a reported zero", `{"prompt_tokens":100,"completion_tokens":3,"prompt_cache_hit_tokens":0,"prompt_cache_miss_tokens":100}`, 100, intPtr(0)},
		{"no cache report", `{"prompt_tokens":100,"completion_tokens":3}`, 100, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := serveSSE(t, `{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}],"usage":`+tc.usage+`}`)
			p := NewOpenAIProvider(OpenAIOptions{Auth: types.AuthModeNone, BaseURL: srv.URL + "/v1"})
			assertUsage(t, runOnce(t, p, "any-model"), tc.wantInput, tc.wantCache)
		})
	}
}

func TestOpenAIResponsesReportsCacheHitsApartFromInput(t *testing.T) {
	srv := serveSSE(t, `{"type":"response.completed","response":{"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}],"usage":{"input_tokens":100,"output_tokens":2,"input_tokens_details":{"cached_tokens":64}}}}`)
	p := NewOpenAIResponsesProvider(OpenAIResponsesOptions{APIKey: "k", BaseURL: srv.URL + "/v1"})
	assertUsage(t, runOnce(t, p, "gpt-5"), 36, intPtr(64))
}

func TestGoogleReportsCacheHitsApartFromInput(t *testing.T) {
	srv := serveSSE(t, `{"candidates":[{"content":{"parts":[{"text":"ans"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":3,"cachedContentTokenCount":60}}`)
	p := NewGoogleProvider(GoogleOptions{APIKey: "k", BaseURL: srv.URL + "/v1beta"})
	assertUsage(t, runOnce(t, p, "gemini-2.5-pro"), 40, intPtr(60))
}

func TestAnthropicInputAlreadyExcludesCacheReads(t *testing.T) {
	// Anthropic counts its input that way itself, so it is passed through as it is.
	srv := serveAnthropicSSE(t,
		`{"type":"message_start","message":{"usage":{"input_tokens":60,"cache_read_input_tokens":40}}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`,
		`{"type":"message_stop"}`,
	)
	p := NewAnthropicProvider(AnthropicOptions{APIKey: "k", BaseURL: srv.URL})
	assertUsage(t, runOnce(t, p, "claude-x"), 60, intPtr(40))
}

func TestAnthropicCacheWritesCountAsInput(t *testing.T) {
	// A request that writes to the cache reports those tokens apart from input_tokens, which only covers what comes
	// after the last breakpoint. They were processed afresh, so they are input; leaving them out would shrink the
	// context size, and with it the pressure that decides when to compact.
	srv := serveAnthropicSSE(t,
		`{"type":"message_start","message":{"usage":{"input_tokens":5,"cache_creation_input_tokens":55,"cache_read_input_tokens":40}}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`,
		`{"type":"message_stop"}`,
	)
	p := NewAnthropicProvider(AnthropicOptions{APIKey: "k", BaseURL: srv.URL})
	assertUsage(t, runOnce(t, p, "claude-x"), 60, intPtr(40))

	// A write count that arrives with the final usage replaces the first one, like the other counts do.
	srv = serveAnthropicSSE(t,
		`{"type":"message_start","message":{"usage":{"input_tokens":5,"cache_creation_input_tokens":10}}}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":5,"cache_creation_input_tokens":95,"output_tokens":3}}`,
		`{"type":"message_stop"}`,
	)
	p = NewAnthropicProvider(AnthropicOptions{APIKey: "k", BaseURL: srv.URL})
	assertUsage(t, runOnce(t, p, "claude-x"), 100, nil)
}
