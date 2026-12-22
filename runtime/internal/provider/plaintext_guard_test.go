package provider

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/internal/vault"
	"github.com/mzyas/albiagent/runtime/pkg/llm"
)

const plaintextTestKey = "sk-plaintext-test-0123456789"

// fakeNetwork stands in for the network: it records what reaches it and answers each request with a 400, so a
// test sees whether a request went out without dialing anything.
type fakeNetwork struct {
	mu   sync.Mutex
	sent []*http.Request
}

func (n *fakeNetwork) RoundTrip(req *http.Request) (*http.Response, error) {
	n.mu.Lock()
	n.sent = append(n.sent, req)
	n.mu.Unlock()
	return &http.Response{
		StatusCode: http.StatusBadRequest,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"stop here"}}`)),
		Request:    req,
	}, nil
}

func (n *fakeNetwork) count() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.sent)
}

func (n *fakeNetwork) reset() {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.sent = nil
}

// fakeDefaultNetwork points DefaultHTTPClient at a fakeNetwork for one test, so providers built from a
// ResolvedProviderConfig, which has no client of its own, can be watched.
func fakeDefaultNetwork(t *testing.T) *fakeNetwork {
	t.Helper()
	network := &fakeNetwork{}
	saved := DefaultHTTPClient
	DefaultHTTPClient = &http.Client{CheckRedirect: checkRedirect, Transport: network}
	t.Cleanup(func() { DefaultHTTPClient = saved })
	return network
}

// assertPlaintextRefusal checks that err is the guard's refusal: an invalid request, recognisable behind
// vault.RedactError, that names no credential.
func assertPlaintextRefusal(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, ErrPlaintextCredentials) {
		t.Errorf("%s: want the plaintext refusal, got %v", what, err)
		return
	}
	if kind, _ := llm.KindOf(err); kind != llm.ErrInvalidReq {
		t.Errorf("%s: kind = %q, want %q", what, kind, llm.ErrInvalidReq)
	}
	msg := err.Error()
	if strings.Contains(msg, "sk-") {
		t.Errorf("%s: the refusal names a credential: %s", what, msg)
	}
	if !strings.Contains(msg, "https://") || !strings.Contains(msg, "allowPlaintextCredentials") {
		t.Errorf("%s: the refusal does not say what to do: %s", what, msg)
	}
}

type closeTracker struct {
	io.Reader
	closed bool
}

func (c *closeTracker) Close() error {
	c.closed = true
	return nil
}

func TestPlaintextCredentialGuardRule(t *testing.T) {
	auth := http.Header{"Authorization": {"Bearer " + plaintextTestKey}}
	cases := []struct {
		url     string
		header  http.Header
		refused bool
	}{
		{"http://192.0.2.10/v1/chat/completions", auth, true},
		{"http://gateway.lan:8080/v1/messages", http.Header{"X-Api-Key": {plaintextTestKey}}, true},
		{"http://gateway.lan/v1beta/models", http.Header{"x-goog-api-key": {plaintextTestKey}}, true}, // not canonical
		{"http://gateway.lan/openai/deployments", http.Header{"Api-Key": {plaintextTestKey}}, true},
		{"http://gateway.lan/v1beta/models?key=" + plaintextTestKey, nil, true},
		{"http://localhost.example/v1", auth, true},
		{"HTTP://gateway.lan/v1", auth, true},

		{"http://gateway.lan/v1", nil, false},
		{"http://gateway.lan/v1", http.Header{"Authorization": {""}}, false},
		{"http://gateway.lan/v1?key=", nil, false},
		{"https://gateway.lan/v1", auth, false},
		{"http://localhost:8080/v1", auth, false},
		{"http://LocalHost/v1", auth, false},
		{"http://127.0.0.1:11434/v1", auth, false},
		{"http://127.8.9.10/v1", auth, false},
		{"http://[::1]:8080/v1", auth, false},
	}
	for _, tc := range cases {
		network := &fakeNetwork{}
		guard := &plaintextCredentialGuard{provider: "gw", base: network}
		body := &closeTracker{Reader: strings.NewReader("{}")}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, tc.url, body)
		if err != nil {
			t.Fatal(err)
		}
		maps.Copy(req.Header, tc.header) // as written: one case is not canonical
		resp, err := guard.RoundTrip(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		if !tc.refused {
			if err != nil || network.count() != 1 {
				t.Errorf("%s %v: want it sent, got err %v after %d requests", tc.url, tc.header, err, network.count())
			}
			continue
		}
		assertPlaintextRefusal(t, tc.url, err)
		if network.count() != 0 {
			t.Errorf("%s: %d requests went out", tc.url, network.count())
		}
		if !body.closed {
			t.Errorf("%s: the refused request's body was left open", tc.url)
		}
	}
}

// The refusal comes back from client.Do inside a *url.Error, which repeats the URL, key query and all. It is
// still recognised behind vault.RedactError, and wrapBridgeError shows it without the URL.
func TestPlaintextRefusalSurvivesRedaction(t *testing.T) {
	network := &fakeNetwork{}
	client := guardPlaintextCredentials(&http.Client{Transport: network}, "gw", false)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://gateway.lan/v1beta/models?key="+plaintextTestKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if err == nil || network.count() != 0 {
		t.Fatalf("want a refusal before the network, got %v after %d requests", err, network.count())
	}
	redacted := vault.RedactError(err, plaintextTestKey)
	if strings.Contains(redacted.Error(), plaintextTestKey) || !errors.Is(redacted, ErrPlaintextCredentials) {
		t.Fatalf("after redaction: %v (still the refusal: %v)", redacted, errors.Is(redacted, ErrPlaintextCredentials))
	}
	assertPlaintextRefusal(t, "wrapBridgeError", wrapBridgeError("", err))
	if msg := wrapBridgeError("", err).Error(); strings.Contains(msg, "?key") {
		t.Fatalf("wrapBridgeError kept the URL: %s", msg)
	}
}

// net/http calls the transport again for each redirect hop, so a hop to plain http:// is checked too, here with
// a client that follows any redirect.
func TestPlaintextCredentialGuardSeesEachRedirectHop(t *testing.T) {
	var hops []string
	base := roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		hops = append(hops, req.URL.String())
		return &http.Response{
			StatusCode: http.StatusTemporaryRedirect,
			Header:     http.Header{"Location": {"http://gateway.lan/v1/models"}},
			Body:       http.NoBody,
			Request:    req,
		}, nil
	})
	client := guardPlaintextCredentials(&http.Client{Transport: base}, "gw", false)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://gateway.lan/v1/models", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Api-Key", plaintextTestKey)
	resp, err := client.Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}
	assertPlaintextRefusal(t, "the plain hop", wrapBridgeError("", err))
	if len(hops) != 1 {
		t.Fatalf("hops that went out: %q, want only the https:// one", hops)
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// Every wire API, built the way the registry builds it: a key, or an auth header from providers.json, goes to
// another machine over https:// only, unless the provider's compat allows it.
func TestProvidersRefuseCredentialsOverPlaintext(t *testing.T) {
	network := fakeDefaultNetwork(t)
	configured := "Bearer " + plaintextTestKey
	yes := true
	const remote = "http://192.0.2.10/v1"

	for _, api := range []types.WireAPI{
		types.WireAPIAnthropicMessages,
		types.WireAPIOpenAICompletions,
		types.WireAPIOpenAIResponses,
		types.WireAPIGoogleGenerativeAI,
	} {
		cases := []struct {
			name    string
			cfg     ResolvedProviderConfig
			refused bool
		}{
			{"a key", ResolvedProviderConfig{Auth: types.AuthModeAPIKey, APIKey: plaintextTestKey, BaseURL: remote}, true},
			{"a bearer token", ResolvedProviderConfig{Auth: types.AuthModeBearer, APIKey: plaintextTestKey, BaseURL: remote}, true},
			{"an auth header from providers.json", ResolvedProviderConfig{
				Auth: types.AuthModeNone, BaseURL: remote, Headers: types.ProviderHeaders{"Authorization": &configured},
			}, true},
			{"a key in the base URL", ResolvedProviderConfig{Auth: types.AuthModeNone, BaseURL: remote + "?key=" + plaintextTestKey}, true},

			{"no credentials", ResolvedProviderConfig{Auth: types.AuthModeNone, BaseURL: remote}, false},
			{"a key to 127.0.0.1", ResolvedProviderConfig{Auth: types.AuthModeAPIKey, APIKey: plaintextTestKey, BaseURL: "http://127.0.0.1:9/v1"}, false},
			{"a key to localhost", ResolvedProviderConfig{Auth: types.AuthModeAPIKey, APIKey: plaintextTestKey, BaseURL: "http://localhost:9/v1"}, false},
			{"a key, allowed", ResolvedProviderConfig{
				Auth: types.AuthModeAPIKey, APIKey: plaintextTestKey, BaseURL: remote,
				Compat: vault.ProviderCompat{AllowPlaintextCredentials: &yes},
			}, false},
		}
		for _, tc := range cases {
			what := string(api) + ", " + tc.name
			network.reset()
			cfg := tc.cfg
			cfg.ID, cfg.API, cfg.Model = "gw", api, "m"
			p := CreateProviderFromConfig(cfg)
			_, err := p.RunTurn(context.Background(), types.TurnRequest{
				Model:    "m",
				Messages: []types.Message{{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}}},
			}, func(types.StreamEvent) {})
			if !tc.refused {
				if network.count() == 0 {
					t.Errorf("%s: nothing went out (err %v)", what, err)
				}
				continue
			}
			assertPlaintextRefusal(t, what, err)
			if network.count() != 0 {
				t.Errorf("%s: %d requests went out", what, network.count())
			}
		}
	}
}

func TestListModelsRefusesCredentialsOverPlaintext(t *testing.T) {
	network := &fakeNetwork{}
	client := &http.Client{Transport: network}
	configured := "Bearer " + plaintextTestKey
	yes := true
	const remote = "http://192.0.2.10/v1"

	for _, api := range []types.WireAPI{
		types.WireAPIAnthropicMessages,
		types.WireAPIOpenAICompletions,
		types.WireAPIOpenAIResponses,
		types.WireAPIGoogleGenerativeAI,
	} {
		cases := []struct {
			name    string
			cfg     ResolvedProviderConfig
			refused bool
		}{
			{"a key", ResolvedProviderConfig{Auth: types.AuthModeAPIKey, APIKey: plaintextTestKey, BaseURL: remote}, true},
			{"an auth header from providers.json", ResolvedProviderConfig{
				Auth: types.AuthModeNone, BaseURL: remote, Headers: types.ProviderHeaders{"Authorization": &configured},
			}, true},
			{"a key in the base URL", ResolvedProviderConfig{Auth: types.AuthModeNone, BaseURL: remote + "?key=" + plaintextTestKey}, true},

			{"no credentials", ResolvedProviderConfig{Auth: types.AuthModeNone, BaseURL: remote}, false},
			{"a key to [::1]", ResolvedProviderConfig{Auth: types.AuthModeAPIKey, APIKey: plaintextTestKey, BaseURL: "http://[::1]:9/v1"}, false},
			{"a key, allowed", ResolvedProviderConfig{
				Auth: types.AuthModeAPIKey, APIKey: plaintextTestKey, BaseURL: remote,
				Compat: vault.ProviderCompat{AllowPlaintextCredentials: &yes},
			}, false},
		}
		for _, tc := range cases {
			what := string(api) + ", " + tc.name
			network.reset()
			cfg := tc.cfg
			cfg.ID, cfg.API = "gw", api
			_, err := ListModels(context.Background(), client, cfg)
			if !tc.refused {
				if network.count() == 0 {
					t.Errorf("%s: nothing went out (err %v)", what, err)
				}
				continue
			}
			assertPlaintextRefusal(t, what, err)
			if network.count() != 0 {
				t.Errorf("%s: %d requests went out", what, network.count())
			}
		}
	}
}

// The calls about Google's explicit cache carry the key as well, on a client of their own.
func TestGoogleCacheCallsRefuseCredentialsOverPlaintext(t *testing.T) {
	network := &fakeNetwork{}
	for _, allow := range []bool{false, true} {
		network.reset()
		p := NewGoogleProvider(GoogleOptions{
			APIKey:                    plaintextTestKey,
			BaseURL:                   "http://192.0.2.10/v1beta",
			HTTPClient:                &http.Client{Transport: network},
			AllowPlaintextCredentials: allow,
		})
		err := p.googleCacheCall(context.Background(), http.MethodPost, "http://192.0.2.10/v1beta/cachedContents", map[string]any{}, nil, nil)
		if allow {
			if network.count() != 1 {
				t.Errorf("allowed: %d requests went out, want 1 (err %v)", network.count(), err)
			}
			continue
		}
		assertPlaintextRefusal(t, "a cache call", wrapBridgeError("", err))
		if network.count() != 0 {
			t.Errorf("%d cache requests went out", network.count())
		}
	}
}
