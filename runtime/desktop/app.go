package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/fsutil"
	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/server"
	"github.com/mzyas/albiagent/runtime/internal/store"
	"github.com/mzyas/albiagent/runtime/internal/tools"
	"github.com/mzyas/albiagent/runtime/internal/vault"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

const defaultProviderID = "anthropic"

// BootstrapInfo supplies the loopback API/SSE address and session token to the WebView.
type BootstrapInfo struct {
	BaseURL string `json:"baseUrl"`
	Token   string `json:"token"`
}

// App hosts the in-process Albiagent Go kernel and exposes minimal desktop bindings to the panel.
type App struct {
	ctx context.Context

	mu             sync.Mutex
	vstore         *vault.VaultStore
	manager        *server.SessionManager
	secretMgr      *vault.SecretManager
	untrackSecrets func()
	panel          *server.PanelServer

	// ready closes once startKernel has returned, whether it worked or not. On Windows Wails runs OnStartup in
	// its own goroutine while the WebView is already loading the page, so whatever needs the kernel's port waits.
	ready     chan struct{}
	readyOnce sync.Once
}

func NewApp() *App {
	return &App{ready: make(chan struct{})}
}

// kernelStartTimeout bounds how long the page, or a bootstrap call, waits for the kernel to come up.
const kernelStartTimeout = 30 * time.Second

func (a *App) markReady() {
	a.readyOnce.Do(func() { close(a.ready) })
}

// waitReady returns once the kernel has started (or failed to), ctx is done, or kernelStartTimeout has passed.
func (a *App) waitReady(ctx context.Context) {
	timer := time.NewTimer(kernelStartTimeout)
	defer timer.Stop()
	select {
	case <-a.ready:
	case <-ctx.Done():
	case <-timer.C:
	}
}

// apiBaseURL is the origin of the in-process loopback server, or "" when the kernel is not running.
func (a *App) apiBaseURL() string {
	a.mu.Lock()
	panel := a.panel
	a.mu.Unlock()
	if panel == nil {
		return ""
	}
	return "http://" + panel.Addr
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx

	err := a.startKernel(ctx)
	a.markReady()
	if err != nil {
		_, _ = wailsruntime.MessageDialog(ctx, wailsruntime.MessageDialogOptions{
			Type:    wailsruntime.ErrorDialog,
			Title:   "Albiagent",
			Message: fmt.Sprintf("Failed to start Albiagent kernel: %v", err),
		})
		wailsruntime.Quit(ctx)
	}
}

func (a *App) startKernel(ctx context.Context) error {
	configDir := fsutil.DefaultConfigDir()

	vstore, err := vault.Open(ctx, vault.VaultStoreOptions{
		Dir: configDir,
	})
	if err != nil {
		return err
	}

	cfg := vault.OpenProviderConfig(vault.ProviderConfigStoreOptions{Dir: configDir})
	reg := provider.CreateVaultRegistry(vstore, nil, cfg)
	ss := store.NewSessionStore(fsutil.DefaultSessionsDir(configDir))

	cwd, providerID := resolveInitialWorkspace(ss, cfg)
	if cwd == "" {
		vstore.Lock()
		return errors.New("could not determine a valid workspace directory")
	}

	vaultSecrets, err := vault.NewSecretResolver(vstore)
	if err != nil {
		vstore.Lock()
		return err
	}

	saveEnabled := true
	manager := server.NewSessionManager(server.ManagerOptions{
		Registry:      reg,
		Tools:         tools.BuiltinTools(),
		AutoApprove:   []core.Risk{core.RiskRead},
		Store:         ss,
		Save:          &saveEnabled,
		Provider:      providerID,
		Cwd:           cwd,
		Artifacts:     store.NewFileArtifactStore(fsutil.DefaultArtifactsDir(configDir)),
		SkillsDir:     fsutil.DefaultSkillsDir(configDir),
		McpConfigFile: fsutil.DefaultMcpConfigFile(configDir),
		Secrets:       vaultSecrets,
	})

	if _, err := manager.Create(ctx, server.CreateSessionOptions{
		Cwd:      cwd,
		Provider: providerID,
	}); err != nil {
		_ = manager.Dispose(context.Background())
		vstore.Lock()
		return err
	}

	secretMgr := vault.NewSecretManager(vault.SecretManagerOptions{
		Vault:  vstore,
		Config: cfg,
		Hook:   server.NewSecretSyncHook(manager, reg, nil),
	})
	untrackSecrets := server.TrackSecrets(manager, secretMgr)

	srv, err := server.StartPanelServer(manager, server.PanelServerOptions{
		Port:           0,
		Secrets:        secretMgr,
		AllowedOrigins: wailsAllowedOrigins(),
	})
	if err != nil {
		untrackSecrets()
		secretMgr.Dispose()
		_ = manager.Dispose(context.Background())
		vstore.Lock()
		return err
	}

	a.mu.Lock()
	a.vstore = vstore
	a.manager = manager
	a.secretMgr = secretMgr
	a.untrackSecrets = untrackSecrets
	a.panel = srv
	a.mu.Unlock()
	return nil
}

func (a *App) shutdown(_ context.Context) {
	a.mu.Lock()
	panel := a.panel
	manager := a.manager
	untrack := a.untrackSecrets
	secretMgr := a.secretMgr
	vstore := a.vstore
	a.panel = nil
	a.manager = nil
	a.untrackSecrets = nil
	a.secretMgr = nil
	a.vstore = nil
	a.mu.Unlock()

	shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	if panel != nil {
		_ = panel.Close(shutCtx)
	}
	if manager != nil {
		_ = manager.Dispose(shutCtx)
	}
	if untrack != nil {
		untrack()
	}
	if secretMgr != nil {
		secretMgr.Dispose()
	}
	if vstore != nil {
		vstore.Lock()
	}
}

// GetBootstrap returns the in-process loopback server URL and auth token. It waits for the kernel to
// start, so a page that loads before OnStartup has finished still gets a real answer.
func (a *App) GetBootstrap() BootstrapInfo {
	a.waitReady(context.Background())
	a.mu.Lock()
	panel := a.panel
	a.mu.Unlock()
	if panel == nil {
		return BootstrapInfo{}
	}
	return BootstrapInfo{
		BaseURL: a.apiBaseURL(),
		Token:   panel.Token,
	}
}

// PickDirectory opens the native folder picker and returns the chosen path, or "" if cancelled.
func (a *App) PickDirectory(startIn string) (string, error) {
	opts := wailsruntime.OpenDialogOptions{
		Title: "Select Workspace Folder",
	}
	if trimmed := strings.TrimSpace(startIn); trimmed != "" {
		if info, err := os.Stat(trimmed); err == nil && info.IsDir() {
			opts.DefaultDirectory = trimmed
		}
	}
	return wailsruntime.OpenDirectoryDialog(a.ctx, opts)
}

// OpenExternal opens only http, https, or mailto links in the system browser.
func (a *App) OpenExternal(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return err
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "mailto":
		wailsruntime.BrowserOpenURL(a.ctx, u.String())
		return nil
	default:
		return errors.New("blocked external url scheme")
	}
}

func resolveInitialWorkspace(ss *store.SessionStore, cfg *vault.ProviderConfigStore) (string, string) {
	providerID := defaultProviderID
	if !cfg.Has(providerID) {
		if ids := cfg.IDs(); len(ids) > 0 {
			providerID = ids[0]
		}
	}

	if metas, err := ss.List(store.ListFilter{}); err == nil {
		for _, meta := range metas {
			if valid, err := server.CheckWorkspace(meta.Cwd); err == nil {
				if meta.Provider != "" && cfg.Has(meta.Provider) {
					providerID = meta.Provider
				}
				return valid, providerID
			}
		}
	}

	if home, err := os.UserHomeDir(); err == nil {
		if valid, err := server.CheckWorkspace(home); err == nil {
			return valid, providerID
		}
	}
	if wd, err := os.Getwd(); err == nil {
		if abs, err := filepath.Abs(wd); err == nil {
			if valid, err := server.CheckWorkspace(abs); err == nil {
				return valid, providerID
			}
		}
	}
	return "", providerID
}

// wailsAllowedOrigins are the origins Wails gives the page: http://wails.localhost on Windows and
// wails://wails on macOS and Linux (startURL in wails/v2/internal/frontend/desktop/*/frontend.go).
func wailsAllowedOrigins() []string {
	return []string{"http://wails.localhost", "wails://wails"}
}
