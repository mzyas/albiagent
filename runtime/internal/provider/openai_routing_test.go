package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

// sentRequest is one request as it left the adapter.
type sentRequest struct {
	url    string
	header http.Header
	body   map[string]any
}

// recordingTransport answers OpenAI's two streaming endpoints and keeps what was asked.
type recordingTransport struct{ sent []sentRequest }

func (rt *recordingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, err
	}
	rt.sent = append(rt.sent, sentRequest{url: r.URL.String(), header: r.Header.Clone(), body: body})
	stream := "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	if strings.HasSuffix(r.URL.Path, "/responses") {
		stream = "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\"}]}]}}\n\n"
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(stream)),
		Request:    r,
	}, nil
}

func runOpenAITurn(t *testing.T, opts OpenAIOptions, model string, withTools bool) sentRequest {
	t.Helper()
	rt := &recordingTransport{}
	opts.APIKey = "k"
	opts.HTTPClient = &http.Client{Transport: rt}
	req := types.TurnRequest{
		Model:    model,
		System:   "be brief",
		Messages: []types.Message{{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}}},
	}
	if withTools {
		req.Tools = []types.ToolSpec{{Name: "read_file", Description: "reads", InputSchema: map[string]any{"type": "object"}}}
	}
	res, err := NewOpenAIProvider(opts).RunTurn(context.Background(), req, func(types.StreamEvent) {})
	if err != nil {
		t.Fatalf("%s: %v", model, err)
	}
	if len(res.Message.Content) != 1 || res.Message.Content[0].Text != "ok" {
		t.Fatalf("%s: unexpected reply %+v", model, res.Message.Content)
	}
	if len(rt.sent) != 1 {
		t.Fatalf("%s: sent %d requests, want 1", model, len(rt.sent))
	}
	return rt.sent[0]
}

// From GPT-5.4 on, OpenAI's Chat Completions takes tools only with reasoning_effort "none", and some GPT-6 models
// take no tools there at all. Those turns go to the Responses API, which keeps the effort the user chose.
func TestOpenAIToolTurnsUseResponsesFromGPT54(t *testing.T) {
	const chat, responses = "https://api.openai.com/v1/chat/completions", "https://api.openai.com/v1/responses"
	cases := []struct {
		name, baseURL, model string
		tools                bool
		want                 string
	}{
		{"new model with tools", "", "gpt-5.6-sol", true, responses},
		{"first affected version", "", "gpt-5.4-mini", true, responses},
		{"GPT-6", "", "gpt-6-astra", true, responses},
		{"built-in default", "", types.OpenAIDefaultModel, true, responses},
		{"no tools", "", "gpt-5.6-sol", false, chat},
		{"older model", "", "gpt-5.2", true, chat},
		{"not a GPT-5 model", "", "gpt-4o", true, chat},
		{"another endpoint", "https://openrouter.ai/api/v1", "openai/gpt-5.6-sol", true, "https://openrouter.ai/api/v1/chat/completions"},
	}
	for _, c := range cases {
		got := runOpenAITurn(t, OpenAIOptions{BaseURL: c.baseURL, ThinkingEffort: "high"}, c.model, c.tools)
		if got.url != c.want {
			t.Errorf("%s: sent to %s, want %s", c.name, got.url, c.want)
		}
	}
}

func TestOpenAIToolTurnsOnResponsesKeepTheProviderSettings(t *testing.T) {
	maxTokens := 1234
	org, tag := "org-1", "m"
	got := runOpenAITurn(t, OpenAIOptions{
		ID:             "openai",
		ThinkingEffort: "high",
		Headers:        types.ProviderHeaders{"openai-organization": &org},
		ModelOverrides: map[string]OpenAIModelOverride{
			"gpt-5.6-sol": {MaxTokens: &maxTokens, Headers: types.ProviderHeaders{"x-model-tag": &tag}},
		},
	}, "gpt-5.6-sol", true)

	if reasoning, _ := got.body["reasoning"].(map[string]any); reasoning["effort"] != "high" {
		t.Errorf("reasoning = %#v, want effort high", got.body["reasoning"])
	}
	if got.body["max_output_tokens"] != float64(maxTokens) {
		t.Errorf("max_output_tokens = %v, want %d", got.body["max_output_tokens"], maxTokens)
	}
	if got.header.Get("authorization") != "Bearer k" || got.header.Get("openai-organization") != org || got.header.Get("x-model-tag") != tag {
		t.Errorf("headers were not carried over: %v", got.header)
	}
	// Nothing is stored at OpenAI, so reasoning has to come back encrypted to be replayed on the next step.
	if got.body["store"] != false {
		t.Errorf("store = %v, want false", got.body["store"])
	}
	if include, _ := got.body["include"].([]any); len(include) != 1 || include[0] != "reasoning.encrypted_content" {
		t.Errorf("include = %v, want the encrypted reasoning", got.body["include"])
	}
}

// Gateways know reasoning_effort, not DeepSeek's own field.
func TestDeepSeekNoneOnAGatewaySendsTheEffort(t *testing.T) {
	const gateway = "https://gateway.example.com/v1"
	off := runOpenAITurn(t, OpenAIOptions{BaseURL: gateway, ThinkingEffort: "none"}, "deepseek-v4.1-flash", true)
	if off.body["reasoning_effort"] != "none" {
		t.Errorf("reasoning_effort = %v, want none", off.body["reasoning_effort"])
	}
	if _, has := off.body["thinking"]; has {
		t.Errorf("unexpected thinking %v", off.body["thinking"])
	}
	other := runOpenAITurn(t, OpenAIOptions{BaseURL: gateway, ThinkingEffort: "none"}, "glm-5.3-flash", true)
	if _, has := other.body["reasoning_effort"]; has {
		t.Errorf("glm-5.3-flash: unexpected reasoning_effort %v", other.body["reasoning_effort"])
	}
}

func TestDeepSeekNoneTurnsThinkingOffInTheRequest(t *testing.T) {
	const deepSeek = "https://api.deepseek.com/v1"
	off := runOpenAITurn(t, OpenAIOptions{BaseURL: deepSeek, ThinkingEffort: "none"}, "deepseek-v4-pro", true)
	if thinking, _ := off.body["thinking"].(map[string]any); thinking["type"] != "disabled" {
		t.Errorf("thinking = %#v, want type disabled", off.body["thinking"])
	}
	if _, has := off.body["reasoning_effort"]; has {
		t.Errorf("unexpected reasoning_effort %v", off.body["reasoning_effort"])
	}
	on := runOpenAITurn(t, OpenAIOptions{BaseURL: deepSeek, ThinkingEffort: "high"}, "deepseek-v4-pro", true)
	if _, has := on.body["thinking"]; has {
		t.Errorf("unexpected thinking %v", on.body["thinking"])
	}
}
