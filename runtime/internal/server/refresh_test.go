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
	mgr := NewSessionManager(ManagerOptions{Registry: reg, Provider: "local", Cwd: root})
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
