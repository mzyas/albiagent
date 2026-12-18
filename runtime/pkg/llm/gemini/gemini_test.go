package gemini

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/pkg/llm"
)

func TestGeminiGenerateAndJSONSchemaAndEscapeHatch(t *testing.T) {
	var seenBody map[string]any
	var seenKey string
	var seenPath string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenKey = r.Header.Get("x-goog-api-key")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &seenBody)

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"candidates":[{
				"finishReason":"STOP",
				"content":{"role":"model","parts":[
					{"thought":true,"text":"thinking"},
					{"text":"answer","thoughtSignature":"c2ln"},
					{"functionCall":{"id":"gc_1","name":"ls","args":{"dir":"."}}}
				]}
			}],
			"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":6,"thoughtsTokenCount":4,"cachedContentTokenCount":60}
		}`)
	}))
	defer srv.Close()

	p := New(Config{
		APIKey:  "gkey",
		BaseURL: srv.URL + "/v1beta",
	})

	resp, err := p.Generate(context.Background(), &llm.Request{
		Model:  "gemini-2.5-pro",
		System: "sys prompt",
		Tools: []llm.ToolDef{{
			Name:        "ls",
			Description: "list files",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"dir":{"type":"string"}},"additionalProperties":false}`),
		}},
		Messages: []llm.Message{
			{Role: llm.RoleUser, Parts: []llm.Part{{Kind: llm.PartText, Text: "hi"}}},
			{Role: llm.RoleAssistant, Parts: []llm.Part{
				{Kind: llm.PartToolCall, ToolCallID: "c1", ToolName: "ls", ToolArgs: json.RawMessage(`{"dir":"."}`), Signature: base64.StdEncoding.EncodeToString([]byte("prev"))},
			}},
			{Role: llm.RoleTool, Parts: []llm.Part{
				{Kind: llm.PartToolResult, ToolCallID: "c1", ToolName: "ls", ToolOutput: "a.go"},
			}},
		},
		Extra: map[string]any{
			"google_search":   true,
			"thinking_config": map[string]any{"includeThoughts": true, "thinkingBudget": 1024},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if seenKey != "gkey" || !strings.HasSuffix(seenPath, "/v1beta/models/gemini-2.5-pro:generateContent") {
		t.Fatalf("unexpected request: key=%q path=%q", seenKey, seenPath)
	}
	tools, ok := seenBody["tools"].([]any)
	if !ok || len(tools) != 2 {
		t.Fatalf("expected functionDeclarations + googleSearch tools, got %#v", seenBody["tools"])
	}
	decls := tools[0].(map[string]any)["functionDeclarations"].([]any)
	schema := decls[0].(map[string]any)["parametersJsonSchema"].(map[string]any)
	if schema["additionalProperties"] != false {
		t.Fatalf("expected raw JSON schema passthrough, got %#v", schema)
	}
	if resp.StopReason != llm.StopToolUse || resp.Usage.InputTokens != 40 || resp.Usage.CachedTokens == nil || *resp.Usage.CachedTokens != 60 || resp.Usage.OutputTokens != 10 || resp.Usage.ReasoningTokens != 4 {
		t.Fatalf("unexpected response metadata: %+v", resp)
	}
	if len(resp.Message.Parts) != 3 || resp.Message.Parts[1].Signature != "c2ln" || resp.Message.Parts[2].ToolCallID != "gc_1" {
		t.Fatalf("unexpected parts: %+v", resp.Message.Parts)
	}
}

func TestGeminiStreamAndCachedContentStripping(t *testing.T) {
	var seenBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &seenBody)

		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"thought\":true,\"text\":\"hmm\"}]}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ok\",\"thoughtSignature\":\"c2ln\"},{\"functionCall\":{\"name\":\"ls\",\"args\":{\"p\":\".\"}}}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":9,\"candidatesTokenCount\":3,\"thoughtsTokenCount\":2}}\n\n")
	}))
	defer srv.Close()

	p := New(Config{APIKey: "gkey", BaseURL: srv.URL + "/v1beta"})
	var events []llm.StreamEvent
	for ev, err := range p.Stream(context.Background(), &llm.Request{
		Model:  "gemini-2.5-pro",
		System: "sys",
		Tools:  []llm.ToolDef{{Name: "ls", Parameters: json.RawMessage(`{"type":"object"}`)}},
		Messages: []llm.Message{
			{Role: llm.RoleUser, Parts: []llm.Part{{Kind: llm.PartText, Text: "go"}}},
		},
		Extra: map[string]any{
			"cached_content": "cachedContents/cache-1",
		},
	}) {
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, ev)
	}
	if seenBody["cachedContent"] != "cachedContents/cache-1" {
		t.Fatalf("expected cachedContent set: %#v", seenBody)
	}
	if _, has := seenBody["systemInstruction"]; has {
		t.Fatalf("systemInstruction must be stripped with cachedContent")
	}
	if _, has := seenBody["tools"]; has {
		t.Fatalf("tools must be stripped with cachedContent")
	}
	if len(events) != 5 || events[2].Type != llm.EventToolCallStart || events[3].Type != llm.EventToolCall {
		t.Fatalf("expected thinking, text, tool_call_start, tool_call, done; got %d: %+v", len(events), events)
	}
	if events[3].ToolCall.ToolCallID != "gemini_call_1" {
		t.Fatalf("expected fallback tool call ID, got %+v", events[3].ToolCall)
	}
	done := events[4]
	if done.Usage.OutputTokens != 5 || done.Usage.ReasoningTokens != 2 {
		t.Fatalf("unexpected usage: %+v", done.Usage)
	}
	if done.Message == nil || len(done.Message.Parts) != 3 || done.Message.Parts[1].Signature != "c2ln" {
		t.Fatalf("expected signature preserved in streamed Message.Parts symmetrically with Generate, got %+v", done.Message)
	}
}

func TestGeminiEnvIsolationRetryAfterAndBlockedPrompt(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "env-gemini-secret")
	t.Setenv("GOOGLE_API_KEY", "env-google-secret")

	var sawKey string
	callNum := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callNum++
		sawKey = r.Header.Get("x-goog-api-key")
		if callNum == 1 {
			w.Header().Set("Retry-After", "9")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"code":429,"message":"quota exceeded","status":"RESOURCE_EXHAUSTED"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"promptFeedback\":{\"blockReason\":\"SAFETY\"}}\n\n")
	}))
	defer srv.Close()

	p := New(Config{NoAuth: true, BaseURL: srv.URL + "/v1beta"})
	_, err := p.Generate(context.Background(), &llm.Request{
		Model:    "gemini-2.5-pro",
		Messages: []llm.Message{{Role: llm.RoleUser, Parts: []llm.Part{{Kind: llm.PartText, Text: "hi"}}}},
	})
	if sawKey != "" {
		t.Fatalf("env API key leaked: %q", sawKey)
	}
	if llmErr, ok := errors.AsType[*llm.Error](err); !ok || llmErr.Kind != llm.ErrRateLimit || llmErr.Status != 429 || llmErr.RetryAfter.Seconds() != 9 {
		t.Fatalf("unexpected llm.Error: %v", err)
	}

	var doneCount int
	for ev, sErr := range p.Stream(context.Background(), &llm.Request{
		Model:    "gemini-2.5-pro",
		Messages: []llm.Message{{Role: llm.RoleUser, Parts: []llm.Part{{Kind: llm.PartText, Text: "hi"}}}},
	}) {
		if sErr != nil {
			t.Fatalf("blocked prompt without candidate should complete without error, got %v", sErr)
		}
		if ev.Type == llm.EventDone {
			doneCount++
			if ev.StopReason != llm.StopRefusal {
				t.Fatalf("blocked stream StopReason = %q, want %q", ev.StopReason, llm.StopRefusal)
			}
		}
	}
	if doneCount != 1 {
		t.Fatalf("expected 1 EventDone, got %d", doneCount)
	}
}

func TestGeminiEmptyTextSignaturePartBlockedGenerateAndSnakeCaseThinkingConfig(t *testing.T) {
	t.Run("trailing signature-only text part in Generate and Stream", func(t *testing.T) {
		sig := base64.StdEncoding.EncodeToString([]byte("tail-sig"))
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, ":streamGenerateContent") {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ok\"},{\"text\":\"\",\"thoughtSignature\":\""+sig+"\"}]},\"finishReason\":\"STOP\"}]}\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"candidates":[{"finishReason":"STOP","content":{"role":"model","parts":[{"text":"ok"},{"text":"","thoughtSignature":"`+sig+`"}]}}]}`)
		}))
		defer srv.Close()

		p := New(Config{APIKey: "gkey", BaseURL: srv.URL + "/v1beta"})
		req := &llm.Request{
			Model:    "gemini-2.5-pro",
			Messages: []llm.Message{{Role: llm.RoleUser, Parts: []llm.Part{{Kind: llm.PartText, Text: "hi"}}}},
		}

		resp, err := p.Generate(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.Message.Parts) != 2 || resp.Message.Parts[1].Kind != llm.PartText || resp.Message.Parts[1].Text != "" || resp.Message.Parts[1].Signature != sig {
			t.Fatalf("Generate dropped or altered signature-only PartText: %+v", resp.Message.Parts)
		}

		var deltas []string
		var done *llm.StreamEvent
		for ev, err := range p.Stream(context.Background(), req) {
			if err != nil {
				t.Fatal(err)
			}
			switch ev.Type {
			case llm.EventTextDelta:
				deltas = append(deltas, ev.Delta)
			case llm.EventDone:
				cp := ev
				done = &cp
			}
		}
		if len(deltas) != 1 || deltas[0] != "ok" {
			t.Fatalf("expected single non-empty text delta, got %#v", deltas)
		}
		if done == nil || done.Message == nil || len(done.Message.Parts) != 2 || done.Message.Parts[1].Signature != sig {
			t.Fatalf("Stream dropped or altered signature-only PartText: %+v", done)
		}
	})

	t.Run("Generate blocked prompt maps to StopRefusal", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"promptFeedback":{"blockReason":"SAFETY"}}`)
		}))
		defer srv.Close()

		p := New(Config{APIKey: "gkey", BaseURL: srv.URL + "/v1beta"})
		resp, err := p.Generate(context.Background(), &llm.Request{
			Model:    "gemini-2.5-pro",
			Messages: []llm.Message{{Role: llm.RoleUser, Parts: []llm.Part{{Kind: llm.PartText, Text: "hi"}}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if resp.StopReason != llm.StopRefusal {
			t.Fatalf("Generate StopReason = %q, want %q", resp.StopReason, llm.StopRefusal)
		}
	})

	t.Run("parseThinkingConfig supports snake_case and camelCase", func(t *testing.T) {
		snake := parseThinkingConfig(map[string]any{
			"thinking_config": map[string]any{
				"include_thoughts": true,
				"thinking_budget":  2048,
				"thinking_level":   "high",
			},
		})
		if snake == nil || !snake.IncludeThoughts || snake.ThinkingBudget == nil || *snake.ThinkingBudget != 2048 || snake.ThinkingLevel != "HIGH" {
			t.Fatalf("unexpected snake_case thinking config: %+v", snake)
		}

		camel := parseThinkingConfig(map[string]any{
			"thinking_config": map[string]any{
				"includeThoughts": true,
				"thinkingBudget":  int64(512),
				"thinkingLevel":   "low",
			},
		})
		if camel == nil || !camel.IncludeThoughts || camel.ThinkingBudget == nil || *camel.ThinkingBudget != 512 || camel.ThinkingLevel != "LOW" {
			t.Fatalf("unexpected camelCase thinking config: %+v", camel)
		}
	})
}

func TestGeminiTransportHeadersContextOverflowAndBuildTurns(t *testing.T) {
	t.Run("Config.Headers applies custom headers and nil deletions via transport, and 400 overflow maps directly", func(t *testing.T) {
		var gotCustom, gotUserAgent, gotDeleted string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotCustom = r.Header.Get("X-Custom")
			gotUserAgent = r.Header.Get("User-Agent")
			gotDeleted = r.Header.Get("X-Goog-Api-Client")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"code":400,"message":"The input token count (250000) exceeds the maximum number of tokens allowed (200000).","status":"INVALID_ARGUMENT"}}`)
		}))
		defer srv.Close()

		custom := "yes"
		p := New(Config{
			APIKey:    "gkey",
			BaseURL:   srv.URL + "/v1beta",
			UserAgent: "test-ua/1.0",
			Headers: map[string]*string{
				"X-Custom":          &custom,
				"X-Goog-Api-Client": nil,
			},
		})
		_, err := p.Generate(context.Background(), &llm.Request{
			Model:    "gemini-2.5-pro",
			Messages: []llm.Message{{Role: llm.RoleUser, Parts: []llm.Part{{Kind: llm.PartText, Text: "hi"}}}},
		})
		if gotCustom != "yes" || gotUserAgent != "test-ua/1.0" || gotDeleted != "" {
			t.Fatalf("unexpected headers: custom=%q ua=%q deleted=%q", gotCustom, gotUserAgent, gotDeleted)
		}
		if llmErr, ok := errors.AsType[*llm.Error](err); !ok || llmErr.Kind != llm.ErrContextLength || llmErr.Status != 400 {
			t.Fatalf("expected ErrContextLength(400), got %v", err)
		}
	})

	t.Run("BuildTurns coalesces user/tool turns, skips empty assistant, and resolves ToolName", func(t *testing.T) {
		turns := BuildTurns([]llm.Message{
			{Role: llm.RoleUser, Parts: []llm.Part{{Kind: llm.PartText, Text: "start"}}},
			{Role: llm.RoleAssistant, Parts: nil},
			{Role: llm.RoleUser, Parts: []llm.Part{{Kind: llm.PartText, Text: "cont"}}},
			{Role: llm.RoleAssistant, Parts: []llm.Part{
				{Kind: llm.PartToolCall, ToolCallID: "call_1", ToolName: "read_file", ToolArgs: json.RawMessage(`{"path":"a"}`)},
			}},
			{Role: llm.RoleTool, Parts: []llm.Part{{Kind: llm.PartToolResult, ToolCallID: "call_1", ToolOutput: "ok"}}},
			{Role: llm.RoleUser, Parts: []llm.Part{{Kind: llm.PartText, Text: "follow up"}}},
		})
		if len(turns) != 3 {
			t.Fatalf("expected 3 turns (coalesced user, model call, coalesced tool+user), got %d: %+v", len(turns), turns)
		}
		if len(turns[0].Messages) != 2 || turns[0].Content.Role != "user" || len(turns[0].Content.Parts) != 2 {
			t.Fatalf("empty assistant between users should keep 1 coalesced user turn: %+v", turns[0])
		}
		if len(turns[1].Messages) != 1 || turns[1].Content.Role != "model" {
			t.Fatalf("expected model turn at index 1: %+v", turns[1])
		}
		if len(turns[2].Messages) != 2 || turns[2].Content.Role != "user" || len(turns[2].Content.Parts) != 2 {
			t.Fatalf("expected tool+user coalesced into turn 2: %+v", turns[2])
		}
		fnResp := turns[2].Content.Parts[0].FunctionResponse
		if fnResp == nil || fnResp.Name != "read_file" || fnResp.ID != "call_1" {
			t.Fatalf("expected ToolName resolved from prior tool_call, got %+v", fnResp)
		}
	})
}

// The SDK passes requests through untyped maps, which would round large integers
// in replayed tool arguments.
func TestGeminiReplaysLargeIntegerToolArgs(t *testing.T) {
	var raw string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		raw = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`)
	}))
	defer srv.Close()

	_, err := New(Config{APIKey: "k", BaseURL: srv.URL}).Generate(context.Background(), &llm.Request{
		Model: "gemini-2.5-pro",
		Messages: []llm.Message{
			{Role: llm.RoleUser, Parts: []llm.Part{{Kind: llm.PartText, Text: "go"}}},
			{Role: llm.RoleAssistant, Parts: []llm.Part{
				{Kind: llm.PartText, Text: "calling"},
				{Kind: llm.PartToolCall, ToolCallID: "t1", ToolName: "a", ToolArgs: json.RawMessage(`{"id":9007199254740993,"ratio":1.50}`)},
				{Kind: llm.PartToolCall, ToolCallID: "t2", ToolName: "a", ToolArgs: json.RawMessage(`{"nested":{"n":[12345678901234567890]}}`)},
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"id":9007199254740993`, `"ratio":1.50`, `"n":[12345678901234567890]`} {
		if !strings.Contains(raw, want) {
			t.Errorf("request lacks %s\nbody: %s", want, raw)
		}
	}
}
