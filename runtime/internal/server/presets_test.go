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

func TestProviderModelsHTTPRoute(t *testing.T) {
	ctx := context.Background()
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

	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "cfg")
	wsDir := filepath.Join(tmp, "ws")
	_ = os.MkdirAll(cfgDir, 0o700)
	_ = os.MkdirAll(wsDir, 0o755)
	vstore, err := vault.Open(ctx, vault.VaultStoreOptions{Dir: cfgDir, Protector: vault.NewMemoryKeyProtector(true)})
	if err != nil {
		t.Fatal(err)
	}
	defer vstore.Lock()
	cfg := vault.OpenProviderConfig(vault.ProviderConfigStoreOptions{Dir: cfgDir})
	reg := provider.CreateVaultRegistry(vstore, nil, cfg)
	mgr := NewSessionManager(ManagerOptions{Registry: reg, Tools: tools.BuiltinTools(), Provider: "anthropic", Cwd: wsDir})
	defer func() { _ = mgr.Dispose(ctx) }()
	if _, err := mgr.Create(ctx, CreateSessionOptions{}); err != nil {
		t.Fatal(err)
	}
	sm := vault.NewSecretManager(vault.SecretManagerOptions{Vault: vstore, Config: cfg, Hook: NewSecretSyncHook(mgr, reg, nil)})
	defer sm.Dispose()
	untrack := TrackSecrets(mgr, sm)
	defer untrack()
	srv, err := StartPanelServer(mgr, PanelServerOptions{Secrets: sm})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close(ctx) }()
	base := "http://" + srv.Addr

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

func TestProviderPresetsHTTPRoutes(t *testing.T) {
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
	defer vstore.Lock()
	cfg := vault.OpenProviderConfig(vault.ProviderConfigStoreOptions{Dir: cfgDir})
	reg := provider.CreateVaultRegistry(vstore, nil, cfg)

	mgr := NewSessionManager(ManagerOptions{Registry: reg, Tools: tools.BuiltinTools(), Provider: "anthropic", Cwd: wsDir})
	defer func() { _ = mgr.Dispose(ctx) }()
	if _, err := mgr.Create(ctx, CreateSessionOptions{}); err != nil {
		t.Fatal(err)
	}
	sm := vault.NewSecretManager(vault.SecretManagerOptions{Vault: vstore, Config: cfg, Hook: NewSecretSyncHook(mgr, reg, nil)})
	defer sm.Dispose()
	untrack := TrackSecrets(mgr, sm)
	defer untrack()

	srv, err := StartPanelServer(mgr, PanelServerOptions{Secrets: sm})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close(ctx) }()
	base := "http://" + srv.Addr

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
