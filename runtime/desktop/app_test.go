package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/server"
	"github.com/mzyas/albiagent/runtime/internal/store"
	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/internal/vault"
)

func TestValidateExternalURL(t *testing.T) {
	for _, raw := range []string{
		"https://example.com",
		"  http://example.com:8080/path?q=1#frag  ",
		"HTTPS://EXAMPLE.COM/Case",
		"mailto:user@example.com",
		"MAILTO:user@example.com?subject=hi",
	} {
		got, err := validateExternalURL(raw)
		if err != nil {
			t.Errorf("validateExternalURL(%q) unexpected error: %v", raw, err)
		}
		if got == "" {
			t.Errorf("validateExternalURL(%q) returned empty url", raw)
		}
	}

	for name, tc := range map[string]struct {
		raw  string
		want string
	}{
		"empty":         {"", "blocked external url scheme"},
		"relative":      {"/sessions", "blocked external url scheme"},
		"javascript":    {"javascript:alert(1)", "blocked external url scheme"},
		"file":          {"file:///etc/passwd", "blocked external url scheme"},
		"data":          {"data:text/html,<h1>hi</h1>", "blocked external url scheme"},
		"ftp":           {"ftp://example.com/file", "blocked external url scheme"},
		"wails":         {"wails://wails/", "blocked external url scheme"},
		"http no host":  {"http:///etc/passwd", "missing host"},
		"https no host": {"https://", "missing host"},
		"empty mailto":  {"mailto:", "mailto url is empty"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := validateExternalURL(tc.raw)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("validateExternalURL(%q) = (%q, %v), want error containing %q", tc.raw, got, err, tc.want)
			}
		})
	}
}

func TestDesktopBindingsRequireReadyContext(t *testing.T) {
	app := NewApp()

	if err := app.OpenExternal("javascript:alert(1)"); err == nil || !strings.Contains(err.Error(), "blocked") {
		t.Fatalf("OpenExternal(javascript) = %v, want blocked scheme error", err)
	}
	if err := app.OpenExternal("http:///no-host"); err == nil || !strings.Contains(err.Error(), "missing host") {
		t.Fatalf("OpenExternal(no-host) = %v, want missing host error", err)
	}
	if err := app.OpenExternal("https://example.com"); err == nil || !strings.Contains(err.Error(), "not ready") {
		t.Fatalf("OpenExternal(valid before startup) = %v, want not ready error", err)
	}
	if _, err := app.PickDirectory(""); err == nil || !strings.Contains(err.Error(), "not ready") {
		t.Fatalf("PickDirectory(before startup) = %v, want not ready error", err)
	}
}

// initialWorkspace is resolveInitialWorkspace with the folders as one text.
func initialWorkspace(ss *store.SessionStore, vstore *vault.VaultStore, cfg *vault.ProviderConfigStore) (string, types.WorkspaceMode, string) {
	roots, mode, providerID := resolveInitialWorkspace(ss, vstore, cfg)
	return strings.Join(types.RootPaths(roots), " + "), mode, providerID
}

func recordTestSession(t *testing.T, ss *store.SessionStore, providerID, model string, folders []string, mode types.WorkspaceMode, at int64) {
	t.Helper()
	rec := ss.Record(providerID, model, types.NameRoots(folders), store.RecordingOptions{WorkspaceMode: mode})
	rec.RecordEvent(types.HistoryEvent{
		Type: types.HistoryEventMessage,
		Node: &types.HistoryNode{
			ID: "m1",
			At: at,
			Message: types.Message{
				ID:      "m1",
				Role:    "user",
				Content: []types.ContentPart{{Type: "text", Text: "hello"}},
			},
		},
	})
	rec.Stop()
}

func TestResolveInitialWorkspace(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	cfgDir := filepath.Join(root, "cfg")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := vault.OpenProviderConfig(vault.ProviderConfigStoreOptions{Dir: cfgDir})
	emptyVault, err := vault.Open(ctx, vault.VaultStoreOptions{Dir: filepath.Join(root, "empty-vault"), DisableProtector: true})
	if err != nil {
		t.Fatal(err)
	}
	vstore, err := vault.Open(ctx, vault.VaultStoreOptions{Dir: cfgDir, DisableProtector: true})
	if err != nil {
		t.Fatal(err)
	}
	pass := "desktop-test-pass"
	if err := vstore.Initialize(ctx, &pass); err != nil {
		t.Fatal(err)
	}
	openaiKey := "sk-openai-test"
	if err := vstore.UpdateProvider(ctx, "openai", vault.ProviderPatch{APIKey: &openaiKey}); err != nil {
		t.Fatal(err)
	}

	olderDir := filepath.Join(root, "older")
	missingDir := filepath.Join(root, "missing")
	for _, d := range []string{olderDir, missingDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	ss := store.NewSessionStore(filepath.Join(root, "sessions"))
	recordTestSession(t, ss, "openai", "gpt-5", []string{olderDir}, types.WorkspaceModeGeneral, 1000)
	recordTestSession(t, ss, "anthropic", "claude-sonnet-4", []string{missingDir}, types.WorkspaceModeCoding, 2000)
	if err := os.RemoveAll(missingDir); err != nil {
		t.Fatal(err)
	}

	cwd, mode, prov := initialWorkspace(ss, vstore, cfg)
	if cwd != olderDir || mode != types.WorkspaceModeGeneral || prov != "openai" {
		t.Fatalf("skipping deleted newest workspace: got (%q, %q, %q), want (%q, %q, %q)", cwd, mode, prov, olderDir, types.WorkspaceModeGeneral, "openai")
	}

	// With no configured provider in the vault, even a saved session's unconfigured provider yields "".
	cwd, mode, prov = initialWorkspace(ss, emptyVault, cfg)
	if cwd != olderDir || mode != types.WorkspaceModeGeneral || prov != "" {
		t.Fatalf("unconfigured vault: got (%q, %q, %q), want (%q, %q, %q)", cwd, mode, prov, olderDir, types.WorkspaceModeGeneral, "")
	}

	// A newer session with an unknown provider keeps its workspace and falls back to the first configured provider.
	unknownProvDir := filepath.Join(root, "unknown-prov")
	if err := os.MkdirAll(unknownProvDir, 0o700); err != nil {
		t.Fatal(err)
	}
	recordTestSession(t, ss, "no-such-provider", "m", []string{unknownProvDir}, types.WorkspaceModeCoding, 3000)

	cwd, mode, prov = initialWorkspace(ss, vstore, cfg)
	if cwd != unknownProvDir || mode != types.WorkspaceModeCoding || prov != "openai" {
		t.Fatalf("unknown provider fallback: got (%q, %q, %q), want (%q, %q, %q)", cwd, mode, prov, unknownProvDir, types.WorkspaceModeCoding, "openai")
	}

	// A newer session with several folders passes on all of them.
	recordTestSession(t, ss, "openai", "gpt-5", []string{unknownProvDir, olderDir}, types.WorkspaceModeGeneral, 3500)
	if cwd, _, _ = initialWorkspace(ss, vstore, cfg); cwd != unknownProvDir+" + "+olderDir {
		t.Fatalf("several folders: got %q", cwd)
	}

	// A newer session with WorkspaceModeNone resolves cleanly to ("", none).
	recordTestSession(t, ss, "openai", "gpt-5", nil, types.WorkspaceModeNone, 4000)
	cwd, mode, prov = initialWorkspace(ss, vstore, cfg)
	if cwd != "" || mode != types.WorkspaceModeNone || prov != "openai" {
		t.Fatalf("none workspace session: got (%q, %q, %q), want (%q, %q, %q)", cwd, mode, prov, "", types.WorkspaceModeNone, "openai")
	}

	// Empty session store falls back cleanly to WorkspaceModeNone and "" when no provider is configured.
	emptySS := store.NewSessionStore(filepath.Join(root, "empty-sessions"))
	cwd, mode, prov = initialWorkspace(emptySS, emptyVault, cfg)
	if cwd != "" || mode != types.WorkspaceModeNone || prov != "" {
		t.Fatalf("empty store + empty vault fallback: got (%q, %q, %q), want (%q, %q, %q)", cwd, mode, prov, "", types.WorkspaceModeNone, "")
	}
	cwd, mode, prov = initialWorkspace(emptySS, vstore, cfg)
	if cwd != "" || mode != types.WorkspaceModeNone || prov != "openai" {
		t.Fatalf("empty store + configured vault fallback: got (%q, %q, %q), want (%q, %q, %q)", cwd, mode, prov, "", types.WorkspaceModeNone, "openai")
	}
}

// A locked vault hides every key, so it says nothing against the provider of the last session.
func TestResolveInitialWorkspaceKeepsTheLastProviderWhileTheVaultIsLocked(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	vstore, err := vault.Open(ctx, vault.VaultStoreOptions{Dir: root, DisableProtector: true})
	if err != nil {
		t.Fatal(err)
	}
	pass, key := "desktop-locked-pass", "sk-test"
	if err := vstore.Initialize(ctx, &pass); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"anthropic", "openai"} {
		if err := vstore.UpdateProvider(ctx, id, vault.ProviderPatch{APIKey: &key}); err != nil {
			t.Fatal(err)
		}
	}
	vstore.Lock()
	cfg := vault.OpenProviderConfig(vault.ProviderConfigStoreOptions{Dir: root})
	ss := store.NewSessionStore(filepath.Join(root, "sessions"))
	recordTestSession(t, ss, "openai", "gpt-5", nil, types.WorkspaceModeNone, 1000)

	if _, _, prov := resolveInitialWorkspace(ss, vstore, cfg); prov != "openai" {
		t.Fatalf("locked vault: got provider %q, want openai", prov)
	}
}

func TestShutdownUnblocksWaitReadyAndIsIdempotent(t *testing.T) {
	app := NewApp()
	done := make(chan BootstrapInfo, 1)
	go func() {
		done <- app.GetBootstrap()
	}()

	// Give GetBootstrap a moment to enter waitReady before shutdown wakes it.
	time.Sleep(50 * time.Millisecond)

	app.shutdown(context.Background())
	app.shutdown(context.Background())

	select {
	case info := <-done:
		if info.BaseURL != "" || info.Token != "" {
			t.Fatalf("expected empty bootstrap after shutdown, got %+v", info)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown did not unblock GetBootstrap waiting on kernel readiness")
	}
}

func TestStartupExitsImmediatelyWhenAlreadyClosed(t *testing.T) {
	app := NewApp()
	app.shutdown(context.Background())

	done := make(chan struct{})
	go func() {
		app.startup(context.Background())
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("startup hung after shutdown")
	}

	if got := app.GetBootstrap(); got != (BootstrapInfo{}) {
		t.Fatalf("expected empty bootstrap when closed before startup, got %+v", got)
	}
	if app.appCtx() != nil {
		t.Fatalf("expected nil appCtx when closed before startup")
	}
}

func TestGetBootstrapReturnsPanelInfo(t *testing.T) {
	app := NewApp()
	app.mu.Lock()
	app.panel = &server.PanelServer{Addr: testAPIOrigin[len("http://"):], Token: "tok-123"}
	app.mu.Unlock()
	app.markReady()

	info := app.GetBootstrap()
	if info.BaseURL != testAPIOrigin || info.Token != "tok-123" {
		t.Fatalf("got %+v, want BaseURL=%q Token=%q", info, testAPIOrigin, "tok-123")
	}
}
