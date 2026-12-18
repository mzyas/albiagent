package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/internal/vault"
)

func TestNormalizeHistoryCollisionsAndOrdering(t *testing.T) {
	id1 := "bad/id!part" + strings.Repeat("a", 50)
	id2 := "bad@id#part" + strings.Repeat("a", 50)
	msgs := []types.Message{
		{
			Role: "assistant",
			Content: []types.ContentPart{
				{Type: "text", Text: "   "},
				{Type: "tool_call", ID: id1, Name: "t1", Input: json.RawMessage(`{}`)},
				{Type: "tool_call", ID: id2, Name: "t2", Input: json.RawMessage(`{}`)},
			},
		},
		{
			Role: "user",
			Content: []types.ContentPart{
				{Type: "text", Text: "follow"},
				{Type: "tool_result", CallID: id2, Content: "r2"},
			},
		},
		{
			Role:    "user",
			Content: []types.ContentPart{{Type: "tool_result", CallID: "stray", Content: "drop-me"}},
		},
	}

	norm := NormalizeHistory(msgs, HistoryTarget{Provider: "openai", Model: "gpt-5", API: "openai-completions"}, 40)
	if len(norm) != 2 {
		t.Fatalf("expected 2 messages (orphan user dropped), got %d", len(norm))
	}
	c1 := norm[0].Content[0].ID
	c2 := norm[0].Content[1].ID
	if len(c1) != 40 || len(c2) != 40 || c1 == c2 || !strings.HasSuffix(c2, "_2") {
		t.Fatalf("unexpected sanitized collision IDs: c1=%q c2=%q", c1, c2)
	}
	// Results placed first in pending call order: c1 (synthesized missing), c2 (mapped r2), then text "follow"
	userParts := norm[1].Content
	if len(userParts) != 3 ||
		userParts[0].Type != "tool_result" || userParts[0].CallID != c1 || userParts[0].Content != MissingResultText ||
		userParts[1].Type != "tool_result" || userParts[1].CallID != c2 || userParts[1].Content != "r2" ||
		userParts[2].Type != "text" || userParts[2].Text != "follow" {
		t.Fatalf("unexpected normalized user parts: %+v", userParts)
	}
}

func TestValidateImagePartRules(t *testing.T) {
	if _, reason, ok := ValidateImagePart("image/svg+xml", "PHN2Zz4="); ok || !strings.Contains(reason, "unsupported MIME") {
		t.Fatalf("expected SVG rejection, got ok=%v reason=%q", ok, reason)
	}
	if _, reason, ok := ValidateImagePart("image/png", "https://evil.example/a.png"); ok || !strings.Contains(reason, "remote URLs") {
		t.Fatalf("expected URL rejection, got ok=%v reason=%q", ok, reason)
	}
	if _, reason, ok := ValidateImagePart("image/png", "data:image/png;base64,AAAA"); ok || !strings.Contains(reason, "data URIs") {
		t.Fatalf("expected data URI rejection, got ok=%v reason=%q", ok, reason)
	}
	huge := base64.StdEncoding.EncodeToString(make([]byte, MaxImageBytes+1))
	if _, reason, ok := ValidateImagePart("image/png", huge); ok || !strings.Contains(reason, "exceeds") {
		t.Fatalf("expected oversize rejection, got ok=%v reason=%q", ok, reason)
	}
	img, _, ok := ValidateImagePart("IMAGE/PNG", "iVBORw0KGgo=")
	if !ok || img.MimeType != "image/png" {
		t.Fatalf("expected valid png accepted, got ok=%v img=%+v", ok, img)
	}
}

func TestParseSSEHugeLineAndCancel(t *testing.T) {
	bigText := strings.Repeat("a", 150*1024)
	stream := fmt.Sprintf(": keepalive\n\ndata: {\"text\":%q}\n\ndata: [DONE]\n\n", bigText)
	var events []string
	err := ParseSSEData(context.Background(), strings.NewReader(stream), DefaultMaxSSEEventBytes, func(_ string, data string) error {
		events = append(events, data)
		return nil
	})
	if err != nil || len(events) != 2 || !strings.Contains(events[0], bigText) {
		t.Fatalf("expected large SSE line parsed cleanly, err=%v len=%d", err, len(events))
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := ParseSSEData(ctx, strings.NewReader(stream), DefaultMaxSSEEventBytes, func(string, string) error { return nil }); err == nil {
		t.Fatalf("expected canceled context error")
	}
}

func TestAnthropicProviderStreamingAndAuthHeaders(t *testing.T) {
	var seenHeaders http.Header
	var seenPath string
	var seenBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenHeaders = r.Header.Clone()
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &seenBody)

		w.Header().Set("content-type", "text/event-stream")
		flusher := w.(http.Flusher)
		chunks := []string{
			`event: message_start` + "\n" + `data: {"type":"message_start","message":{"usage":{"input_tokens":10,"cache_read_input_tokens":4}}}` + "\n\n",
			`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}` + "\n\n",
			`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"ponder"}}` + "\n\n",
			`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig_123"}}` + "\n\n",
			`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}` + "\n\n",
			`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Hello"}}` + "\n\n",
			`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"tu_1","name":"read"}}` + "\n\n",
			`event: content_block_delta` + "\n" + `data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"p\":\"a\"}"}}` + "\n\n",
			`event: message_delta` + "\n" + `data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":7}}` + "\n\n",
			`event: message_stop` + "\n" + `data: {"type":"message_stop"}` + "\n\n",
		}
		for _, c := range chunks {
			_, _ = io.WriteString(w, c)
			flusher.Flush()
		}
	}))
	defer srv.Close()

	custom := "yes"
	p := NewAnthropicProvider(AnthropicOptions{
		APIKey:  "sk-ant-secret",
		BaseURL: srv.URL,
		Headers: types.ProviderHeaders{"x-custom": &custom, "anthropic-beta": nil},
	})
	var deltas []types.StreamEvent
	res, err := p.RunTurn(context.Background(), types.TurnRequest{
		Model:    "claude-opus-5-5",
		System:   "sys",
		Messages: []types.Message{{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}}},
	}, func(ev types.StreamEvent) { deltas = append(deltas, ev) })
	if err != nil {
		t.Fatal(err)
	}
	if seenPath != "/v1/messages" {
		t.Fatalf("unexpected path %q", seenPath)
	}
	if seenHeaders.Get("x-api-key") != "sk-ant-secret" || seenHeaders.Get("x-custom") != "yes" || seenHeaders.Get("anthropic-beta") != "" {
		t.Fatalf("unexpected headers: %+v", seenHeaders)
	}
	if _, hasBetasInBody := seenBody["betas"]; hasBetasInBody {
		t.Fatalf("betas should not be in body")
	}
	if res.StopReason != types.StopReasonToolUse || res.Usage.InputTokens != 10 || res.Usage.OutputTokens != 7 || *res.Usage.CacheReadTokens != 4 {
		t.Fatalf("unexpected TurnResult: %+v", res)
	}
	if len(deltas) != 3 || deltas[0].Type != types.StreamReasoningDelta || deltas[1].Type != types.StreamTextDelta || deltas[2].Type != types.StreamToolCallStart {
		t.Fatalf("unexpected stream deltas: %+v", deltas)
	}
	if res.Message.Native == nil || !strings.Contains(string(res.Message.Native.Payload), "sig_123") {
		t.Fatalf("expected thinking signature preserved in native payload: %+v", res.Message.Native)
	}
}

func TestOpenAICompletionsStreamingAndNullContent(t *testing.T) {
	var secondWire map[string]any
	hit := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit++
		if r.URL.Path != "/v1/chat/completions" || r.URL.Query().Get("api-version") != "2026-01" {
			t.Fatalf("unexpected URL: %s", r.URL.String())
		}
		if r.Header.Get("authorization") != "" {
			t.Fatalf("expected no authorization for auth=none")
		}
		rawBody, _ := io.ReadAll(r.Body)
		if hit == 2 {
			_ = json.Unmarshal(rawBody, &secondWire)
		}
		w.Header().Set("content-type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"think\",\"content\":\"ok\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"function\":{\"name\":\"ls\",\"arguments\":\"{\\\"d\\\":\"}}]}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"arguments\":\"\\\".\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":3,\"prompt_tokens_details\":{\"cached_tokens\":2}}}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	reqNonNull := true
	p := NewOpenAIProvider(OpenAIOptions{
		Auth:    types.AuthModeNone,
		BaseURL: srv.URL + "/v1?api-version=2026-01",
		Compat:  OpenAICompletionsCompat{RequiresNonNullAssistantContent: &reqNonNull},
	})
	var deltas []types.StreamEvent
	res, err := p.RunTurn(context.Background(), types.TurnRequest{
		Model:    "gpt-5",
		System:   "sys",
		Messages: []types.Message{{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "go"}}}},
	}, func(ev types.StreamEvent) { deltas = append(deltas, ev) })
	if err != nil {
		t.Fatal(err)
	}
	if len(deltas) != 3 || deltas[2].Type != types.StreamToolCallStart || res.StopReason != types.StopReasonToolUse || len(res.Message.Content) != 2 {
		t.Fatalf("unexpected OpenAI result: deltas=%+v res=%+v", deltas, res)
	}
	if string(res.Message.Content[1].Input) != `{"d":"."}` {
		t.Fatalf("unexpected tool input: %s", res.Message.Content[1].Input)
	}

	// Verify non-null assistant content emitted for tool-call-only assistant message on second turn.
	_, err = p.RunTurn(context.Background(), types.TurnRequest{
		Model:  "gpt-5",
		System: "sys",
		Messages: []types.Message{
			{Role: "assistant", Content: []types.ContentPart{{Type: "tool_call", ID: "c1", Name: "ls", Input: json.RawMessage(`{}`)}}},
			{Role: "user", Content: []types.ContentPart{{Type: "tool_result", CallID: "c1", Content: "ok"}}},
		},
	}, func(types.StreamEvent) {})
	if err != nil {
		t.Fatal(err)
	}
	msgs, ok := secondWire["messages"].([]any)
	if !ok || len(msgs) < 2 {
		t.Fatalf("unexpected second turn messages: %#v", secondWire["messages"])
	}
	asstMsg := msgs[1].(map[string]any)
	if contentVal, hasContent := asstMsg["content"]; !hasContent || contentVal != "" {
		t.Fatalf("expected non-null empty string content in tool-call-only assistant message, got %#v", asstMsg)
	}
}

func TestOpenAIResponsesAndGoogleStreaming(t *testing.T) {
	// 1. OpenAI Responses
	respSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		w.Header().Set("content-type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.reasoning_summary_text.delta\",\"delta\":\"sum\"}\n\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.output_item.added\",\"item\":{\"type\":\"message\",\"id\":\"m1\"}}\n\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.output_item.added\",\"item\":{\"type\":\"function_call\",\"id\":\"f1\",\"name\":\"ls\"}}\n\n")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"reasoning\",\"id\":\"r1\"},{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"hi\"}]}],\"usage\":{\"input_tokens\":8,\"output_tokens\":2}}}\n\n")
	}))
	defer respSrv.Close()

	rp := NewOpenAIResponsesProvider(OpenAIResponsesOptions{APIKey: "k", BaseURL: respSrv.URL + "/v1"})
	var rDeltas []types.StreamEvent
	resR, err := rp.RunTurn(context.Background(), types.TurnRequest{
		Model:    "gpt-5",
		System:   "sys",
		Messages: []types.Message{{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}}},
	}, func(ev types.StreamEvent) { rDeltas = append(rDeltas, ev) })
	if len(rDeltas) != 3 || rDeltas[2].Type != types.StreamToolCallStart {
		t.Fatalf("want reasoning, text and the start of the tool call, got %+v", rDeltas)
	}
	if err != nil || resR.StopReason != types.StopReasonEndTurn || resR.Message.Native == nil {
		t.Fatalf("unexpected responses result: res=%+v err=%v", resR, err)
	}

	// 2. Google Generative AI
	var secondGoogleBody map[string]any
	gHit := 0
	googSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gHit++
		rawBody, _ := io.ReadAll(r.Body)
		if gHit == 2 {
			_ = json.Unmarshal(rawBody, &secondGoogleBody)
		}
		if r.Header.Get("x-goog-api-key") != "gkey" {
			t.Fatalf("missing x-goog-api-key header")
		}
		if r.URL.Query().Get("alt") != "sse" || r.URL.Query().Get("version") != "v1" {
			t.Fatalf("unexpected google URL: %s", r.URL.String())
		}
		w.Header().Set("content-type", "text/event-stream")
		if gHit == 1 {
			_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"thought\":true,\"text\":\"hmm\"}]}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ans\",\"thoughtSignature\":\"c2ln\"},{\"functionCall\":{\"name\":\"ls\",\"args\":{\"p\":\".\"}}}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":9,\"candidatesTokenCount\":3,\"thoughtsTokenCount\":2}}\n\n")
			return
		}
		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"done\"}]},\"finishReason\":\"STOP\"}]}\n\n")
	}))
	defer googSrv.Close()

	gp := NewGoogleProvider(GoogleOptions{APIKey: "gkey", BaseURL: googSrv.URL + "/v1beta?version=v1"})
	var gDeltas []types.StreamEvent
	resG, err := gp.RunTurn(context.Background(), types.TurnRequest{
		Model:    "gemini-2.5-pro",
		System:   "sys",
		Messages: []types.Message{{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}}},
	}, func(ev types.StreamEvent) { gDeltas = append(gDeltas, ev) })
	if err != nil {
		t.Fatal(err)
	}
	if resG.StopReason != types.StopReasonToolUse || resG.Usage.OutputTokens != 5 || len(gDeltas) != 3 || gDeltas[2].Type != types.StreamToolCallStart {
		t.Fatalf("unexpected google result: res=%+v deltas=%+v", resG, gDeltas)
	}
	// Follow-up google turn replays native thoughtSignature and passes both ID and Name on functionResponse.
	_, err = gp.RunTurn(context.Background(), types.TurnRequest{
		Model:  "gemini-2.5-pro",
		System: "sys",
		Messages: []types.Message{
			{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}},
			resG.Message,
			{Role: "user", Content: []types.ContentPart{{Type: "tool_result", CallID: "gemini_call_1", Content: "ok"}}},
		},
	}, func(types.StreamEvent) {})
	if err != nil {
		t.Fatal(err)
	}
	contents := secondGoogleBody["contents"].([]any)
	modelParts := contents[1].(map[string]any)["parts"].([]any)
	if modelParts[1].(map[string]any)["thoughtSignature"] != "c2ln" {
		t.Fatalf("expected thoughtSignature c2ln replayed natively, got %+v", modelParts[1])
	}
	fnResp := contents[2].(map[string]any)["parts"].([]any)[0].(map[string]any)["functionResponse"].(map[string]any)
	if fnResp["name"] != "ls" || fnResp["id"] != "gemini_call_1" {
		t.Fatalf("expected functionResponse with name and id, got %+v", fnResp)
	}
}

func TestVaultRegistryUnconfiguredAndRedacting(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	prot := vault.NewMemoryKeyProtector(true)
	vs, _ := vault.Open(ctx, vault.VaultStoreOptions{Dir: dir, Protector: prot})
	cfg := vault.OpenProviderConfig(vault.ProviderConfigStoreOptions{Dir: dir})

	reg := CreateVaultRegistry(vs, nil, cfg)
	anth, err := reg.Get("anthropic")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := anth.RunTurn(ctx, types.TurnRequest{}, func(types.StreamEvent) {}); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("expected UnconfiguredProvider error, got %v", err)
	}

	_ = vs.Initialize(ctx, nil)
	secret := "sk-ant-super-secret-value-9999"
	_ = vs.UpdateProvider(ctx, "anthropic", vault.ProviderPatch{APIKey: &secret})

	reg2 := CreateVaultRegistry(vs, map[string]ProviderFactory{
		"anthropic": func(c ResolvedProviderConfig) types.Provider {
			return NewScriptedProvider([]ScriptStep{{Err: fmt.Errorf("failed using %s", c.APIKey)}}, c.ID)
		},
	}, cfg)
	anth2, _ := reg2.Get("anthropic")
	_, turnErr := anth2.RunTurn(ctx, types.TurnRequest{}, func(types.StreamEvent) {})
	if turnErr == nil || strings.Contains(turnErr.Error(), secret) {
		t.Fatalf("secret leaked in RedactingProvider error: %v", turnErr)
	}
}

func TestThinkingEffortWireMapping(t *testing.T) {
	// 1. "default" leaves wire payloads without reasoning_effort / thinkingLevel / thinkingBudget overrides.
	anthDef := CreateProviderFromConfig(ResolvedProviderConfig{
		ID: "anthropic", API: types.WireAPIAnthropicMessages, Auth: types.AuthModeAPIKey,
		APIKey: "k", BaseURL: types.AnthropicDefaultBaseURL, Model: "claude-opus-5-5",
		ThinkingEffort: "default",
	}).(*AnthropicProvider)
	if c, _, eff := anthDef.effectiveConfig("claude-opus-5-5"); c.ThinkingMode != "" || eff != "high" {
		t.Fatalf("anthropic default: expected empty compat mode and default high effort, got mode=%q eff=%q", c.ThinkingMode, eff)
	}
	chatDef := CreateProviderFromConfig(ResolvedProviderConfig{
		ID: "openai", API: types.WireAPIOpenAICompletions, Auth: types.AuthModeAPIKey,
		APIKey: "k", BaseURL: types.OpenAIDefaultBaseURL, Model: "gpt-5",
		ThinkingEffort: "default",
	}).(*OpenAIProvider)
	if c, _ := chatDef.effectiveCompat("gpt-5"); c.ReasoningEffort != "" {
		t.Fatalf("openai-completions default: expected empty ReasoningEffort, got %q", c.ReasoningEffort)
	}
	respDef := CreateProviderFromConfig(ResolvedProviderConfig{
		ID: "oai-r", API: types.WireAPIOpenAIResponses, Auth: types.AuthModeAPIKey,
		APIKey: "k", BaseURL: types.OpenAIResponsesDefaultBaseURL, Model: "gpt-5",
		ThinkingEffort: "default",
	}).(*OpenAIResponsesProvider)
	if c, _ := respDef.effectiveCompat("gpt-5"); c.ReasoningEffort != "" {
		t.Fatalf("openai-responses default: expected empty ReasoningEffort, got %q", c.ReasoningEffort)
	}
	googDef := CreateProviderFromConfig(ResolvedProviderConfig{
		ID: "google", API: types.WireAPIGoogleGenerativeAI, Auth: types.AuthModeAPIKey,
		APIKey: "k", BaseURL: types.GoogleDefaultBaseURL, Model: "gemini-3.6-flash",
		ThinkingEffort: "default",
	}).(*GoogleProvider)
	if c, _ := googDef.effectiveCompat("gemini-3.6-flash"); c.ThinkingBudget != nil || c.ThinkingLevel != "" {
		t.Fatalf("google default: expected no budget/level override, got %+v", c)
	}

	// 2. OpenAI Completions & Responses: "none" only sends "none" on GPT-5.1+, omitting for gpt-5, gpt-4o, o4-mini, and gateways;
	// "high" sends on reasoning models and omits on non-reasoning models like gpt-4o.
	chatNone := CreateProviderFromConfig(ResolvedProviderConfig{
		ID: "openai", API: types.WireAPIOpenAICompletions, Auth: types.AuthModeAPIKey,
		APIKey: "k", BaseURL: types.OpenAIDefaultBaseURL, Model: "gpt-5",
		ThinkingEffort: "none",
	}).(*OpenAIProvider)
	for _, m := range []string{"mistral-large-latest", "gpt-5", "gpt-4o", "o4-mini"} {
		if c, _ := chatNone.effectiveCompat(m); c.ReasoningEffort != "" {
			t.Fatalf("openai-completions none on %s: expected omitted ReasoningEffort, got %q", m, c.ReasoningEffort)
		}
	}
	if c, _ := chatNone.effectiveCompat("gpt-5.2"); c.ReasoningEffort != "none" {
		t.Fatalf("openai-completions none on gpt-5.2: expected none, got %q", c.ReasoningEffort)
	}

	respNone := CreateProviderFromConfig(ResolvedProviderConfig{
		ID: "oai-r", API: types.WireAPIOpenAIResponses, Auth: types.AuthModeAPIKey,
		APIKey: "k", BaseURL: types.OpenAIResponsesDefaultBaseURL, Model: "gpt-5",
		ThinkingEffort: "none",
	}).(*OpenAIResponsesProvider)
	for _, m := range []string{"mistral-large-latest", "gpt-5", "gpt-4o", "o4-mini"} {
		if c, _ := respNone.effectiveCompat(m); c.ReasoningEffort != "" {
			t.Fatalf("openai-responses none on %s: expected omitted ReasoningEffort, got %q", m, c.ReasoningEffort)
		}
		params := BuildOpenAIResponsesParams(types.TurnRequest{Model: m}, BuildOpenAIResponsesParamsOptions{Compat: func() OpenAIResponsesCompat { c, _ := respNone.effectiveCompat(m); return c }()})
		if _, hasReasoning := params["reasoning"]; hasReasoning {
			t.Fatalf("openai-responses none on %s: unexpected reasoning field in params: %#v", m, params["reasoning"])
		}
	}
	if c, _ := respNone.effectiveCompat("gpt-5.2"); c.ReasoningEffort != "none" {
		t.Fatalf("openai-responses none on gpt-5.2: expected none, got %q", c.ReasoningEffort)
	}

	var chatBodies []map[string]any
	chatSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b map[string]any
		_ = json.Unmarshal(raw, &b)
		chatBodies = append(chatBodies, b)
		w.Header().Set("content-type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer chatSrv.Close()

	chatHigh := CreateProviderFromConfig(ResolvedProviderConfig{
		ID: "openai", API: types.WireAPIOpenAICompletions, Auth: types.AuthModeAPIKey,
		APIKey: "k", BaseURL: chatSrv.URL + "/v1", Model: "gpt-5",
		ThinkingEffort: "high",
	}).(*OpenAIProvider)
	for _, m := range []string{"gpt-5", "gpt-4o"} {
		if _, err := chatHigh.RunTurn(context.Background(), types.TurnRequest{
			Model:    m,
			Messages: []types.Message{{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}}},
		}, func(types.StreamEvent) {}); err != nil {
			t.Fatalf("chatHigh RunTurn(%s) failed: %v", m, err)
		}
	}
	if len(chatBodies) != 2 {
		t.Fatalf("expected 2 chat requests, got %d", len(chatBodies))
	}
	if chatBodies[0]["reasoning_effort"] != "high" {
		t.Fatalf("expected reasoning_effort=high on gpt-5, got %#v", chatBodies[0]["reasoning_effort"])
	}
	if _, has := chatBodies[1]["reasoning_effort"]; has {
		t.Fatalf("expected reasoning_effort omitted on gpt-4o, got %#v", chatBodies[1]["reasoning_effort"])
	}

	// 3. Anthropic: "none" on Sonnet 5.5 sends thinking between_tools without output_config;
	// "xhigh" goes out as xhigh on models whose docs list it and clamps to high on Opus 4.6.
	var anthBodies []map[string]any
	anthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b map[string]any
		_ = json.Unmarshal(raw, &b)
		anthBodies = append(anthBodies, b)
		w.Header().Set("content-type", "text/event-stream")
		_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"model\":\"claude\",\"stop_reason\":null,\"stop_sequence\":null,\"usage\":{\"input_tokens\":1,\"output_tokens\":1}}}\n\n")
		_, _ = io.WriteString(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
		_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n")
		_, _ = io.WriteString(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
		_, _ = io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\",\"stop_sequence\":null},\"usage\":{\"output_tokens\":1}}\n\n")
		_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	defer anthSrv.Close()

	anthOff := CreateProviderFromConfig(ResolvedProviderConfig{
		ID: "anthropic", API: types.WireAPIAnthropicMessages, Auth: types.AuthModeAPIKey,
		APIKey: "k", BaseURL: anthSrv.URL, Model: "claude-sonnet-5-5",
		ThinkingEffort: "none",
	}).(*AnthropicProvider)
	if _, err := anthOff.RunTurn(context.Background(), types.TurnRequest{
		Model:    "claude-sonnet-5-5",
		Messages: []types.Message{{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}}},
	}, func(types.StreamEvent) {}); err != nil {
		t.Fatalf("anthOff RunTurn failed: %v", err)
	}
	if th, _ := anthBodies[0]["thinking"].(map[string]any); th == nil || th["type"] != "between_tools" {
		t.Fatalf("anthropic none on sonnet 5.5: expected thinking.type=between_tools, got %#v", anthBodies[0]["thinking"])
	}
	if _, has := anthBodies[0]["output_config"]; has {
		t.Fatalf("anthropic none: unexpected output_config field %#v", anthBodies[0]["output_config"])
	}

	anthMax := CreateProviderFromConfig(ResolvedProviderConfig{
		ID: "anthropic", API: types.WireAPIAnthropicMessages, Auth: types.AuthModeAPIKey,
		APIKey: "k", BaseURL: anthSrv.URL, Model: "claude-opus-5-5",
		ThinkingEffort: "xhigh",
	}).(*AnthropicProvider)
	for _, m := range []string{"claude-opus-5-5", "claude-fable-5-2", "claude-sonnet-5-5", "claude-opus-4-6"} {
		if _, err := anthMax.RunTurn(context.Background(), types.TurnRequest{
			Model:    m,
			Messages: []types.Message{{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}}},
		}, func(types.StreamEvent) {}); err != nil {
			t.Fatalf("anthMax RunTurn(%s) failed: %v", m, err)
		}
	}
	wantEfforts := []string{"xhigh", "xhigh", "xhigh", "high"}
	for i, want := range wantEfforts {
		oc, _ := anthBodies[i+1]["output_config"].(map[string]any)
		if oc == nil || oc["effort"] != want {
			t.Fatalf("anthropic xhigh step %d: expected output_config.effort=%q, got %#v", i, want, anthBodies[i+1]["output_config"])
		}
	}

	// Opus 4.5 takes only extended thinking: thinking.type=enabled with the budget for xhigh, and effort capped at high.
	// Sonnet 4.5 gets the budget without output_config, which it does not accept.
	for _, m := range []string{"claude-opus-4-5-20251101", "claude-sonnet-4-5"} {
		if _, err := anthMax.RunTurn(context.Background(), types.TurnRequest{
			Model:    m,
			Messages: []types.Message{{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}}},
		}, func(types.StreamEvent) {}); err != nil {
			t.Fatalf("anthMax RunTurn(%s) failed: %v", m, err)
		}
	}
	for i, wantEffort := range []any{"high", nil} {
		body := anthBodies[len(anthBodies)-2+i]
		th, _ := body["thinking"].(map[string]any)
		if th == nil || th["type"] != "enabled" || th["budget_tokens"] != float64(32000) {
			t.Fatalf("anthropic legacy step %d: expected enabled thinking with budget 32000, got %#v", i, body["thinking"])
		}
		oc, _ := body["output_config"].(map[string]any)
		if wantEffort == nil {
			if oc != nil {
				t.Fatalf("anthropic legacy step %d: unexpected output_config %#v", i, oc)
			}
		} else if oc == nil || oc["effort"] != wantEffort {
			t.Fatalf("anthropic legacy step %d: expected effort %v, got %#v", i, wantEffort, body["output_config"])
		}
	}

	// 4. Google Gemini: per-model generation routing on the same provider instance (including wire payload verification).
	var googleBodies []map[string]any
	googSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b map[string]any
		_ = json.Unmarshal(raw, &b)
		googleBodies = append(googleBodies, b)
		w.Header().Set("content-type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"ok\"}]},\"finishReason\":\"STOP\"}]}\n\n")
	}))
	defer googSrv.Close()

	runGoogleTurn := func(p *GoogleProvider, model string) map[string]any {
		googleBodies = nil
		if _, err := p.RunTurn(context.Background(), types.TurnRequest{
			Model:    model,
			Messages: []types.Message{{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}}},
		}, func(types.StreamEvent) {}); err != nil {
			t.Fatalf("google RunTurn(%s) failed: %v", model, err)
		}
		if len(googleBodies) != 1 {
			t.Fatalf("expected 1 google body for %s, got %d", model, len(googleBodies))
		}
		genCfg, _ := googleBodies[0]["generationConfig"].(map[string]any)
		tc, _ := genCfg["thinkingConfig"].(map[string]any)
		return tc
	}

	// none: gemini-2.5-pro sends its smallest budget (128), gemini-3.6-flash its lowest level (MINIMAL),
	// gemini-2.5-flash thinkingBudget=0.
	gOff := CreateProviderFromConfig(ResolvedProviderConfig{
		ID: "google", API: types.WireAPIGoogleGenerativeAI, Auth: types.AuthModeAPIKey,
		APIKey: "k", BaseURL: googSrv.URL + "/v1beta", Model: "gemini-2.5-pro",
		ThinkingEffort: "none",
	}).(*GoogleProvider)
	if tc := runGoogleTurn(gOff, "gemini-2.5-pro"); tc == nil || tc["thinkingBudget"] != float64(128) {
		t.Fatalf("google none on gemini-2.5-pro: expected thinkingBudget=128, got %#v", tc)
	}
	if tc := runGoogleTurn(gOff, "gemini-3.6-flash"); tc == nil || tc["thinkingLevel"] != "MINIMAL" || tc["includeThoughts"] != nil {
		t.Fatalf("google none on gemini-3.6-flash: expected thinkingLevel=MINIMAL without thoughts, got %#v", tc)
	}
	if tc := runGoogleTurn(gOff, "gemini-3.8-flash"); tc == nil || tc["thinkingLevel"] != "LOW" {
		t.Fatalf("google none on gemini-3.8-flash: expected thinkingLevel=LOW, got %#v", tc)
	}
	if tc := runGoogleTurn(gOff, "gemini-2.5-flash"); tc == nil || tc["thinkingBudget"] != float64(0) {
		t.Fatalf("google none on gemini-2.5-flash: expected thinkingBudget=0, got %#v", tc)
	} else if _, hasLvl := tc["thinkingLevel"]; hasLvl {
		t.Fatalf("google none on gemini-2.5-flash: unexpected thinkingLevel: %#v", tc)
	}

	// high: gemini-2.5-pro uses thinkingBudget (no thinkingLevel); gemini-3.6-flash uses thinkingLevel=HIGH (no thinkingBudget).
	gHigh := CreateProviderFromConfig(ResolvedProviderConfig{
		ID: "google", API: types.WireAPIGoogleGenerativeAI, Auth: types.AuthModeAPIKey,
		APIKey: "k", BaseURL: googSrv.URL + "/v1beta", Model: "gemini-2.5-pro",
		ThinkingEffort: "high",
	}).(*GoogleProvider)
	if tc := runGoogleTurn(gHigh, "gemini-2.5-pro"); tc == nil || tc["thinkingBudget"] != float64(24576) {
		t.Fatalf("google high on gemini-2.5-pro: expected thinkingBudget=24576, got %#v", tc)
	} else if _, hasLvl := tc["thinkingLevel"]; hasLvl {
		t.Fatalf("google high on gemini-2.5-pro: unexpected thinkingLevel: %#v", tc)
	}
	if tc := runGoogleTurn(gHigh, "gemini-3.6-flash"); tc == nil || tc["thinkingLevel"] != "HIGH" {
		t.Fatalf("google high on gemini-3.6-flash: expected thinkingLevel=HIGH, got %#v", tc)
	} else if _, hasBudget := tc["thinkingBudget"]; hasBudget {
		t.Fatalf("google high on gemini-3.6-flash: unexpected thinkingBudget: %#v", tc)
	}

	// xhigh: gemini-4-neon sends XHIGH; gemini-4-hydrogen, gemini-4-carbon and gemini-3.6-flash clamp to HIGH.
	gXHigh := CreateProviderFromConfig(ResolvedProviderConfig{
		ID: "google", API: types.WireAPIGoogleGenerativeAI, Auth: types.AuthModeAPIKey,
		APIKey: "k", BaseURL: googSrv.URL + "/v1beta", Model: "gemini-4-neon",
		ThinkingEffort: "xhigh",
	}).(*GoogleProvider)
	if tc := runGoogleTurn(gXHigh, "gemini-4-neon"); tc == nil || tc["thinkingLevel"] != "XHIGH" {
		t.Fatalf("google xhigh on gemini-4-neon: expected XHIGH, got %#v", tc)
	}
	for _, m := range []string{"gemini-4-hydrogen", "gemini-4-carbon", "gemini-3.6-flash"} {
		if tc := runGoogleTurn(gXHigh, m); tc == nil || tc["thinkingLevel"] != "HIGH" {
			t.Fatalf("google xhigh on %s: expected HIGH, got %#v", m, tc)
		}
	}

	// minimal: gemini-4-carbon and gemini-pro-latest clamp to LOW; gemini-3.6-flash sends MINIMAL.
	gMinimal := CreateProviderFromConfig(ResolvedProviderConfig{
		ID: "google", API: types.WireAPIGoogleGenerativeAI, Auth: types.AuthModeAPIKey,
		APIKey: "k", BaseURL: googSrv.URL + "/v1beta", Model: "gemini-3.6-flash",
		ThinkingEffort: "minimal",
	}).(*GoogleProvider)
	if tc := runGoogleTurn(gMinimal, "gemini-3.6-flash"); tc == nil || tc["thinkingLevel"] != "MINIMAL" {
		t.Fatalf("google minimal on gemini-3.6-flash: expected MINIMAL, got %#v", tc)
	}
	for _, m := range []string{"gemini-4-carbon", "gemini-pro-latest"} {
		if tc := runGoogleTurn(gMinimal, m); tc == nil || tc["thinkingLevel"] != "LOW" {
			t.Fatalf("google minimal on %s: expected LOW, got %#v", m, tc)
		}
	}
}
