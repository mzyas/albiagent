package openai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/pkg/llm"
)

func TestOpenAIGenerateAndEscapeHatch(t *testing.T) {
	var seenBody map[string]any
	var seenAuth string
	var seenUA string
	var seenCustom string
	var seenDeleted string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		seenUA = r.UserAgent()
		seenCustom = r.Header.Get("X-Custom")
		seenDeleted = r.Header.Get("X-Remove")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &seenBody)

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"id":"cmpl_1",
			"choices":[{
				"index":0,
				"finish_reason":"tool_calls",
				"message":{
					"role":"assistant",
					"content":"checking",
					"reasoning_content":"need ls",
					"tool_calls":[{"id":"call_1","type":"function","function":{"name":"ls","arguments":"{\"dir\":\".\"}"}}]
				}
			}],
			"usage":{"prompt_tokens":100,"completion_tokens":15,"prompt_tokens_details":{"cached_tokens":40},"completion_tokens_details":{"reasoning_tokens":5}}
		}`)
	}))
	defer srv.Close()

	custom := "yes"
	p := New(Config{
		APIKey:    "sk-test",
		BaseURL:   srv.URL + "/v1?api-version=2026-01",
		UserAgent: "albiagent/test",
		Headers: map[string]*string{
			"X-Custom": &custom,
			"X-Remove": nil,
		},
	})

	temp := 0.2
	resp, err := p.Generate(context.Background(), &llm.Request{
		Model:       "gpt-5",
		System:      "be helpful",
		Temperature: &temp,
		MaxTokens:   200,
		Tools: []llm.ToolDef{{
			Name:        "ls",
			Description: "list",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"dir":{"type":"string"}}}`),
		}},
		Messages: []llm.Message{
			{Role: llm.RoleUser, Parts: []llm.Part{{Kind: llm.PartText, Text: "hi"}}},
		},
		Extra: map[string]any{
			"system_role":      "developer",
			"max_tokens_field": "max_tokens",
			"seed":             42,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if seenAuth != "Bearer sk-test" || seenUA != "albiagent/test" || seenCustom != "yes" || seenDeleted != "" {
		t.Fatalf("unexpected headers: auth=%q ua=%q custom=%q del=%q", seenAuth, seenUA, seenCustom, seenDeleted)
	}
	if seenBody["seed"] != float64(42) || seenBody["max_tokens"] != float64(200) {
		t.Fatalf("escape hatch fields missing: %#v", seenBody)
	}
	if msgs, ok := seenBody["messages"].([]any); !ok || msgs[0].(map[string]any)["role"] != "developer" {
		t.Fatalf("expected developer role: %#v", seenBody["messages"])
	}
	if resp.StopReason != llm.StopToolUse || resp.Usage.InputTokens != 60 || resp.Usage.CachedTokens == nil || *resp.Usage.CachedTokens != 40 || resp.Usage.ReasoningTokens != 5 {
		t.Fatalf("unexpected response metadata: %+v", resp)
	}
	if len(resp.Message.Parts) != 3 || resp.Message.Parts[0].Kind != llm.PartThinking || resp.Message.Parts[1].Text != "checking" || resp.Message.Parts[2].ToolName != "ls" {
		t.Fatalf("unexpected parts: %+v", resp.Message.Parts)
	}
}

func TestOpenAIStreamMultiToolAggregationAndErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"think\",\"content\":\"hi\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":1,\"id\":\"c2\",\"function\":{\"name\":\"b\",\"arguments\":\"{\\\"x\\\":\"}},{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"a\",\"arguments\":\"{}\"}}]}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":1,\"function\":{\"arguments\":\"2}\"}}]},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":8,\"prompt_cache_hit_tokens\":70}}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	p := New(Config{NoAuth: true, BaseURL: srv.URL + "/v1"})
	var events []llm.StreamEvent
	for ev, err := range p.Stream(context.Background(), &llm.Request{
		Model:    "deepseek-chat",
		Messages: []llm.Message{{Role: llm.RoleUser, Parts: []llm.Part{{Kind: llm.PartText, Text: "go"}}}},
	}) {
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, ev)
	}
	if len(events) != 7 {
		t.Fatalf("expected 7 events (text, thinking, 2 tool call starts, 2 tool calls, done), got %d: %+v", len(events), events)
	}
	// One start for each call, however many chunks its arguments take.
	if events[2].Type != llm.EventToolCallStart || events[3].Type != llm.EventToolCallStart {
		t.Fatalf("expected the calls to be announced before they are complete, got %+v", events[2:4])
	}
	if events[4].Type != llm.EventToolCall || events[4].ToolCall.ToolCallID != "c1" {
		t.Fatalf("expected index 0 tool call first, got %+v", events[4])
	}
	if events[5].Type != llm.EventToolCall || events[5].ToolCall.ToolCallID != "c2" || string(events[5].ToolCall.ToolArgs) != `{"x":2}` {
		t.Fatalf("expected index 1 aggregated tool call, got %+v", events[5])
	}
	done := events[6]
	if done.Type != llm.EventDone || done.Usage.InputTokens != 30 || done.Usage.CachedTokens == nil || *done.Usage.CachedTokens != 70 {
		t.Fatalf("unexpected done event: %+v", done)
	}
}

func TestOpenAINoEnvLeakAndErrorClassification(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-env-leak-secret")
	t.Setenv("OPENAI_ORG_ID", "org-leak")
	t.Setenv("OPENAI_PROJECT_ID", "proj-leak")

	var sawAuth, sawOrg, sawProj string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth = r.Header.Get("Authorization")
		sawOrg = r.Header.Get("OpenAI-Organization")
		sawProj = r.Header.Get("OpenAI-Project")
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":{"message":"rate limited"}}`)
	}))
	defer srv.Close()

	p := New(Config{NoAuth: true, BaseURL: srv.URL + "/v1"})
	_, err := p.Generate(context.Background(), hiRequest())
	if sawAuth != "" || sawOrg != "" || sawProj != "" {
		t.Fatalf("env leaked into request headers: auth=%q org=%q proj=%q", sawAuth, sawOrg, sawProj)
	}
	if llmErr, ok := errors.AsType[*llm.Error](err); !ok || llmErr.Kind != llm.ErrRateLimit || llmErr.Status != 429 || llmErr.RetryAfter.Seconds() != 7 {
		t.Fatalf("unexpected llm.Error: %+v", err)
	} else if !strings.Contains(llmErr.Error(), "rate_limit") {
		t.Fatalf("unexpected error string: %s", llmErr.Error())
	}
}

// sdk.NewClient reads OPENAI_* variables, OPENAI_CUSTOM_HEADERS included, so the
// adapter must not build its requests through it.
func TestOpenAIIgnoresEnvCustomHeaders(t *testing.T) {
	t.Setenv("OPENAI_CUSTOM_HEADERS", "X-From-Env: leaked\nAuthorization: Bearer from-env")
	t.Setenv("OPENAI_ADMIN_KEY", "env-admin-key")

	var seen []http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Clone())
		stopHere(w)
	}))
	defer srv.Close()

	req := hiRequest()
	for _, tc := range []struct {
		cfg      Config
		wantAuth string
	}{
		{Config{APIKey: "vault-key", BaseURL: srv.URL + "/v1"}, "Bearer vault-key"},
		{Config{NoAuth: true, BaseURL: srv.URL + "/v1"}, ""},
	} {
		seen = nil
		p := New(tc.cfg)
		_, _ = p.Generate(context.Background(), req)
		for range p.Stream(context.Background(), req) {
		}
		if len(seen) != 2 {
			t.Fatalf("want one Generate and one Stream request, got %d", len(seen))
		}
		for _, h := range seen {
			if got := h.Get("X-From-Env"); got != "" {
				t.Errorf("OPENAI_CUSTOM_HEADERS reached the request: X-From-Env=%q", got)
			}
			if got := h.Get("Authorization"); got != tc.wantAuth {
				t.Errorf("Authorization = %q, want %q", got, tc.wantAuth)
			}
		}
	}
}

// roundTripFunc adapts a function to http.RoundTripper.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func hiRequest() *llm.Request {
	return &llm.Request{
		Model:    "gpt-5",
		Messages: []llm.Message{{Role: llm.RoleUser, Parts: []llm.Part{{Kind: llm.PartText, Text: "hi"}}}},
	}
}

// stopHere answers with an error, for tests that only look at the request.
func stopHere(w http.ResponseWriter) {
	w.WriteHeader(http.StatusBadRequest)
	_, _ = io.WriteString(w, `{"error":{"message":"stop here"}}`)
}

// The SDK's own exception for plaintext loopback sends through a transport of its own. The client's transport
// is where the bridge adds the provider's headers, so a keyed request to a local server must still go through it.
func TestOpenAIKeyedLoopbackKeepsTheClientTransport(t *testing.T) {
	var seenAuth, seenBridge string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		seenBridge = r.Header.Get("X-From-Transport")
		stopHere(w)
	}))
	defer srv.Close()

	client := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		req = req.Clone(req.Context())
		req.Header.Set("X-From-Transport", "yes")
		return http.DefaultTransport.RoundTrip(req)
	})}
	for _, base := range []string{srv.URL, strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)} {
		seenAuth, seenBridge = "", ""
		p := New(Config{APIKey: "sk-local", BaseURL: base + "/v1", HTTPClient: client})
		_, err := p.Generate(context.Background(), hiRequest())
		if llmErr, ok := errors.AsType[*llm.Error](err); !ok || llmErr.Status != http.StatusBadRequest {
			t.Fatalf("%s: want the server's 400, got %v", base, err)
		}
		if seenAuth != "Bearer sk-local" || seenBridge != "yes" {
			t.Errorf("%s: Authorization = %q, X-From-Transport = %q", base, seenAuth, seenBridge)
		}
	}
}

func TestOpenAIKeyedHTTPSSendsTheKey(t *testing.T) {
	var seenAuth string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		stopHere(w)
	}))
	defer srv.Close()

	p := New(Config{APIKey: "sk-tls", BaseURL: srv.URL + "/v1", HTTPClient: srv.Client()})
	if _, err := p.Generate(context.Background(), hiRequest()); err == nil {
		t.Fatal("want the server's 400")
	}
	if seenAuth != "Bearer sk-tls" {
		t.Fatalf("Authorization = %q", seenAuth)
	}
}

// Credentials never go over plaintext HTTP to another machine; a request without them still does.
func TestOpenAIRefusesCredentialsOverPlaintextToAnotherMachine(t *testing.T) {
	var sent int
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		sent++
		rec := httptest.NewRecorder()
		stopHere(rec)
		return rec.Result(), nil
	})}
	bearer := "Bearer sk-header"
	for _, cfg := range []Config{
		{APIKey: "sk-remote", BaseURL: "http://192.0.2.10/v1", HTTPClient: client},
		{NoAuth: true, Headers: map[string]*string{"Authorization": &bearer}, BaseURL: "http://gateway.example/v1", HTTPClient: client},
	} {
		sent = 0
		p := New(cfg)
		_, err := p.Generate(context.Background(), hiRequest())
		var streamErr error
		for _, e := range p.Stream(context.Background(), hiRequest()) {
			streamErr = e
		}
		for _, got := range []error{err, streamErr} {
			llmErr, ok := errors.AsType[*llm.Error](got)
			if !ok || llmErr.Kind != llm.ErrInvalidReq || !strings.Contains(llmErr.Message, "https://") {
				t.Errorf("%s: want a refusal, got %v", cfg.BaseURL, got)
			} else if strings.Contains(llmErr.Error(), "sk-") {
				t.Errorf("%s: the refusal names the credential: %v", cfg.BaseURL, llmErr)
			}
		}
		if sent != 0 {
			t.Errorf("%s: %d requests went out", cfg.BaseURL, sent)
		}
	}

	p := New(Config{NoAuth: true, BaseURL: "http://192.0.2.10/v1", HTTPClient: client})
	sent = 0
	if _, err := p.Generate(context.Background(), hiRequest()); err == nil || sent != 1 {
		t.Fatalf("a request without credentials: err = %v, sent = %d, want the server's 400 after 1", err, sent)
	}
}

// net/http calls the transport again for each redirect hop, so the key goes only to the configured origin.
func TestAuthTransportKeepsTheKeyToItsOrigin(t *testing.T) {
	origin, _ := url.Parse("http://127.0.0.1:8080/v1")
	var seen []string
	tr := &authTransport{origin: origin, auth: "Bearer sk-local", base: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		seen = append(seen, req.Header.Get("Authorization"))
		return &http.Response{StatusCode: http.StatusNoContent, Body: http.NoBody, Request: req}, nil
	})}
	for _, target := range []string{"http://127.0.0.1:8080/v1/chat/completions", "http://127.0.0.1:9090/elsewhere", "http://evil.example:8080/v1"} {
		req, _ := http.NewRequest(http.MethodPost, target, http.NoBody)
		req.Header.Set("Authorization", "Bearer from-a-previous-hop")
		if _, err := tr.RoundTrip(req); err != nil {
			t.Fatal(err)
		}
		if got := req.Header.Get("Authorization"); got != "Bearer from-a-previous-hop" {
			t.Fatalf("RoundTrip changed the caller's request: %q", got)
		}
	}
	if want := []string{"Bearer sk-local", "", ""}; !slices.Equal(seen, want) {
		t.Fatalf("Authorization per hop = %q, want %q", seen, want)
	}
}
