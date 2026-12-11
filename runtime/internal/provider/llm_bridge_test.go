package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/fsutil"
	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/internal/vault"
	"github.com/mzyas/albiagent/runtime/pkg/llm"
)

func instantRetryConfig() *llm.RetryConfig {
	cfg := llm.DefaultRetryConfig()
	cfg.BaseDelay = time.Millisecond
	cfg.Sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	return &cfg
}

func TestBridgeRetryOnRateLimit(t *testing.T) {
	retryCfg := instantRetryConfig()
	req := types.TurnRequest{
		Model:    "m",
		Messages: []types.Message{{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}}},
	}

	cases := []struct {
		name      string
		sseChunks []string
		build     func(baseURL string) types.Provider
	}{
		{
			name:      "openai",
			sseChunks: []string{`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`},
			build: func(u string) types.Provider {
				return NewOpenAIProvider(OpenAIOptions{APIKey: "k", BaseURL: u + "/v1", Retry: retryCfg})
			},
		},
		{
			name: "anthropic",
			sseChunks: []string{
				`{"type":"message_start","message":{"usage":{"input_tokens":5}}}`,
				`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}`,
				`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}`,
				`{"type":"message_stop"}`,
			},
			build: func(u string) types.Provider {
				return NewAnthropicProvider(AnthropicOptions{APIKey: "k", BaseURL: u, Retry: retryCfg})
			},
		},
		{
			name:      "google",
			sseChunks: []string{`{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`},
			build: func(u string) types.Provider {
				return NewGoogleProvider(GoogleOptions{APIKey: "k", BaseURL: u + "/v1beta", Retry: retryCfg})
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				if hits.Add(1) == 1 {
					w.Header().Set("Retry-After", "0")
					w.WriteHeader(http.StatusTooManyRequests)
					_, _ = io.WriteString(w, `{"error":{"message":"rate limited"}}`)
					return
				}
				w.Header().Set("content-type", "text/event-stream")
				for _, chunk := range tc.sseChunks {
					_, _ = io.WriteString(w, formatAnthropicSSE(chunk))
				}
			}))
			defer srv.Close()

			res, err := tc.build(srv.URL).RunTurn(context.Background(), req, func(types.StreamEvent) {})
			if err != nil {
				t.Fatalf("expected retry to succeed, got %v", err)
			}
			if hits.Load() != 2 {
				t.Fatalf("server hits = %d, want 2", hits.Load())
			}
			if len(res.Message.Content) == 0 || res.Message.Content[0].Text != "ok" {
				t.Fatalf("unexpected response content: %+v", res.Message.Content)
			}
		})
	}
}

func TestBridgeVaultRedactErrorPreservesContextOverflow(t *testing.T) {
	const secret = "sk-secret-overflow-value-42"
	req := types.TurnRequest{
		Model:    "m",
		Messages: []types.Message{{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}}},
	}

	cases := []struct {
		name  string
		body  string
		build func(baseURL string) types.Provider
	}{
		{
			name: "openai",
			body: `{"error":{"message":"maximum context length exceeded with key ` + secret + `","code":"context_length_exceeded"}}`,
			build: func(u string) types.Provider {
				return NewOpenAIProvider(OpenAIOptions{APIKey: secret, BaseURL: u + "/v1"})
			},
		},
		{
			name: "anthropic",
			body: `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: key ` + secret + `"}}`,
			build: func(u string) types.Provider {
				return NewAnthropicProvider(AnthropicOptions{APIKey: secret, BaseURL: u})
			},
		},
		{
			name: "google",
			body: `{"error":{"code":400,"message":"The input token count exceeds the maximum for ` + secret + `","status":"INVALID_ARGUMENT"}}`,
			build: func(u string) types.Provider {
				return NewGoogleProvider(GoogleOptions{APIKey: secret, BaseURL: u + "/v1beta"})
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()

			_, err := tc.build(srv.URL).RunTurn(context.Background(), req, func(types.StreamEvent) {})
			redacted := vault.RedactError(err, secret)
			if redacted == nil || !errors.Is(redacted, types.ErrContextOverflow) {
				t.Fatalf("expected ErrContextOverflow preserved through vault.RedactError, got %v", redacted)
			}
			if strings.Contains(redacted.Error(), secret) {
				t.Fatalf("secret leaked in redacted error: %q", redacted.Error())
			}
			if !strings.Contains(redacted.Error(), "(400)") {
				t.Fatalf("expected HTTP status (400) in error text, got %q", redacted.Error())
			}
		})
	}
}

func TestBridgeAuthModeNoneEnvIsolation(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "env-openai-secret")
	t.Setenv("ANTHROPIC_API_KEY", "env-ant-secret")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "env-ant-token")
	t.Setenv("GOOGLE_API_KEY", "env-google-secret")
	t.Setenv("GEMINI_API_KEY", "env-gemini-secret")

	req := types.TurnRequest{
		Model:    "m",
		Messages: []types.Message{{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}}},
	}

	cases := []struct {
		name     string
		sseChunk string
		build    func(baseURL string) types.Provider
	}{
		{
			name:     "openai",
			sseChunk: `{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`,
			build: func(u string) types.Provider {
				return NewOpenAIProvider(OpenAIOptions{Auth: types.AuthModeNone, BaseURL: u + "/v1"})
			},
		},
		{
			name:     "anthropic",
			sseChunk: `{"type":"message_stop"}`,
			build: func(u string) types.Provider {
				return NewAnthropicProvider(AnthropicOptions{Auth: types.AuthModeNone, BaseURL: u})
			},
		},
		{
			name:     "google",
			sseChunk: `{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`,
			build: func(u string) types.Provider {
				return NewGoogleProvider(GoogleOptions{Auth: types.AuthModeNone, BaseURL: u + "/v1beta"})
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var auth, xAPI, xGoog string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.ReadAll(r.Body)
				auth = r.Header.Get("Authorization")
				xAPI = r.Header.Get("X-Api-Key")
				xGoog = r.Header.Get("X-Goog-Api-Key")
				w.Header().Set("content-type", "text/event-stream")
				_, _ = io.WriteString(w, formatAnthropicSSE(tc.sseChunk))
			}))
			defer srv.Close()

			_, err := tc.build(srv.URL).RunTurn(context.Background(), req, func(types.StreamEvent) {})
			if err != nil {
				t.Fatal(err)
			}
			if auth != "" || xAPI != "" || xGoog != "" {
				t.Fatalf("expected no auth headers under AuthModeNone, got auth=%q x-api-key=%q x-goog-api-key=%q", auth, xAPI, xGoog)
			}
		})
	}
}

// A redacted_thinking block has to survive the session file, so that a resumed
// session replays it.
func TestBridgeOpaqueBlockSurvivesPersistence(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(body))
		w.Header().Set("Content-Type", "text/event-stream")
		for _, data := range []string{
			`{"type":"message_start","message":{"usage":{"input_tokens":1}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"redacted_thinking","data":"OPAQUE+/=="}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":"ok"}}`,
			`{"type":"content_block_stop","index":1}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`,
			`{"type":"message_stop"}`,
		} {
			var head struct{ Type string }
			_ = json.Unmarshal([]byte(data), &head)
			_, _ = io.WriteString(w, "event: "+head.Type+"\ndata: "+data+"\n\n")
		}
	}))
	defer srv.Close()

	p := NewAnthropicProvider(AnthropicOptions{APIKey: "k", BaseURL: srv.URL})
	user := types.Message{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "go"}}}
	turn := func(history ...types.Message) types.TurnResult {
		t.Helper()
		res, err := p.RunTurn(context.Background(), types.TurnRequest{Model: "claude-x", Messages: history}, func(types.StreamEvent) {})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	first := turn(user)
	stored, err := fsutil.MarshalJSONNoEscape(first.Message)
	if err != nil {
		t.Fatal(err)
	}
	var resumed types.Message
	if err := json.Unmarshal(stored, &resumed); err != nil {
		t.Fatal(err)
	}
	turn(user, resumed, user)

	if want := `{"type":"redacted_thinking","data":"OPAQUE+/=="}`; !strings.Contains(bodies[1], want) {
		t.Fatalf("resumed request lost the block %s:\n%s", want, bodies[1])
	}
}

// A session saved before pkg/llm holds the vendor's own blocks in
// native.payload. They decode into parts with no Kind, so the message has to be
// rebuilt from its neutral content.
func TestBridgeOldNativePayloadFallsBackToContent(t *testing.T) {
	for _, tc := range []struct {
		api     types.WireAPI
		payload string
	}{
		{types.WireAPIAnthropicMessages, `[{"type":"thinking","thinking":"t","signature":"s"},{"type":"tool_use","id":"tu_1","name":"ls","input":{}}]`},
		{types.WireAPIGoogleGenerativeAI, `[{"text":"hi"},{"functionCall":{"name":"ls","args":{}}}]`},
	} {
		target := HistoryTarget{Provider: "p", Model: "m", API: string(tc.api)}
		out := typesMessagesToLLM([]types.Message{
			{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "go"}}},
			{
				Role:    "assistant",
				Content: []types.ContentPart{{Type: "tool_call", ID: "tu_1", Name: "ls", Input: json.RawMessage(`{}`)}},
				Native:  &types.NativePayload{Provider: "p", Model: "m", API: string(tc.api), Payload: json.RawMessage(tc.payload)},
			},
			{Role: "user", Content: []types.ContentPart{{Type: "tool_result", CallID: "tu_1", Content: "a.go"}}},
		}, target, 64)

		if len(out) != 3 || len(out[1].Parts) != 1 || out[1].Parts[0].Kind != llm.PartToolCall || out[1].Parts[0].ToolCallID != "tu_1" {
			t.Errorf("%s: history = %+v", tc.api, out)
		}
	}
}

// A provider built from the vault reports a rate limit at once: nothing on
// screen would say that a request is being retried.
func TestConfiguredProviderDoesNotRetryByItself(t *testing.T) {
	for _, api := range []types.WireAPI{
		types.WireAPIOpenAICompletions,
		types.WireAPIAnthropicMessages,
		types.WireAPIGoogleGenerativeAI,
	} {
		var requests atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
		}))

		p := CreateProviderFromConfig(ResolvedProviderConfig{ID: "p", API: api, APIKey: "k", BaseURL: srv.URL, Model: "m"})
		_, err := p.RunTurn(context.Background(), types.TurnRequest{
			Model:    "m",
			Messages: []types.Message{userText("go")},
		}, func(types.StreamEvent) {})
		srv.Close()

		if err == nil || requests.Load() != 1 {
			t.Errorf("%s: err = %v after %d requests, want an error after 1", api, err, requests.Load())
		}
	}
}
