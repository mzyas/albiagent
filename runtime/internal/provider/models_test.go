package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/internal/vault"
)

func modelIDs(models []ModelInfo) []string {
	out := make([]string, len(models))
	for i, m := range models {
		out[i] = m.ID
	}
	return out
}

func TestListModelsOpenAIStyle(t *testing.T) {
	var gotPath, gotAuth, gotCustom string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth, gotCustom = r.URL.Path, r.Header.Get("authorization"), r.Header.Get("x-extra")
		_, _ = w.Write([]byte(`{"object":"list","data":[
			{"id":"a","name":"A model","context_length":131072},
			{"id":"b","name":"b","max_context_length":"32000"},
			{"id":"a"},
			{"id":"c","context_window":8192},
			{"id":""}
		]}`))
	}))
	defer srv.Close()

	extra := "yes"
	got, err := ListModels(context.Background(), nil, ResolvedProviderConfig{
		ID: "x", API: types.WireAPIOpenAICompletions, Auth: types.AuthModeAPIKey, APIKey: "sk-test",
		BaseURL: srv.URL + "/v1/", Headers: types.ProviderHeaders{"x-extra": &extra},
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/v1/models" || gotAuth != "Bearer sk-test" || gotCustom != "yes" {
		t.Fatalf("request: path=%q auth=%q custom=%q", gotPath, gotAuth, gotCustom)
	}
	want := []ModelInfo{
		{ID: "a", Name: "A model", ContextWindow: 131072},
		{ID: "b", ContextWindow: 32000}, // a name that repeats the ID adds nothing; a window may come as a string
		{ID: "c", ContextWindow: 8192},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("model %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestListModelsSendsNoAuthWhenNone(t *testing.T) {
	var sawAuth bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, sawAuth = r.Header["Authorization"]
		_, _ = w.Write([]byte(`{"data":[{"id":"llama3.2"}]}`))
	}))
	defer srv.Close()
	got, err := ListModels(context.Background(), nil, ResolvedProviderConfig{
		API: types.WireAPIOpenAICompletions, Auth: types.AuthModeNone, APIKey: "must-not-be-sent", BaseURL: srv.URL + "/v1",
	})
	if err != nil || len(got) != 1 || sawAuth {
		t.Fatalf("got=%+v err=%v sawAuth=%v", got, err, sawAuth)
	}
}

func TestListModelsAnthropicPages(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.URL.RawQuery)
		if r.URL.Path != "/v1/models" || r.Header.Get("x-api-key") != "sk-ant" || r.Header.Get("anthropic-version") == "" {
			http.Error(w, "bad request: "+r.URL.Path, http.StatusBadRequest)
			return
		}
		if r.URL.Query().Get("after_id") == "" {
			_, _ = w.Write([]byte(`{"data":[{"id":"m1","display_name":"M One","max_input_tokens":200000}],"has_more":true,"last_id":"m1"}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"m2","max_input_tokens":null}],"has_more":false,"last_id":"m2"}`))
	}))
	defer srv.Close()

	got, err := ListModels(context.Background(), nil, ResolvedProviderConfig{
		API: types.WireAPIAnthropicMessages, Auth: types.AuthModeAPIKey, APIKey: "sk-ant", BaseURL: srv.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	if ids := modelIDs(got); len(ids) != 2 || ids[0] != "m1" || ids[1] != "m2" || got[0].ContextWindow != 200000 || got[0].Name != "M One" {
		t.Fatalf("got %+v", got)
	}
	if len(calls) != 2 || !strings.Contains(calls[0], "limit=1000") || !strings.Contains(calls[1], "after_id=m1") {
		t.Fatalf("paging calls: %v", calls)
	}

	// A bearer-token provider authenticates the other way.
	var sawBearer bool
	bearer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawBearer = r.Header.Get("authorization") == "Bearer tok" && r.Header.Get("x-api-key") == ""
		_, _ = w.Write([]byte(`{"data":[]}`))
	}))
	defer bearer.Close()
	if _, err := ListModels(context.Background(), nil, ResolvedProviderConfig{
		API: types.WireAPIAnthropicMessages, Auth: types.AuthModeBearer, APIKey: "tok", BaseURL: bearer.URL,
	}); err != nil || !sawBearer {
		t.Fatalf("bearer: err=%v saw=%v", err, sawBearer)
	}
}

func TestListModelsGoogleFiltersAndPages(t *testing.T) {
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.RawQuery)
		if r.URL.Path != "/v1beta/models" || r.Header.Get("x-goog-api-key") != "g-key" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if r.URL.Query().Get("pageToken") == "" {
			_, _ = w.Write([]byte(`{"models":[
				{"name":"models/gemini-x","displayName":"Gemini X","inputTokenLimit":1048576,"supportedGenerationMethods":["generateContent","countTokens"]},
				{"name":"models/embed-1","supportedGenerationMethods":["embedContent"]}
			],"nextPageToken":"p2"}`))
			return
		}
		_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-y","supportedGenerationMethods":["generateContent"]}]}`))
	}))
	defer srv.Close()

	got, err := ListModels(context.Background(), nil, ResolvedProviderConfig{
		API: types.WireAPIGoogleGenerativeAI, Auth: types.AuthModeAPIKey, APIKey: "g-key", BaseURL: srv.URL + "/v1beta",
	})
	if err != nil {
		t.Fatal(err)
	}
	if ids := modelIDs(got); len(ids) != 2 || ids[0] != "gemini-x" || ids[1] != "gemini-y" || got[0].ContextWindow != 1048576 {
		t.Fatalf("got %+v", got)
	}
	if len(queries) != 2 || !strings.Contains(queries[0], "pageSize=1000") || !strings.Contains(queries[1], "pageToken=p2") {
		t.Fatalf("paging queries: %v", queries)
	}
}

func TestListModelsErrors(t *testing.T) {
	cfg := func(url string) ResolvedProviderConfig {
		return ResolvedProviderConfig{API: types.WireAPIOpenAICompletions, Auth: types.AuthModeAPIKey, APIKey: "k", BaseURL: url}
	}
	for name, tc := range map[string]struct {
		status int
		body   string
		want   string
	}{
		"no such endpoint": {http.StatusNotFound, `{"error":"nope"}`, "does not offer a model list"},
		"refused":          {http.StatusUnauthorized, `{"error":{"message":"Incorrect API key"}}`, "HTTP 401"},
		"refused, no body": {http.StatusInternalServerError, ``, "HTTP 500"},
		"not JSON":         {http.StatusOK, `<html>hello</html>`, "could not be read"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		_, err := ListModels(context.Background(), nil, cfg(srv.URL))
		srv.Close()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want it to mention %q", name, err, tc.want)
		}
	}

	// An unreachable endpoint is an error, not an empty list.
	if _, err := ListModels(context.Background(), nil, cfg("http://127.0.0.1:1")); err == nil {
		t.Error("expected a connection error")
	}

	// A cancelled request stops.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ListModels(ctx, nil, cfg("http://127.0.0.1:1")); err == nil {
		t.Error("expected a cancelled request to fail")
	}
}

func TestListModelsStopsAtTheEndlessPager(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"data":[{"id":"m` + string(rune('a'+calls)) + `"}],"has_more":true,"last_id":"x` + string(rune('a'+calls)) + `"}`))
	}))
	defer srv.Close()
	got, err := ListModels(context.Background(), nil, ResolvedProviderConfig{
		API: types.WireAPIAnthropicMessages, Auth: types.AuthModeAPIKey, APIKey: "k", BaseURL: srv.URL,
	})
	if err != nil || calls != maxModelListPages || len(got) != maxModelListPages {
		t.Fatalf("calls=%d got=%d err=%v", calls, len(got), err)
	}
}

func TestResolveProviderConfig(t *testing.T) {
	def := vault.ResolvedProviderDefinition{
		ID: "p", API: types.WireAPIOpenAICompletions, Auth: types.AuthModeAPIKey,
		BaseURL: "https://a.test/v1", DefaultModel: "m",
	}
	if cfg := ResolveProviderConfig(def, nil); cfg.APIKey != "" || cfg.BaseURL != "https://a.test/v1" || cfg.Model != "m" {
		t.Fatalf("without a secret: %+v", cfg)
	}
	secret := &vault.ProviderSecret{APIKey: "k", BaseURL: "https://b.test/v1", Model: "m2"}
	if cfg := ResolveProviderConfig(def, secret); cfg.APIKey != "k" || cfg.BaseURL != "https://b.test/v1" || cfg.Model != "m2" {
		t.Fatalf("with overrides: %+v", cfg)
	}
	def.Auth = types.AuthModeNone
	if cfg := ResolveProviderConfig(def, secret); cfg.APIKey != "" {
		t.Fatalf("a provider that needs no key must not carry one: %+v", cfg)
	}
}
