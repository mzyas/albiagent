package provider

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

func TestIsContextOverflow(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{"openai code", 400, `{"error":{"message":"This model's maximum context length is 128000 tokens.","type":"invalid_request_error","code":"context_length_exceeded"}}`, true},
		{"openai wording without a code", 400, `{"error":{"message":"This model's maximum context length is 8192 tokens. However, your messages resulted in 9000 tokens."}}`, true},
		{"anthropic", 400, `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 215000 tokens > 200000 maximum"}}`, true},
		{"gateway wording, exact", 400, `{"error":{"message":"the request would exceed context limit of the model"}}`, true},
		{"google", 400, `{"error":{"code":400,"message":"The input token count (1200000) exceeds the maximum number of tokens allowed (1048576).","status":"INVALID_ARGUMENT"}}`, true},
		{"plain text body", 400, "Input is too long for requested model", true},
		{"error given as a string", 422, `{"error":"prompt is too long"}`, true},
		{"too large on the wire", 413, `{"error":{"message":"prompt is too long"}}`, true},
		{"another 400", 400, `{"error":{"message":"messages.1: tool_use ids must be unique"}}`, false},
		{"the same words under another status", 500, `{"error":{"message":"prompt is too long"}}`, false},
		{"rate limit", 429, `{"error":{"message":"maximum context length"}}`, false},
		{"empty body", 400, "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isContextOverflow(tc.status, tc.body); got != tc.want {
				t.Fatalf("isContextOverflow(%d, %q) = %v, want %v", tc.status, tc.body, got, tc.want)
			}
		})
	}
}

func TestStatusErrorKeepsItsText(t *testing.T) {
	err := newStatusError("Anthropic API error", 400, `{"error":{"message":"prompt is too long"}}`)
	if got := err.Error(); got != `Anthropic API error (400): {"error":{"message":"prompt is too long"}}` {
		t.Fatalf("text changed: %q", got)
	}
	if err := newStatusError("OpenAI API error", 502, ""); err.Error() != "OpenAI API error (502)." {
		t.Fatalf("text changed: %q", err.Error())
	}
	long := newStatusError("OpenAI API error", 500, strings.Repeat("x", 5000)).Error()
	if n := len([]rune(long)); n > len("OpenAI API error (500): ")+600 {
		t.Fatalf("the message is %d characters; the body must be clipped as before", n)
	}
	// An overflow that sits past the clipped part of the body is still found.
	far := `{"error":{"message":"` + strings.Repeat("x", 3000) + ` prompt is too long"}}`
	if !errors.Is(newStatusError("Anthropic API error", 400, far), types.ErrContextOverflow) {
		t.Fatal("classification must look at the whole body, not the clipped message")
	}
}

// Each adapter turns a refusal for a too-large prompt into an error that says so, and a different refusal into one
// that does not.
func TestAdaptersReportContextOverflow(t *testing.T) {
	req := types.TurnRequest{
		Model:    "m",
		Messages: []types.Message{{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}}},
	}
	adapters := []struct {
		name  string
		build func(url string) types.Provider
		body  string
	}{
		{"anthropic", func(u string) types.Provider { return NewAnthropicProvider(AnthropicOptions{APIKey: "k", BaseURL: u}) },
			`{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 215000 tokens > 200000 maximum"}}`},
		{"openai", func(u string) types.Provider { return NewOpenAIProvider(OpenAIOptions{APIKey: "k", BaseURL: u}) },
			`{"error":{"message":"maximum context length is 8192 tokens","code":"context_length_exceeded"}}`},
		{"openai-responses", func(u string) types.Provider {
			return NewOpenAIResponsesProvider(OpenAIResponsesOptions{APIKey: "k", BaseURL: u})
		},
			`{"error":{"message":"Your input exceeds the context window of this model.","code":"context_length_exceeded"}}`},
		{"google", func(u string) types.Provider {
			return NewGoogleProvider(GoogleOptions{APIKey: "k", BaseURL: u + "/v1beta"})
		},
			`{"error":{"code":400,"message":"The input token count (2000000) exceeds the maximum number of tokens allowed (1048576).","status":"INVALID_ARGUMENT"}}`},
	}
	for _, a := range adapters {
		t.Run(a.name, func(t *testing.T) {
			body := a.body
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()
			p := a.build(srv.URL)

			_, err := p.RunTurn(context.Background(), req, func(types.StreamEvent) {})
			if err == nil || !errors.Is(err, types.ErrContextOverflow) {
				t.Fatalf("an overflow answer is not reported as one: %v", err)
			}
			if !strings.Contains(err.Error(), "(400)") {
				t.Fatalf("the error text lost its status: %q", err.Error())
			}

			body = `{"error":{"message":"invalid api key"}}`
			_, err = p.RunTurn(context.Background(), req, func(types.StreamEvent) {})
			if err == nil || errors.Is(err, types.ErrContextOverflow) {
				t.Fatalf("another refusal must not read as an overflow: %v", err)
			}
		})
	}
}

func TestStreamedErrorsReportContextOverflow(t *testing.T) {
	req := types.TurnRequest{
		Model:    "m",
		Messages: []types.Message{{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}}},
	}
	cases := []struct {
		name  string
		build func(url string) types.Provider
		event string
	}{
		{"responses failed", func(u string) types.Provider {
			return NewOpenAIResponsesProvider(OpenAIResponsesOptions{APIKey: "k", BaseURL: u})
		},
			`{"type":"response.failed","response":{"status":"failed","error":{"code":"context_length_exceeded","message":"Your input exceeds the context window of this model."}}}`},
		{"chat completions", func(u string) types.Provider { return NewOpenAIProvider(OpenAIOptions{APIKey: "k", BaseURL: u}) },
			`{"error":{"code":"context_length_exceeded","message":"too many tokens"}}`},
		{"anthropic", func(u string) types.Provider { return NewAnthropicProvider(AnthropicOptions{APIKey: "k", BaseURL: u}) },
			`{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 215000 tokens > 200000 maximum"}}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(formatAnthropicSSE(c.event)))
			}))
			defer srv.Close()
			_, err := c.build(srv.URL).RunTurn(context.Background(), req, func(types.StreamEvent) {})
			if err == nil || !errors.Is(err, types.ErrContextOverflow) {
				t.Fatalf("a streamed overflow is not reported as one: %v", err)
			}
		})
	}
}

func TestAnthropicWindowExceededStopIsATruncatedOutput(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, ev := range []string{
			`{"type":"message_start","message":{"usage":{"input_tokens":1}}}`,
			`{"type":"message_delta","delta":{"stop_reason":"model_context_window_exceeded"},"usage":{"output_tokens":1}}`,
			`{"type":"message_stop"}`,
		} {
			_, _ = w.Write([]byte(formatAnthropicSSE(ev)))
		}
	}))
	defer srv.Close()

	p := NewAnthropicProvider(AnthropicOptions{APIKey: "k", BaseURL: srv.URL})
	res, err := p.RunTurn(context.Background(), types.TurnRequest{
		Model:    "claude-x",
		Messages: []types.Message{{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}}},
	}, func(types.StreamEvent) {})
	if err != nil {
		t.Fatal(err)
	}
	if res.StopReason != types.StopReasonMaxTokens {
		t.Fatalf("stop reason = %q, want %q", res.StopReason, types.StopReasonMaxTokens)
	}
}
