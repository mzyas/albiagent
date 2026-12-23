package server

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/internal/vault"
)

// A turn can start between the vault change and the refresh of its session. The hook must then keep
// asking to be called again, or the session stays on the old keys.
func TestVaultRefreshWaitsForATurnThatStartedUnderIt(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	providers := `{"providers":{"local":{"name":"Local","api":"openai-completions","baseURL":"http://127.0.0.1:1/v1","auth":"none","defaultModel":"m1"}}}`
	if err := os.WriteFile(filepath.Join(root, "providers.json"), []byte(providers), 0o600); err != nil {
		t.Fatal(err)
	}
	vstore, err := vault.Open(ctx, vault.VaultStoreOptions{Dir: root, DisableProtector: true})
	if err != nil {
		t.Fatal(err)
	}
	cfg := vault.OpenProviderConfig(vault.ProviderConfigStoreOptions{Dir: root})

	asked, release := make(chan struct{}), make(chan struct{})
	var duringLookup atomic.Pointer[func()]
	factories := map[string]provider.ProviderFactory{
		"local": func(provider.ResolvedProviderConfig) types.Provider {
			if fn := duringLookup.Swap(nil); fn != nil {
				(*fn)()
			}
			return provider.NewScriptedProvider([]provider.ScriptStep{{
				Text: "ok",
				DelayFn: func(context.Context) error {
					close(asked)
					<-release
					return nil
				},
			}}, "local")
		},
	}
	reg := provider.CreateVaultRegistry(vstore, factories, cfg)
	mgr := NewSessionManager(ManagerOptions{Registry: reg, Provider: "local", DefaultFolders: []string{root}})
	t.Cleanup(func() { _ = mgr.Dispose(ctx) })
	managed, err := mgr.Create(ctx, CreateSessionOptions{})
	if err != nil {
		t.Fatal(err)
	}

	sent := make(chan error, 1)
	start := func() {
		go func() { sent <- managed.Session.Send(ctx, "hi") }()
		<-asked
	}
	duringLookup.Store(&start)
	waiting := NewSecretSyncHook(mgr, reg, factories).RefreshIdleSessions(vstore, cfg)
	close(release)
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
	if !waiting {
		t.Error("the refresh a running turn refused was dropped")
	}
}

func TestUnsetSessionAutoAttachesWhenProviderConfigured(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	vstore, err := vault.Open(ctx, vault.VaultStoreOptions{Dir: root, DisableProtector: true})
	if err != nil {
		t.Fatal(err)
	}
	cfg := vault.OpenProviderConfig(vault.ProviderConfigStoreOptions{Dir: root})
	reg := provider.CreateVaultRegistry(vstore, nil, cfg)

	mgr := NewSessionManager(ManagerOptions{
		Registry:        reg,
		DefaultProvider: func() string { return vault.FirstConfiguredProvider(vstore, cfg) },
		DefaultFolders:  []string{root},
	})
	t.Cleanup(func() { _ = mgr.Dispose(ctx) })

	// With an empty vault, a new session starts in the explicit unset ("No model") state.
	managed, err := mgr.Create(ctx, CreateSessionOptions{})
	if err != nil {
		t.Fatalf("Create with empty vault failed: %v", err)
	}
	if managed.Session.ProviderID() != "" || managed.Session.Model() != "" {
		t.Fatalf("expected empty provider/model, got %q / %q", managed.Session.ProviderID(), managed.Session.Model())
	}

	hook := NewSecretSyncHook(mgr, reg, nil)
	if ids := hook.ActiveProviderIDs(); len(ids) != 0 {
		t.Fatalf("expected no active provider IDs for unset session, got %v", ids)
	}

	sm := vault.NewSecretManager(vault.SecretManagerOptions{
		Vault:  vstore,
		Config: cfg,
		Hook:   hook,
	})
	defer sm.Dispose()

	pass := "auto-attach-pass"
	if _, err := sm.Unlock(ctx, pass); err != nil {
		t.Fatal(err)
	}
	// Unlocking an empty vault keeps the session unset.
	if managed.Session.ProviderID() != "" {
		t.Fatalf("expected session to stay unset after empty unlock, got %q", managed.Session.ProviderID())
	}

	// Saving an OpenAI key with a custom default model & thinkingEffort attaches the idle session.
	key := "sk-openai-auto"
	model := "gpt-5-mini"
	effort := "medium"
	if _, err := sm.SetProvider(ctx, vault.ProviderUpdate{
		Provider:       "openai",
		APIKey:         &key,
		Model:          &model,
		ThinkingEffort: &effort,
	}); err != nil {
		t.Fatal(err)
	}
	if managed.Session.ProviderID() != "openai" || managed.Session.Model() != "gpt-5-mini" {
		t.Fatalf("expected auto-attach to openai/gpt-5-mini, got %q / %q", managed.Session.ProviderID(), managed.Session.Model())
	}
}

// `--model` without `--provider` names a model before anything can say which provider will run it.
func TestUnsetSessionKeepsTheAskedModelUntilAProviderAttaches(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	pass := "pending-model-pass"
	key := "sk-openai-pending"
	vstore, err := vault.Open(ctx, vault.VaultStoreOptions{Dir: root, DisableProtector: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := vstore.Initialize(ctx, &pass); err != nil {
		t.Fatal(err)
	}
	if err := vstore.UpdateProvider(ctx, "openai", vault.ProviderPatch{APIKey: &key}); err != nil {
		t.Fatal(err)
	}
	vstore.Lock()

	cfg := vault.OpenProviderConfig(vault.ProviderConfigStoreOptions{Dir: root})
	reg := provider.CreateVaultRegistry(vstore, nil, cfg)
	mgr := NewSessionManager(ManagerOptions{
		Registry:        reg,
		DefaultProvider: func() string { return vault.FirstConfiguredProvider(vstore, cfg) },
		DefaultFolders:  []string{root},
	})
	t.Cleanup(func() { _ = mgr.Dispose(ctx) })
	asked, err := mgr.Create(ctx, CreateSessionOptions{Model: "gpt-5.2"})
	if err != nil {
		t.Fatalf("Create with a model and a locked vault: %v", err)
	}
	plain, err := mgr.Create(ctx, CreateSessionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if asked.Session.ProviderID() != "" || asked.Session.Model() != "" {
		t.Fatalf("expected an unset session, got %q / %q", asked.Session.ProviderID(), asked.Session.Model())
	}

	sm := vault.NewSecretManager(vault.SecretManagerOptions{Vault: vstore, Config: cfg, Hook: NewSecretSyncHook(mgr, reg, nil)})
	defer sm.Dispose()
	if _, err := sm.Unlock(ctx, pass); err != nil {
		t.Fatal(err)
	}
	if asked.Session.ProviderID() != "openai" || asked.Session.Model() != "gpt-5.2" {
		t.Errorf("after unlock: got %q / %q, want openai / gpt-5.2", asked.Session.ProviderID(), asked.Session.Model())
	}
	if plain.Session.ProviderID() != "openai" || plain.Session.Model() != types.OpenAIDefaultModel {
		t.Errorf("a session without a model: got %q / %q, want the provider default", plain.Session.ProviderID(), plain.Session.Model())
	}
}
