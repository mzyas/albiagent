package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mzyas/albiagent/runtime/pkg/llm"
)

func TestAnthropicGenerateAndToolMergeAndCache(t *testing.T) {
	var seenBody map[string]any
	var seenBeta string
	var seenKey string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenBeta = r.Header.Get("anthropic-beta")
		seenKey = r.Header.Get("X-Api-Key")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &seenBody)

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"id":"msg_1",
			"type":"message",
			"role":"assistant",
			"model":"claude-sonnet-4-5",
			"stop_reason":"tool_use",
			"content":[
				{"type":"thinking","thinking":"ponder","signature":"sig_abc"},
				{"type":"text","text":"calling tool"},
				{"type":"tool_use","id":"toolu_1","name":"read","input":{"path":"a.go"}}
			],
			"usage":{"input_tokens":20,"cache_creation_input_tokens":30,"cache_read_input_tokens":50,"output_tokens":12}
		}`)
	}))
	defer srv.Close()

	p := New(Config{
		APIKey:  "sk-ant-test",
		BaseURL: srv.URL,
	})

	resp, err := p.Generate(context.Background(), &llm.Request{
		Model:  "claude-sonnet-4-5",
		System: "sys prompt",
		Tools: []llm.ToolDef{{
			Name:        "read",
			Description: "read file",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`),
		}},
		Messages: []llm.Message{
			{Role: llm.RoleUser, Parts: []llm.Part{{Kind: llm.PartText, Text: "go"}}},
			{Role: llm.RoleAssistant, Parts: []llm.Part{
				{Kind: llm.PartThinking, Text: "prev", Signature: "sig_prev"},
				{Kind: llm.PartToolCall, ToolCallID: "t1", ToolName: "a", ToolArgs: json.RawMessage(`{}`)},
				{Kind: llm.PartToolCall, ToolCallID: "t2", ToolName: "b", ToolArgs: json.RawMessage(`{}`)},
			}},
			// Consecutive RoleTool messages must be merged into one Anthropic user message.
			{Role: llm.RoleTool, Parts: []llm.Part{{Kind: llm.PartToolResult, ToolCallID: "t1", ToolOutput: "out1"}}},
			{Role: llm.RoleTool, Parts: []llm.Part{{Kind: llm.PartToolResult, ToolCallID: "t2", ToolOutput: "out2", IsError: true}}},
		},
		Extra: map[string]any{
			"cache_control":         true,
			"cache_ttl":             "1h",
			"eager_input_streaming": true,
			"anthropic_beta":        "server-side-fallback-2026-07-01",
			"thinking":              map[string]any{"type": "adaptive"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if seenKey != "sk-ant-test" || seenBeta != "server-side-fallback-2026-07-01" {
		t.Fatalf("unexpected headers: key=%q beta=%q", seenKey, seenBeta)
	}
	msgs, ok := seenBody["messages"].([]any)
	if !ok || len(msgs) != 3 {
		t.Fatalf("expected 3 coalesced messages (user, assistant, merged user), got %#v", seenBody["messages"])
	}
	mergedUser := msgs[2].(map[string]any)
	if mergedUser["role"] != "user" || len(mergedUser["content"].([]any)) != 2 {
		t.Fatalf("expected 2 merged tool_result blocks in single user message, got %#v", mergedUser)
	}
	assistant := msgs[1].(map[string]any)["content"].([]any)
	if assistant[0].(map[string]any)["signature"] != "sig_prev" {
		t.Fatalf("expected thinking signature preserved: %#v", assistant[0])
	}
	sys := seenBody["system"].([]any)[0].(map[string]any)
	cc := sys["cache_control"].(map[string]any)
	if cc["type"] != "ephemeral" || cc["ttl"] != "1h" {
		t.Fatalf("unexpected system cache_control: %#v", cc)
	}
	if resp.Usage.InputTokens != 50 || resp.Usage.CachedTokens == nil || *resp.Usage.CachedTokens != 50 || resp.Usage.OutputTokens != 12 {
		t.Fatalf("unexpected usage: %+v", resp.Usage)
	}
	if resp.StopReason != llm.StopToolUse || len(resp.Message.Parts) != 3 || resp.Message.Parts[0].Signature != "sig_abc" {
		t.Fatalf("unexpected response: %+v", resp)
	}
}

func writeAnthropicSSE(w io.Writer, events ...struct {
	event string
	data  string
}) {
	for _, ev := range events {
		_, _ = io.WriteString(w, "event: "+ev.event+"\ndata: "+ev.data+"\n\n")
	}
}

func TestAnthropicStreamAndErrorClassification(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		writeAnthropicSSE(w,
			struct{ event, data string }{"message_start", `{"type":"message_start","message":{"usage":{"input_tokens":5,"cache_creation_input_tokens":55,"cache_read_input_tokens":40}}}`},
			struct{ event, data string }{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`},
			struct{ event, data string }{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hmm"}}`},
			struct{ event, data string }{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig_stream"}}`},
			struct{ event, data string }{"content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`},
			struct{ event, data string }{"content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"hi"}}`},
			struct{ event, data string }{"content_block_start", `{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"tu_1","name":"ls"}}`},
			struct{ event, data string }{"content_block_delta", `{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"p\":\".\"}"}}`},
			struct{ event, data string }{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`},
			struct{ event, data string }{"message_stop", `{"type":"message_stop"}`},
		)
	}))
	defer srv.Close()

	p := New(Config{APIKey: "k", BaseURL: srv.URL})
	var events []llm.StreamEvent
	for ev, err := range p.Stream(context.Background(), &llm.Request{
		Model:    "claude-x",
		Messages: []llm.Message{{Role: llm.RoleUser, Parts: []llm.Part{{Kind: llm.PartText, Text: "go"}}}},
	}) {
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, ev)
	}
	if len(events) != 4 {
		t.Fatalf("expected thinking, text, tool_call, done; got %d: %+v", len(events), events)
	}
	done := events[3]
	if done.Usage.InputTokens != 60 || done.Usage.CachedTokens == nil || *done.Usage.CachedTokens != 40 || done.Usage.OutputTokens != 9 {
		t.Fatalf("unexpected usage: %+v", done.Usage)
	}
	if done.Message == nil || len(done.Message.Parts) != 3 || done.Message.Parts[0].Signature != "sig_stream" {
		t.Fatalf("missing signature in final parts: %+v", done.Message)
	}
}

func TestAnthropicEnvIsolationAndStreamError(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-env-leak")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "bearer-env-leak")

	var sawKey, sawAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawKey = r.Header.Get("X-Api-Key")
		sawAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"invalid_request_error\",\"message\":\"prompt is too long: 220000 > 200000\"}}\n\n")
	}))
	defer srv.Close()

	p := New(Config{NoAuth: true, BaseURL: srv.URL})
	var gotErr error
	for _, err := range p.Stream(context.Background(), &llm.Request{
		Model:    "claude-x",
		Messages: []llm.Message{{Role: llm.RoleUser, Parts: []llm.Part{{Kind: llm.PartText, Text: "hi"}}}},
	}) {
		gotErr = err
	}
	if sawKey != "" || sawAuth != "" {
		t.Fatalf("env credentials leaked: key=%q auth=%q", sawKey, sawAuth)
	}
	if llmErr, ok := errors.AsType[*llm.Error](gotErr); !ok || llmErr.Kind != llm.ErrContextLength {
		t.Fatalf("expected ErrContextLength, got %v", gotErr)
	}
}

func TestAnthropicStreamEmitsContentBlockStartInitialChunksAndSignature(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		writeAnthropicSSE(w,
			struct{ event, data string }{"message_start", `{"type":"message_start","message":{"usage":{"input_tokens":3}}}`},
			struct{ event, data string }{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"first ","signature":"sig_start"}}`},
			struct{ event, data string }{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"thought"}}`},
			struct{ event, data string }{"content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":"hello "}}`},
			struct{ event, data string }{"content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"world"}}`},
			struct{ event, data string }{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":4}}`},
			struct{ event, data string }{"message_stop", `{"type":"message_stop"}`},
		)
	}))
	defer srv.Close()

	p := New(Config{APIKey: "k", BaseURL: srv.URL})
	var thinkingDeltas []string
	var textDeltas []string
	var done *llm.StreamEvent
	for ev, err := range p.Stream(context.Background(), &llm.Request{
		Model:    "claude-x",
		Messages: []llm.Message{{Role: llm.RoleUser, Parts: []llm.Part{{Kind: llm.PartText, Text: "go"}}}},
	}) {
		if err != nil {
			t.Fatal(err)
		}
		switch ev.Type {
		case llm.EventThinkingDelta:
			thinkingDeltas = append(thinkingDeltas, ev.Delta)
		case llm.EventTextDelta:
			textDeltas = append(textDeltas, ev.Delta)
		case llm.EventDone:
			cp := ev
			done = &cp
		}
	}
	if len(thinkingDeltas) != 2 || thinkingDeltas[0] != "first " || thinkingDeltas[1] != "thought" {
		t.Fatalf("thinking deltas = %#v, want [\"first \", \"thought\"]", thinkingDeltas)
	}
	if len(textDeltas) != 2 || textDeltas[0] != "hello " || textDeltas[1] != "world" {
		t.Fatalf("text deltas = %#v, want [\"hello \", \"world\"]", textDeltas)
	}
	if done == nil || done.Message == nil || len(done.Message.Parts) != 2 {
		t.Fatalf("unexpected done event: %+v", done)
	}
	if got := done.Message.Parts[0]; got.Kind != llm.PartThinking || got.Text != "first thought" || got.Signature != "sig_start" {
		t.Fatalf("unexpected thinking part: %+v", got)
	}
	if got := done.Message.Parts[1]; got.Kind != llm.PartText || got.Text != "hello world" {
		t.Fatalf("unexpected text part: %+v", got)
	}
}

func TestAnthropicNonStreamingTimeout(t *testing.T) {
	ctxLong, cancelLong := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancelLong()
	if got := nonStreamingTimeout(ctxLong, 5*time.Minute); got <= 20*time.Minute {
		t.Fatalf("caller context deadline should win over default/client timeout, got %v", got)
	}

	ctxExpired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()
	if got := nonStreamingTimeout(ctxExpired, 20*time.Minute); got != time.Millisecond {
		t.Fatalf("expired context timeout = %v, want 1ms", got)
	}

	if got := nonStreamingTimeout(context.Background(), 20*time.Minute); got != 20*time.Minute {
		t.Fatalf("clientTimeout = %v, want 20m", got)
	}
	if got := nonStreamingTimeout(context.Background(), 0); got != defaultGenerateTimeout {
		t.Fatalf("fallback timeout = %v, want %v", got, defaultGenerateTimeout)
	}
}
