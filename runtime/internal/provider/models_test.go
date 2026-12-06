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
			{"id":"a","context_length":131072},
			{"id":"b","max_context_length":"32000"},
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
		{ID: "a", ContextWindow: 131072},
		{ID: "b", ContextWindow: 32000}, // a window may come as a string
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
			_, _ = w.Write([]byte(`{"data":[{"id":"m1","max_input_tokens":200000}],"has_more":true,"last_id":"m1"}`))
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
	if ids := modelIDs(got); len(ids) != 2 || ids[0] != "m1" || ids[1] != "m2" || got[0].ContextWindow != 200000 {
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
				{"name":"models/gemini-x","inputTokenLimit":1048576,"supportedGenerationMethods":["generateContent","countTokens"]},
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

func TestListModelsGoogleVertex(t *testing.T) {
	var gotPath, gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path + "?" + r.URL.RawQuery
		gotAuth = r.Header.Get("authorization")
		_, _ = w.Write([]byte(`{"models":[
			{"name":"projects/my-proj/locations/us-central1/publishers/google/models/gemini-2.5-pro","inputTokenLimit":1048576,"supportedGenerationMethods":["generateContent"]}
		]}`))
	}))
	defer srv.Close()

	got, err := ListModels(context.Background(), nil, ResolvedProviderConfig{
		API: types.WireAPIGoogleGenerativeAI, Auth: types.AuthModeBearer, APIKey: "gcp-tok",
		BaseURL: srv.URL + "/v1/projects/my-proj/locations/us-central1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer gcp-tok" || !strings.HasPrefix(gotPath, "/v1/projects/my-proj/locations/us-central1/publishers/google/models?") || !strings.Contains(gotPath, "pageSize=1000") {
		t.Fatalf("unexpected vertex models request: auth=%q path=%q", gotAuth, gotPath)
	}
	if len(got) != 1 || got[0].ID != "gemini-2.5-pro" || got[0].ContextWindow != 1048576 {
		t.Fatalf("unexpected vertex models parsed: %+v", got)
	}
}

func TestListModelsGoogleHybridGateway(t *testing.T) {
	t.Run("parses OpenAI-style data list from hybrid gateway", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1beta/models" || r.Header.Get("x-goog-api-key") != "gw-key" {
				http.Error(w, "bad request: "+r.URL.Path, http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"google-vertex/gemini-3.8-flash","context_length":1048576}]}`))
		}))
		defer srv.Close()

		got, err := ListModels(context.Background(), nil, ResolvedProviderConfig{
			API: types.WireAPIGoogleGenerativeAI, Auth: types.AuthModeAPIKey, APIKey: "gw-key",
			BaseURL: srv.URL + "/v1beta",
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].ID != "google-vertex/gemini-3.8-flash" || got[0].ContextWindow != 1048576 {
			t.Fatalf("unexpected hybrid models: %+v", got)
		}
	})

	t.Run("vertex baseURL falls back to apiRoot/models when publisher models returns 404", func(t *testing.T) {
		var paths []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			paths = append(paths, r.URL.Path)
			if r.Header.Get("x-goog-api-key") != "gw-key" {
				http.Error(w, "missing key", http.StatusUnauthorized)
				return
			}
			if r.URL.Path == "/v1/projects/my-proj/locations/global/publishers/google/models" {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			if r.URL.Path == "/v1/models" {
				_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"google-vertex/gemini-3.8-flash","context_window":1048576}]}`))
				return
			}
			http.Error(w, "unexpected: "+r.URL.Path, http.StatusNotFound)
		}))
		defer srv.Close()

		got, err := ListModels(context.Background(), nil, ResolvedProviderConfig{
			API: types.WireAPIGoogleGenerativeAI, Auth: types.AuthModeAPIKey, APIKey: "gw-key",
			BaseURL: srv.URL + "/v1/projects/my-proj/locations/global",
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(paths) != 2 || paths[0] != "/v1/projects/my-proj/locations/global/publishers/google/models" || paths[1] != "/v1/models" {
			t.Fatalf("expected fallback from publisher models to apiRoot/models, got %v", paths)
		}
		if len(got) != 1 || got[0].ID != "google-vertex/gemini-3.8-flash" || got[0].ContextWindow != 1048576 {
			t.Fatalf("unexpected fallback models: %+v", got)
		}
	})

	t.Run("vertex baseURL returns clean error when both models endpoints return 404", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "not found", http.StatusNotFound)
		}))
		defer srv.Close()

		_, err := ListModels(context.Background(), nil, ResolvedProviderConfig{
			API: types.WireAPIGoogleGenerativeAI, Auth: types.AuthModeAPIKey, APIKey: "gw-key",
			BaseURL: srv.URL + "/v1/projects/my-proj/locations/global",
		})
		if err == nil || !strings.Contains(err.Error(), "does not offer a model list") {
			t.Fatalf("expected clean 404 message, got %v", err)
		}
	})

	t.Run("bare baseURL tries /v1beta/models first and succeeds when served there", func(t *testing.T) {
		var gotPath string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-2.5-pro"}]}`))
		}))
		defer srv.Close()

		got, err := ListModels(context.Background(), nil, ResolvedProviderConfig{
			API: types.WireAPIGoogleGenerativeAI, Auth: types.AuthModeAPIKey, APIKey: "gw-key",
			BaseURL: srv.URL,
		})
		if err != nil {
			t.Fatal(err)
		}
		if gotPath != "/v1beta/models" || len(got) != 1 || got[0].ID != "gemini-2.5-pro" {
			t.Fatalf("gotPath=%q got=%+v", gotPath, got)
		}
	})

	t.Run("bare baseURL falls back to root /models when /v1beta/models returns 404", func(t *testing.T) {
		var paths []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			paths = append(paths, r.URL.Path)
			if r.URL.Path == "/v1beta/models" {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			if r.URL.Path == "/models" {
				_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"google-vertex/gemini-3.8-flash","context_length":1048576}]}`))
				return
			}
			http.Error(w, "unexpected: "+r.URL.Path, http.StatusNotFound)
		}))
		defer srv.Close()

		got, err := ListModels(context.Background(), nil, ResolvedProviderConfig{
			API: types.WireAPIGoogleGenerativeAI, Auth: types.AuthModeAPIKey, APIKey: "gw-key",
			BaseURL: srv.URL,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(paths) != 2 || paths[0] != "/v1beta/models" || paths[1] != "/models" {
			t.Fatalf("expected fallback from /v1beta/models to /models, got %v", paths)
		}
		if len(got) != 1 || got[0].ID != "google-vertex/gemini-3.8-flash" || got[0].ContextWindow != 1048576 {
			t.Fatalf("unexpected fallback models: %+v", got)
		}
	})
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
