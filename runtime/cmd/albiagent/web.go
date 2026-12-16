package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/fsutil"
	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/server"
	"github.com/mzyas/albiagent/runtime/internal/store"
	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/internal/vault"
)

// WebIO configures streams and optional test overrides for `--web` panel server mode.
type WebIO struct {
	Stdout           io.Writer
	Stderr           io.Writer
	WorkingDir       string
	ConfigDir        string
	PublicDir        string
	PanelHTML        []byte
	Protector        vault.KeyProtector
	DisableProtector bool
	Factories        map[string]provider.ProviderFactory
	OnReady          func(url string)
}

func defaultWebIO(stdout, stderr io.Writer) WebIO {
	wd, err := os.Getwd()
	if err != nil {
		wd = "."
	}
	return WebIO{
		Stdout:     stdout,
		Stderr:     stderr,
		WorkingDir: wd,
	}
}

// interactiveWorkspace checks the folder of `--web` and `--tui` by the rules for a session's
// workspace. Those take only an absolute path; on the command line a relative one is fine.
func interactiveWorkspace(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", errors.New("invalid workspace directory")
	}
	return server.CheckWorkspace(abs)
}

// RunWebCommand starts the loopback HTTP/SSE panel server and waits for ctx cancellation or SIGINT/SIGTERM.
func RunWebCommand(ctx context.Context, args rootCLIArgs, wio WebIO) int {
	fail := func(msg string, code int) int {
		_, _ = fmt.Fprintf(wio.Stderr, "albiagent: %s\n", msg)
		return code
	}
	note := func(msg string) {
		_, _ = fmt.Fprintf(wio.Stderr, "albiagent: %s\n", msg)
	}

	port, err := ParsePort(args.port)
	if err != nil {
		return fail(err.Error(), 2)
	}

	explicitMode, err := resolveCLIWorkspaceMode(args)
	if err != nil {
		return fail(err.Error(), 2)
	}

	cwd := ""
	if explicitMode != types.WorkspaceModeNone {
		rawCwd := args.cwd
		if rawCwd == "" {
			rawCwd = wio.WorkingDir
		}
		cwd, err = interactiveWorkspace(rawCwd)
		if err != nil {
			return fail(err.Error(), 1)
		}
	}

	configDir := args.configDir
	if configDir == "" {
		configDir = wio.ConfigDir
	}
	if configDir == "" {
		configDir = fsutil.DefaultConfigDir()
	}

	vstore, err := vault.Open(ctx, vault.VaultStoreOptions{
		Dir:              configDir,
		Protector:        wio.Protector,
		DisableProtector: wio.DisableProtector,
	})
	if err != nil {
		return fail(err.Error(), 1)
	}
	defer vstore.Lock()

	cfg := vault.OpenProviderConfig(vault.ProviderConfigStoreOptions{Dir: configDir})
	reg := provider.CreateVaultRegistry(vstore, wio.Factories, cfg)

	ss := store.NewSessionStore(fsutil.DefaultSessionsDir(configDir))
	resumed, choiceNote, err := ChooseSession(ss, args.continueLast, args.resume, cwd)
	if err != nil {
		if se, ok := errors.AsType[*store.Error](err); ok {
			return fail(se.Message, 1)
		}
		return fail("could not read the saved sessions", 1)
	}
	if choiceNote != "" {
		note(choiceNote)
	}
	if resumed != nil {
		if resumed.Skipped > 0 {
			note(fmt.Sprintf("%d unreadable line(s) in the saved session were skipped", resumed.Skipped))
		}
		if explicitMode == "" && args.cwd == "" && resumed.Meta.WorkspaceMode == types.WorkspaceModeNone {
			cwd = ""
		} else if !store.SameDir(resumed.Meta.Cwd, cwd) {
			if resumed.Meta.Cwd == "" {
				note(fmt.Sprintf("that session had no workspace; tools now work in %s", cwd))
			} else {
				note(fmt.Sprintf("that session ran in %s; tools now work in %s (change it with --cwd)", resumed.Meta.Cwd, cwd))
			}
		}
	}

	wsMode := explicitMode
	if wsMode == "" {
		if resumed != nil && resumed.Meta.WorkspaceMode != "" {
			wsMode = resumed.Meta.WorkspaceMode
		} else if cwd == "" {
			wsMode = types.WorkspaceModeNone
		} else {
			wsMode = types.WorkspaceModeCoding
		}
	}

	providerID, modelID, provErr := resolveInteractiveProvider(args, resumed, reg, vstore, cfg, note)
	if provErr != "" {
		return fail(provErr, 1)
	}

	autoApprove := []core.Risk{core.RiskRead}
	if args.yolo {
		autoApprove = []core.Risk{core.RiskRead, core.RiskWrite, core.RiskExec}
	}

	vaultSecrets, err := vault.NewSecretResolver(vstore)
	if err != nil {
		return fail(err.Error(), 1)
	}

	var reportedSaveErr atomic.Bool
	saveEnabled := !args.noSave
	manager := server.NewSessionManager(server.ManagerOptions{
		Registry:             reg,
		AutoApprove:          autoApprove,
		Store:                ss,
		Save:                 &saveEnabled,
		AutoCompact:          autoCompactFor(args),
		Provider:             args.provider,
		DefaultProvider:      func() string { return vault.FirstConfiguredProvider(vstore, cfg) },
		Cwd:                  cwd,
		DefaultWorkspaceMode: wsMode,
		Artifacts:            store.NewFileArtifactStore(fsutil.DefaultArtifactsDir(configDir)),
		SnapshotsDir:         fsutil.DefaultSnapshotsDir(configDir),
		SkillsDir:            fsutil.DefaultSkillsDir(configDir),
		McpConfigFile:        fsutil.DefaultMcpConfigFile(configDir),
		HooksConfigFile:      fsutil.DefaultHooksConfigFile(configDir),
		Secrets:              vaultSecrets,
		OnPackError: func(id string, perr error) {
			note(fmt.Sprintf("could not load %s (%s)", id, perr.Error()))
		},
		OnSaveError: func(serr error) {
			if reportedSaveErr.CompareAndSwap(false, true) {
				note(fmt.Sprintf("could not save the conversation (%s); it continues unsaved", serr.Error()))
			}
		},
	})

	var managed *server.ManagedSession
	if resumed != nil {
		managed, err = manager.Open(ctx, resumed.Meta.ID, server.OpenOverrides{
			Cwd:           cwd,
			WorkspaceMode: wsMode,
			Provider:      providerID,
			Model:         modelID,
		})
	} else {
		managed, err = manager.Create(ctx, server.CreateSessionOptions{
			Cwd:           cwd,
			WorkspaceMode: wsMode,
			Provider:      providerID,
			Model:         modelID,
		})
	}
	if err != nil {
		_ = manager.Dispose(context.Background())
		return fail(err.Error(), 1)
	}
	sess := managed.Session

	secretMgr := vault.NewSecretManager(vault.SecretManagerOptions{
		Vault:  vstore,
		Config: cfg,
		Hook:   server.NewSecretSyncHook(manager, reg, wio.Factories),
	})
	untrackSecrets := server.TrackSecrets(manager, secretMgr)
	defer func() {
		untrackSecrets()
		secretMgr.Dispose()
	}()

	unwatchLog := manager.Each(func(s *core.Session, _ string) func() {
		where := func() string {
			if len(manager.Sessions()) > 1 {
				if s.Cwd() == "" {
					return " [no workspace]"
				}
				return fmt.Sprintf(" [%s]", filepath.Base(s.Cwd()))
			}
			return ""
		}
		return s.On(func(ev core.LoggedEvent) {
			switch ev.Type {
			case core.EventToolCall:
				_, _ = fmt.Fprintf(wio.Stderr, "[tool]%s %s\n", where(), ev.Name)
			case core.EventApprovalRequest:
				_, _ = fmt.Fprintf(wio.Stderr, "[approval needed]%s %s (%s) — answer it in the panel\n", where(), ev.Name, ev.Risk)
			case core.EventError:
				_, _ = fmt.Fprintf(wio.Stderr, "[error]%s %s\n", where(), ev.Message)
			}
		})
	})
	defer unwatchLog()

	panel, err := server.StartPanelServer(manager, server.PanelServerOptions{
		Port:      port,
		PublicDir: wio.PublicDir,
		PanelHTML: wio.PanelHTML,
		Secrets:   secretMgr,
	})
	if err != nil {
		_ = manager.Dispose(context.Background())
		return fail(err.Error(), 1)
	}

	vaultLine := formatWebVaultLine(vstore, cfg, sess.ProviderID())
	configLine := ""
	if cfgErr := cfg.Error(); cfgErr != "" {
		configLine = fmt.Sprintf("Providers: %s\n", cfgErr)
	}
	var sessionLine string
	switch {
	case args.noSave:
		sessionLine = "Session: not saved (--no-save)"
	case resumed != nil:
		sessionLine = fmt.Sprintf("Session: %s (continued, %d messages so far)", managed.ID, resumed.Meta.MessageCount)
	default:
		sessionLine = fmt.Sprintf("Session: %s (saved from your first message)", managed.ID)
	}

	modelHeader := "no model configured"
	if sess.ProviderID() != "" {
		if sess.Model() != "" {
			modelHeader = fmt.Sprintf("%s · %s", sess.ProviderID(), sess.Model())
		} else {
			modelHeader = sess.ProviderID()
		}
	}
	_, _ = fmt.Fprintf(
		wio.Stdout,
		"Albiagent kernel running (%s)\n%s\n%s%s\nGUI panel: %s\nPress Ctrl+C to stop.\n",
		modelHeader, vaultLine, configLine, sessionLine, panel.URL,
	)
	if wio.OnReady != nil {
		wio.OnReady(panel.URL)
	}

	sigCtx, stopSig := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stopSig()
	<-sigCtx.Done()

	shutCtx, cancelShut := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelShut()
	_ = panel.Close(shutCtx)
	_ = manager.Dispose(shutCtx)
	return 0
}

func formatWebVaultLine(v *vault.VaultStore, cfg *vault.ProviderConfigStore, providerID string) string {
	if verr := v.Error(); verr != "" {
		return "Vault: " + verr
	}
	def, hasDef := cfg.Get(providerID)
	if hasDef && def.Auth == types.AuthModeNone && v.State() != vault.StateUnlocked {
		return fmt.Sprintf("Vault: %s (%s requires no API key)", v.State(), providerID)
	}
	switch v.State() {
	case vault.StateUninitialized:
		return `Vault: empty — add API keys under "API Keys" in the panel`
	case vault.StateLocked:
		return `Vault: locked — unlock it under "API Keys" in the panel`
	}
	if hasDef {
		if prob := vault.ProviderProblemFor(v, def); prob != nil {
			if prob.Cause == vault.ProblemCauseBaseURL {
				return "Vault: " + prob.Message
			}
			return fmt.Sprintf("Vault: no %s key — add it in the panel", providerID)
		}
	} else if providerID == "" {
		return fmt.Sprintf(`Vault: unlocked (%s) — no provider configured; add API keys under "API Keys" in the panel`, v.Protection())
	}
	return fmt.Sprintf("Vault: unlocked (%s)", v.Protection())
}
