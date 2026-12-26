package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/fsutil"
	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/server"
	"github.com/mzyas/albiagent/runtime/internal/store"
	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/internal/vault"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// BootstrapInfo supplies the loopback API/SSE address and session token to the WebView.
type BootstrapInfo struct {
	BaseURL string `json:"baseUrl"`
	Token   string `json:"token"`
}

// App hosts the in-process Albiagent Go kernel and exposes minimal desktop bindings to the panel.
type App struct {
	mu             sync.Mutex
	ctx            context.Context
	closed         bool
	startCancel    context.CancelFunc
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

func (a *App) appCtx() context.Context {
	a.mu.Lock()
	ctx := a.ctx
	a.mu.Unlock()
	return ctx
}

func (a *App) focusWindow() {
	ctx := a.appCtx()
	if ctx == nil {
		return
	}
	wailsruntime.WindowUnminimise(ctx)
	wailsruntime.WindowShow(ctx)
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
	startCtx, cancel := context.WithCancel(ctx)
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		cancel()
		a.markReady()
		return
	}
	a.ctx = ctx
	a.startCancel = cancel
	a.mu.Unlock()

	err := a.startKernel(startCtx)

	a.mu.Lock()
	a.startCancel = nil
	closed := a.closed
	a.mu.Unlock()
	cancel()
	a.markReady()

	if err != nil && !closed {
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

	roots, wsMode, providerID := resolveInitialWorkspace(ss, vstore, cfg)

	vaultSecrets, err := vault.NewSecretResolver(vstore)
	if err != nil {
		vstore.Lock()
		return err
	}

	var reportedSaveErr atomic.Bool
	saveEnabled := true
	manager := server.NewSessionManager(server.ManagerOptions{
		Registry:             reg,
		AutoApprove:          []core.Risk{core.RiskRead},
		Store:                ss,
		Projects:             store.NewProjectStore(fsutil.DefaultProjectsFile(configDir)),
		Save:                 &saveEnabled,
		AutoCompact:          core.DefaultAutoCompact(),
		DefaultProvider:      func() string { return vault.FirstConfiguredProvider(vstore, cfg) },
		DefaultFolders:       types.RootPaths(roots),
		DefaultWorkspaceMode: types.WorkspaceModeNone,
		Artifacts:            store.NewFileArtifactStore(fsutil.DefaultArtifactsDir(configDir)),
		SnapshotsDir:         fsutil.DefaultSnapshotsDir(configDir),
		SkillsDir:            fsutil.DefaultSkillsDir(configDir),
		McpConfigFile:        fsutil.DefaultMcpConfigFile(configDir),
		HooksConfigFile:      fsutil.DefaultHooksConfigFile(configDir),
		Secrets:              vaultSecrets,
		OnPackError: func(id string, perr error) {
			log.Printf("albiagent desktop: could not load %s: %v", id, perr)
		},
		OnSaveError: func(serr error) {
			if reportedSaveErr.CompareAndSwap(false, true) {
				log.Printf("albiagent desktop: could not save conversation: %v", serr)
			}
		},
	})

	if _, err := manager.Create(ctx, server.CreateSessionOptions{
		Folders:       types.RootPaths(roots),
		WorkspaceMode: wsMode,
		Provider:      providerID,
	}); err != nil {
		disposeKernel(nil, manager, nil, nil, vstore)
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
		disposeKernel(nil, manager, untrackSecrets, secretMgr, vstore)
		return err
	}

	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		disposeKernel(srv, manager, untrackSecrets, secretMgr, vstore)
		return context.Canceled
	}
	a.vstore = vstore
	a.manager = manager
	a.secretMgr = secretMgr
	a.untrackSecrets = untrackSecrets
	a.panel = srv
	a.mu.Unlock()
	return nil
}

func disposeKernel(
	panel *server.PanelServer,
	manager *server.SessionManager,
	untrack func(),
	secretMgr *vault.SecretManager,
	vstore *vault.VaultStore,
) {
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

func (a *App) shutdown(_ context.Context) {
	a.mu.Lock()
	a.closed = true
	a.ctx = nil
	cancel := a.startCancel
	a.startCancel = nil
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

	if cancel != nil {
		cancel()
	}
	a.markReady()

	disposeKernel(panel, manager, untrack, secretMgr, vstore)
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
		BaseURL: "http://" + panel.Addr,
		Token:   panel.Token,
	}
}

// PickDirectory opens the native folder picker and returns the chosen path, or "" if cancelled.
func (a *App) PickDirectory(startIn string) (string, error) {
	ctx := a.appCtx()
	if ctx == nil {
		return "", errors.New("desktop window is not ready")
	}
	opts := wailsruntime.OpenDialogOptions{
		Title: "Select Workspace Folder",
	}
	if trimmed := strings.TrimSpace(startIn); trimmed != "" {
		if info, err := os.Stat(trimmed); err == nil && info.IsDir() {
			opts.DefaultDirectory = trimmed
		}
	}
	return wailsruntime.OpenDirectoryDialog(ctx, opts)
}

func validateExternalURL(rawURL string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", err
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		if u.Host == "" {
			return "", errors.New("external url missing host")
		}
		return u.String(), nil
	case "mailto":
		if u.Opaque == "" && u.Host == "" && u.Path == "" {
			return "", errors.New("external mailto url is empty")
		}
		return u.String(), nil
	default:
		return "", errors.New("blocked external url scheme")
	}
}

// OpenExternal opens only http, https, or mailto links in the system browser.
func (a *App) OpenExternal(rawURL string) error {
	target, err := validateExternalURL(rawURL)
	if err != nil {
		return err
	}
	ctx := a.appCtx()
	if ctx == nil {
		return errors.New("desktop window is not ready")
	}
	wailsruntime.BrowserOpenURL(ctx, target)
	return nil
}

func resolveInitialWorkspace(ss *store.SessionStore, vstore *vault.VaultStore, cfg *vault.ProviderConfigStore) ([]types.WorkspaceRoot, types.WorkspaceMode, string) {
	providerID := vault.FirstConfiguredProvider(vstore, cfg)
	isUsable := func(id string) bool {
		if id == "" || cfg == nil {
			return false
		}
		def, ok := cfg.Get(id)
		if !ok {
			return false
		}
		prob := vault.ProviderProblemFor(vstore, def)
		return prob == nil || prob.Cause == vault.ProblemCauseLocked
	}

	if metas, err := ss.List(store.ListFilter{}); err == nil {
		for _, meta := range metas {
			if meta.WorkspaceMode == types.WorkspaceModeNone || meta.Cwd == "" {
				if isUsable(meta.Provider) {
					providerID = meta.Provider
				}
				return nil, types.WorkspaceModeNone, providerID
			}
			if roots, err := server.CheckWorkspaces(types.RootPaths(meta.Workspace())); err == nil {
				if isUsable(meta.Provider) {
					providerID = meta.Provider
				}
				mode := meta.WorkspaceMode
				if mode == "" {
					mode = types.WorkspaceModeCoding
				}
				return roots, mode, providerID
			}
		}
	}

	return nil, types.WorkspaceModeNone, providerID
}

// wailsAllowedOrigins are the origins Wails gives the page: http://wails.localhost on Windows and
// wails://wails on macOS and Linux (startURL in wails/v2/internal/frontend/desktop/*/frontend.go).
func wailsAllowedOrigins() []string {
	return []string{"http://wails.localhost", "wails://wails"}
}
