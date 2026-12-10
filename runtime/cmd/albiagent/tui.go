package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/fsutil"
	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/server"
	"github.com/mzyas/albiagent/runtime/internal/store"
	"github.com/mzyas/albiagent/runtime/internal/tui"
	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/internal/vault"
)

// TuiIO configures streams and optional test overrides for interactive TUI mode.
type TuiIO struct {
	Stderr           io.Writer
	WorkingDir       string
	ConfigDir        string
	Terminal         tui.TerminalIO
	Protector        vault.KeyProtector
	DisableProtector bool
	Factories        map[string]provider.ProviderFactory
	OnReady          func(controller tui.TuiController)
}

func defaultTuiIO(stderr io.Writer) TuiIO {
	wd, err := os.Getwd()
	if err != nil {
		wd = "."
	}
	return TuiIO{
		Stderr:     stderr,
		WorkingDir: wd,
	}
}

// RunTuiCommand starts the interactive primary-screen Go TUI over SessionManager and SecretManager.
func RunTuiCommand(ctx context.Context, args rootCLIArgs, tio TuiIO) int {
	fail := func(msg string, code int) int {
		if tio.Stderr != nil {
			_, _ = fmt.Fprintf(tio.Stderr, "albiagent: %s\n", msg)
		}
		return code
	}

	var noteMu sync.Mutex
	var ctrl tui.TuiController
	var initialNotices []string
	note := func(msg string) {
		noteMu.Lock()
		c := ctrl
		if c == nil {
			initialNotices = append(initialNotices, msg)
			noteMu.Unlock()
			return
		}
		noteMu.Unlock()
		c.PushNotice(msg)
	}

	explicitMode, err := resolveCLIWorkspaceMode(args)
	if err != nil {
		return fail(err.Error(), 2)
	}

	cwd := ""
	if explicitMode != types.WorkspaceModeNone {
		rawCwd := args.cwd
		if rawCwd == "" {
			rawCwd = tio.WorkingDir
		}
		cwd, err = interactiveWorkspace(rawCwd)
		if err != nil {
			return fail(err.Error(), 1)
		}
	}

	configDir := args.configDir
	if configDir == "" {
		configDir = tio.ConfigDir
	}
	if configDir == "" {
		configDir = fsutil.DefaultConfigDir()
	}

	vstore, err := vault.Open(ctx, vault.VaultStoreOptions{
		Dir:              configDir,
		Protector:        tio.Protector,
		DisableProtector: tio.DisableProtector,
	})
	if err != nil {
		return fail(err.Error(), 1)
	}
	defer vstore.Lock()

	cfg := vault.OpenProviderConfig(vault.ProviderConfigStoreOptions{Dir: configDir})
	reg := provider.CreateVaultRegistry(vstore, tio.Factories, cfg)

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

	providerID := args.provider
	if providerID == "" {
		providerID = defaultProviderID
	}
	modelID := args.model
	if resumed != nil {
		var rNote string
		providerID, modelID, rNote = ResumeChoice(resumed.Meta, reg, defaultProviderID, args.provider, args.model)
		if rNote != "" {
			note(rNote)
		}
	}

	if !cfg.Has(providerID) {
		extra := ""
		if cfgErr := cfg.Error(); cfgErr != "" {
			extra = fmt.Sprintf(" (%s)", cfgErr)
		}
		return fail(fmt.Sprintf("unknown provider %q. Available: %s%s", providerID, strings.Join(cfg.IDs(), ", "), extra), 1)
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
		Provider:             providerID,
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

	secretMgr := vault.NewSecretManager(vault.SecretManagerOptions{
		Vault:  vstore,
		Config: cfg,
		Hook:   server.NewSecretSyncHook(manager, reg, tio.Factories),
	})
	untrackSecrets := server.TrackSecrets(manager, secretMgr)
	defer func() {
		untrackSecrets()
		secretMgr.Dispose()
	}()

	sigCtx, stopSig := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stopSig()

	noteMu.Lock()
	noticesCopy := append([]string(nil), initialNotices...)
	noteMu.Unlock()

	runErr := tui.RunTui(sigCtx, tui.TuiOptions{
		Manager:          manager,
		Secrets:          secretMgr,
		InitialSessionID: managed.ID,
		InitialNotices:   noticesCopy,
		Terminal:         tio.Terminal,
		OnReady: func(c tui.TuiController) {
			noteMu.Lock()
			ctrl = c
			noteMu.Unlock()
			if tio.OnReady != nil {
				tio.OnReady(c)
			}
		},
	})

	shutCtx, cancelShut := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelShut()
	_ = manager.Dispose(shutCtx)

	if runErr != nil {
		return fail(runErr.Error(), 1)
	}
	return 0
}
