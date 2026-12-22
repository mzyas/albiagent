package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/tools"
	"github.com/mzyas/albiagent/runtime/internal/vault"
)

// startSecretsPanel starts a panel server over an in-memory vault and an empty provider config, with one session
// open, and returns it with its base URL and its provider config. Everything is shut down when the test ends.
func startSecretsPanel(t *testing.T) (srv *PanelServer, base string, cfg *vault.ProviderConfigStore) {
	t.Helper()
	ctx := context.Background()
	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "cfg")
	wsDir := filepath.Join(tmp, "ws")
	_ = os.MkdirAll(cfgDir, 0o700)
	_ = os.MkdirAll(wsDir, 0o755)

	vstore, err := vault.Open(ctx, vault.VaultStoreOptions{Dir: cfgDir, Protector: vault.NewMemoryKeyProtector(true)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { vstore.Lock() })
	cfg = vault.OpenProviderConfig(vault.ProviderConfigStoreOptions{Dir: cfgDir})
	reg := provider.CreateVaultRegistry(vstore, nil, cfg)
	mgr := NewSessionManager(ManagerOptions{Registry: reg, Tools: tools.BuiltinTools(), Provider: "anthropic", Cwd: wsDir})
	t.Cleanup(func() { _ = mgr.Dispose(ctx) })
	if _, err := mgr.Create(ctx, CreateSessionOptions{}); err != nil {
		t.Fatal(err)
	}
	sm := vault.NewSecretManager(vault.SecretManagerOptions{Vault: vstore, Config: cfg, Hook: NewSecretSyncHook(mgr, reg, nil)})
	t.Cleanup(sm.Dispose)
	t.Cleanup(TrackSecrets(mgr, sm))
	srv, err = StartPanelServer(mgr, PanelServerOptions{Secrets: sm})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close(ctx) })
	return srv, "http://" + srv.Addr, cfg
}

func TestProviderModelsHTTPRoute(t *testing.T) {
	const key = "sk-models-test-0123456789abcdef"

	var upstreamAuth atomic.Value
	var upstreamFail atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamAuth.Store(r.Header.Get("authorization"))
		if upstreamFail.Load() {
			// A provider that echoes the key back in its error must not get it past the server.
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"bad key ` + key + `"}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"fresh-1","context_length":64000},{"id":"fresh-2"}]}`))
	}))
	defer upstream.Close()

	srv, base, _ := startSecretsPanel(t)

	if code, _, _ := httpReq(t, base, http.MethodGet, "/providers/gw/models", "", "", nil); code != 401 {
		t.Fatalf("expected 401 without a token, got %d", code)
	}
	if code, _, body := httpReq(t, base, http.MethodGet, "/providers/nope/models", srv.Token, "", nil); code != 400 || !strings.Contains(body, "Unknown provider") {
		t.Fatalf("unknown provider: %d %s", code, body)
	}

	if code, _, body := httpJSON(t, base, http.MethodPost, "/providers", srv.Token, map[string]any{
		"id": "gw", "api": "openai-completions", "baseURL": upstream.URL + "/v1", "defaultModel": "stale-model",
	}); code != 200 {
		t.Fatalf("add provider: %d %s", code, body)
	}

	// No key yet: the provider's own reason, and the upstream is not asked.
	code, _, body := httpReq(t, base, http.MethodGet, "/providers/gw/models", srv.Token, "", nil)
	if code != 400 || !strings.Contains(body, "not configured") || upstreamAuth.Load() != nil {
		t.Fatalf("without a key: %d %s (upstream asked: %v)", code, body, upstreamAuth.Load())
	}

	if code, _, body := httpJSON(t, base, http.MethodPost, "/secrets/provider", srv.Token, map[string]any{"provider": "gw", "apiKey": key}); code != 200 {
		t.Fatalf("set key: %d %s", code, body)
	}
	code, _, body = httpReq(t, base, http.MethodGet, "/providers/gw/models", srv.Token, "", nil)
	if code != 200 || !strings.Contains(body, `"fresh-1"`) || !strings.Contains(body, `"contextWindow":64000`) || strings.Contains(body, key) {
		t.Fatalf("with a key: %d %s", code, body)
	}
	if got, _ := upstreamAuth.Load().(string); got != "Bearer "+key {
		t.Fatalf("the upstream should get the stored key, got %q", got)
	}

	upstreamFail.Store(true)
	code, _, body = httpReq(t, base, http.MethodGet, "/providers/gw/models", srv.Token, "", nil)
	if code != 502 || strings.Contains(body, key) || !strings.Contains(body, "401") {
		t.Fatalf("a refusing provider: %d %s", code, body)
	}
}

// A key that would go over plain http:// to another machine is refused before anything is sent: a 400 that says
// how to allow it, without the key. A saved provider shows the problem in the panel before any request; the
// probe of unsaved values gets the client's own refusal.
func TestProviderModelsRefusesAKeyOverPlaintext(t *testing.T) {
	const key = "sk-plaintext-route-0123456789"
	srv, base, _ := startSecretsPanel(t)

	code, _, body := httpJSON(t, base, http.MethodPost, "/providers/models", srv.Token, map[string]any{
		"api": "openai-completions", "baseURL": "http://192.0.2.10/v1", "apiKey": key,
	})
	if code != 400 || !strings.Contains(body, "allowPlaintextCredentials") || strings.Contains(body, key) {
		t.Fatalf("probing with a key over plain http://: %d %s", code, body)
	}

	if code, _, body := httpJSON(t, base, http.MethodPost, "/providers", srv.Token, map[string]any{
		"id": "lan", "api": "openai-completions", "baseURL": "http://192.0.2.10/v1", "defaultModel": "m",
	}); code != 200 {
		t.Fatalf("add provider: %d %s", code, body)
	}
	if code, _, body := httpJSON(t, base, http.MethodPost, "/secrets/provider", srv.Token, map[string]any{"provider": "lan", "apiKey": key}); code != 200 {
		t.Fatalf("set key: %d %s", code, body)
	}
	code, _, body = httpReq(t, base, http.MethodGet, "/providers/lan/models", srv.Token, "", nil)
	if code != 400 || !strings.Contains(body, "allowPlaintextCredentials") || strings.Contains(body, key) {
		t.Fatalf("a key over plain http://: %d %s", code, body)
	}
	var status struct {
		Providers map[string]struct {
			Configured bool   `json:"configured"`
			Problem    string `json:"problem"`
		} `json:"providers"`
	}
	code, _, body = httpReq(t, base, http.MethodGet, "/secrets", srv.Token, "", nil)
	if err := json.Unmarshal([]byte(body), &status); code != 200 || err != nil {
		t.Fatalf("secrets: %d %v %s", code, err, body)
	}
	if lan := status.Providers["lan"]; lan.Configured || !strings.Contains(lan.Problem, "plain http://") {
		t.Fatalf("the panel should see the problem before any request: %+v", lan)
	}
}

func TestProbeProviderModelsHTTPRoute(t *testing.T) {
	const unsavedKey = "sk-probe-unsaved-0123456789abcdef"

	var upstreamAuth atomic.Value
	var upstreamFail atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamAuth.Store(r.Header.Get("authorization"))
		if upstreamFail.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"bad key ` + unsavedKey + `"}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"probed-1","context_length":128000},{"id":"probed-2"}]}`))
	}))
	defer upstream.Close()

	srv, base, _ := startSecretsPanel(t)

	// Unauthenticated requests are rejected.
	if code, _, _ := httpJSON(t, base, http.MethodPost, "/providers/models", "", map[string]any{
		"api": "openai-completions", "baseURL": upstream.URL + "/v1", "apiKey": unsavedKey,
	}); code != 401 {
		t.Fatalf("expected 401 without token, got %d", code)
	}

	// Probing an existing unconfigured builtin provider with unsaved baseURL + apiKey works without saving the key.
	code, _, body := httpJSON(t, base, http.MethodPost, "/providers/models", srv.Token, map[string]any{
		"provider": "openai",
		"baseURL":  upstream.URL + "/v1",
		"apiKey":   unsavedKey,
	})
	if code != 200 || !strings.Contains(body, `"probed-1"`) || !strings.Contains(body, `"contextWindow":128000`) || strings.Contains(body, unsavedKey) {
		t.Fatalf("probe existing provider: %d %s", code, body)
	}
	if got, _ := upstreamAuth.Load().(string); got != "Bearer "+unsavedKey {
		t.Fatalf("expected upstream auth Bearer %s, got %q", unsavedKey, got)
	}
	// Vault must remain untouched (no key stored).
	code, _, secretsBody := httpReq(t, base, http.MethodGet, "/secrets", srv.Token, "", nil)
	if code != 200 || strings.Contains(secretsBody, `"hasKey":true`) {
		t.Fatalf("probe must not persist keys: %d %s", code, secretsBody)
	}

	// Probing an unsaved custom provider (auth: none, no key) succeeds.
	upstreamAuth.Store("")
	code, _, body = httpJSON(t, base, http.MethodPost, "/providers/models", srv.Token, map[string]any{
		"api":     "openai-completions",
		"auth":    "none",
		"baseURL": upstream.URL + "/v1",
	})
	if code != 200 || !strings.Contains(body, `"probed-2"`) {
		t.Fatalf("probe auth=none custom provider: %d %s", code, body)
	}

	// Missing API key for api-key auth fails with 400.
	code, _, body = httpJSON(t, base, http.MethodPost, "/providers/models", srv.Token, map[string]any{
		"api":     "openai-completions",
		"auth":    "api-key",
		"baseURL": upstream.URL + "/v1",
	})
	if code != 400 || !strings.Contains(body, "API key") {
		t.Fatalf("expected 400 missing key, got %d %s", code, body)
	}

	// Upstream errors must redact the unsaved key.
	upstreamFail.Store(true)
	code, _, body = httpJSON(t, base, http.MethodPost, "/providers/models", srv.Token, map[string]any{
		"api":     "openai-completions",
		"baseURL": upstream.URL + "/v1",
		"apiKey":  unsavedKey,
	})
	if code != 502 || strings.Contains(body, unsavedKey) || !strings.Contains(body, "401") {
		t.Fatalf("expected redacted 502, got %d %s", code, body)
	}

	// Saved provider secrets and custom headers must never be sent to an unsaved baseURL/auth target.
	upstreamFail.Store(false)
	const savedKey = "sk-saved-prod-secret-0123456789"
	if sc, _, sb := httpJSON(t, base, http.MethodPost, "/secrets/provider", srv.Token, map[string]any{
		"provider": "openai",
		"apiKey":   savedKey,
	}); sc != 200 {
		t.Fatalf("save openai key: %d %s", sc, sb)
	}

	var otherHits atomic.Int32
	var otherAuth atomic.Value
	var otherCustomHeader atomic.Value
	otherServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherHits.Add(1)
		otherAuth.Store(r.Header.Get("authorization"))
		otherCustomHeader.Store(r.Header.Get("x-proxy-tenant"))
		_, _ = w.Write([]byte(`{"data":[{"id":"other-model"}]}`))
	}))
	defer otherServer.Close()

	// 1) Probing a saved provider with an unsaved baseURL and no apiKey is rejected before any upstream call.
	code, _, body = httpJSON(t, base, http.MethodPost, "/providers/models", srv.Token, map[string]any{
		"provider": "openai",
		"baseURL":  otherServer.URL + "/v1",
	})
	if code != 400 || !strings.Contains(body, "Save the new Base URL first") {
		t.Fatalf("expected 400 refusing saved key on unsaved baseURL, got %d %s", code, body)
	}
	if otherHits.Load() != 0 {
		t.Fatalf("expected 0 requests to otherServer when saved key is guarded, got %d", otherHits.Load())
	}

	// 2) Probing a saved custom provider with custom headers while switching auth/baseURL strips auth and headers.
	if cc, _, cb := httpJSON(t, base, http.MethodPost, "/providers", srv.Token, map[string]any{
		"id":           "custom",
		"name":         "Custom",
		"api":          "openai-completions",
		"auth":         "api-key",
		"baseURL":      upstream.URL + "/v1",
		"defaultModel": "m1",
		"headers":      map[string]any{"x-proxy-tenant": "acme-org"},
	}); cc != 200 {
		t.Fatalf("create custom provider: %d %s", cc, cb)
	}
	if sc, _, sb := httpJSON(t, base, http.MethodPost, "/secrets/provider", srv.Token, map[string]any{
		"provider": "custom",
		"apiKey":   savedKey,
	}); sc != 200 {
		t.Fatalf("save custom key: %d %s", sc, sb)
	}
	otherHits.Store(0)
	otherAuth.Store("")
	otherCustomHeader.Store("")
	code, _, body = httpJSON(t, base, http.MethodPost, "/providers/models", srv.Token, map[string]any{
		"provider": "custom",
		"auth":     "none",
		"baseURL":  otherServer.URL + "/v1",
	})
	if code != 200 || !strings.Contains(body, `"other-model"`) {
		t.Fatalf("probe auth=none override on custom provider: %d %s", code, body)
	}
	if gotAuth, _ := otherAuth.Load().(string); gotAuth != "" {
		t.Fatalf("expected Authorization stripped on unsaved auth/baseURL probe, got %q", gotAuth)
	}
	if gotHdr, _ := otherCustomHeader.Load().(string); gotHdr != "" {
		t.Fatalf("expected custom headers stripped on unsaved auth/baseURL probe, got %q", gotHdr)
	}

	// 3) Probing a saved provider with an explicit unsaved apiKey and unsaved baseURL uses the unsaved key only.
	upstreamAuth.Store("")
	code, _, body = httpJSON(t, base, http.MethodPost, "/providers/models", srv.Token, map[string]any{
		"provider": "openai",
		"baseURL":  upstream.URL + "/v1",
		"apiKey":   unsavedKey,
	})
	if code != 200 || !strings.Contains(body, `"probed-1"`) {
		t.Fatalf("probe saved provider with unsaved key+baseURL: %d %s", code, body)
	}
	if got, _ := upstreamAuth.Load().(string); got != "Bearer "+unsavedKey {
		t.Fatalf("expected unsaved key Bearer %s (never savedKey), got %q", unsavedKey, got)
	}
}

func TestProviderPresetsHTTPRoutes(t *testing.T) {
	srv, base, cfg := startSecretsPanel(t)

	// The catalog needs the token like every other route.
	if code, _, _ := httpJSON(t, base, http.MethodGet, "/providers/presets", "", nil); code != 401 {
		t.Fatalf("expected 401 without a token, got %d", code)
	}
	code, _, body := httpReq(t, base, http.MethodGet, "/providers/presets", srv.Token, "", nil)
	if code != 200 {
		t.Fatalf("GET /providers/presets: %d %s", code, body)
	}
	var list struct {
		Presets []struct {
			ID           string `json:"id"`
			Name         string `json:"name"`
			API          string `json:"api"`
			BaseURL      string `json:"baseURL"`
			DefaultModel string `json:"defaultModel"`
			Models       []struct {
				ID string `json:"id"`
			} `json:"models"`
		} `json:"presets"`
	}
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatalf("bad catalog JSON: %v\n%s", err, body)
	}
	if len(list.Presets) != len(vault.ProviderPresets()) || list.Presets[0].Name == "" || list.Presets[0].BaseURL == "" || len(list.Presets[0].Models) == 0 {
		t.Fatalf("unexpected catalog: %s", body)
	}

	// Adding from a preset stores a normal provider and shows up in the status with its models.
	code, _, body = httpJSON(t, base, http.MethodPost, "/providers", srv.Token, map[string]any{"preset": "deepseek"})
	if code != 200 || !strings.Contains(body, `"deepseek"`) || !strings.Contains(body, `"deepseek-v4-pro"`) {
		t.Fatalf("add from preset: %d %s", code, body)
	}
	disk, _ := os.ReadFile(cfg.File())
	if !strings.Contains(string(disk), `"deepseek"`) || strings.Contains(string(disk), "preset") {
		t.Fatalf("providers.json should hold an ordinary entry and no trace of the preset: %s", disk)
	}

	// A taken id, an unknown preset, a stray field, and a key all get a clean 400.
	for name, req := range map[string]map[string]any{
		"taken id":      {"preset": "deepseek"},
		"unknown":       {"preset": "nope"},
		"stray field":   {"preset": "mistral", "api": "anthropic-messages"},
		"inline key":    {"preset": "mistral", "apiKey": "sk-should-not-be-here-0123456789"},
		"bad overrides": {"preset": "mistral", "baseURL": "ftp://x"},
	} {
		code, _, body := httpJSON(t, base, http.MethodPost, "/providers", srv.Token, req)
		if code != 400 || strings.Contains(body, "sk-should-not-be-here") {
			t.Errorf("%s: expected 400, got %d %s", name, code, body)
		}
	}

	// The custom path is unchanged.
	code, _, body = httpJSON(t, base, http.MethodPost, "/providers", srv.Token, map[string]any{
		"id": "gateway", "api": "openai-completions", "baseURL": "https://gw.example.com/v1", "defaultModel": "m",
	})
	if code != 200 || !strings.Contains(body, `"gateway"`) {
		t.Fatalf("custom provider: %d %s", code, body)
	}
}
