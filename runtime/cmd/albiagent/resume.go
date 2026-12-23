package main

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/mzyas/albiagent/runtime/internal/fsutil"
	"github.com/mzyas/albiagent/runtime/internal/server"
	"github.com/mzyas/albiagent/runtime/internal/store"
	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/internal/vault"
)

// chooseStart works out what a run begins with, the same for --prompt, --web and --tui: the saved session it continues
// (nil for a new one) and its workspace (no roots without one). The folder the command runs in is where a new session
// works and where --continue looks; a saved session brings its own (server.ResumeWorkspace). asked is what
// resolveCLIWorkspaceMode made of args. The error is meant to be shown as it is.
func chooseStart(st *store.SessionStore, args rootCLIArgs, asked types.WorkspaceMode, workingDir string, note func(string)) (resumed *store.LoadedSession, roots []types.WorkspaceRoot, mode types.WorkspaceMode, err error) {
	dir := cmp.Or(args.cwd, workingDir)
	var cwd string
	if args.resume == nil && asked != types.WorkspaceModeNone {
		if cwd, err = workspaceFolder(dir); err != nil {
			return nil, nil, "", err
		}
	}
	resumed, choiceNote, err := ChooseSession(st, args.continueLast, args.resume, cwd)
	if err != nil {
		return nil, nil, "", errors.New(storeErrMessage(err))
	}
	if choiceNote != "" {
		note(choiceNote)
	}
	if resumed == nil {
		return nil, types.SingleRoot(cwd), cmp.Or(asked, types.WorkspaceModeCoding), nil
	}
	if resumed.Skipped > 0 {
		note(fmt.Sprintf("%d unreadable line(s) in the saved session were skipped", resumed.Skipped))
	}

	saved := resumed.Meta.Cwd
	var folders []string
	if args.cwd != "" || (saved == "" && asked != "" && asked != types.WorkspaceModeNone) {
		folder, err := workspaceFolder(dir)
		if err != nil {
			return nil, nil, "", err
		}
		folders = []string{folder}
	}
	roots, mode, err = server.ResumeWorkspace(resumed.Meta, folders, asked)
	if err != nil {
		return nil, nil, "", err
	}
	cwd = types.RootsCwd(roots)
	switch {
	case len(roots) > 1:
		note(fmt.Sprintf("that session works in several folders: %s", strings.Join(types.RootPaths(roots), ", ")))
	case saved == "" && cwd != "":
		note(fmt.Sprintf("that session had no workspace; it now works in %s", cwd))
	case !fsutil.SameDir(saved, cwd):
		note(fmt.Sprintf("that session's folder %s is gone; it now works in %s", saved, cwd))
	case cwd != "" && args.cwd == "" && !fsutil.SameDir(cwd, workingDir):
		note(fmt.Sprintf("that session works in %s, not in the current folder", cwd))
	}
	return resumed, roots, mode, nil
}

// workspaceFolder checks a folder named on the command line by the rules for a session's workspace. Those take only an
// absolute path; on the command line a relative one is fine.
func workspaceFolder(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", errors.New("invalid workspace directory")
	}
	return server.CheckWorkspace(abs)
}

// ChooseSession resolves --resume <id> or --continue against SessionStore.
func ChooseSession(st *store.SessionStore, continueLast bool, resumeID *string, cwd string) (*store.LoadedSession, string, error) {
	if resumeID != nil {
		loaded, err := st.Load(*resumeID)
		if err != nil {
			return nil, "", err
		}
		return &loaded, "", nil
	}
	if !continueLast {
		return nil, "", nil
	}
	latest, err := st.Latest(types.RootPaths(types.SingleRoot(cwd)))
	if err != nil {
		return nil, "", err
	}
	if latest == nil {
		if cwd == "" {
			return nil, "no earlier no-workspace session; starting a new one", nil
		}
		return nil, "no earlier session in this directory; starting a new one", nil
	}
	loaded, err := st.Load(latest.ID)
	if err != nil {
		return nil, "", err
	}
	return &loaded, "", nil
}

// ResumeChoice picks the provider and optional pinned model for a resumed session.
func ResumeChoice(
	meta store.SessionMeta,
	registry types.ProviderLookup,
	fallback string,
	explicitProvider string,
	explicitModel string,
) (provider, model, note string) {
	return server.ResumeChoice(meta, registry, fallback, explicitProvider, explicitModel)
}

// resolveInteractiveProvider picks and validates the initial provider/model for TUI and Web modes. The provider is
// "" when none can be used yet; a model asked for with --model is still returned and waits for the first one.
func resolveInteractiveProvider(
	args rootCLIArgs,
	resumed *store.LoadedSession,
	reg types.ProviderLookup,
	vstore *vault.VaultStore,
	cfg *vault.ProviderConfigStore,
	note func(string),
) (providerID, modelID, errMsg string) {
	fallbackProvider := vault.FirstConfiguredProvider(vstore, cfg)
	providerID = args.provider
	if providerID == "" {
		providerID = fallbackProvider
	}
	modelID = args.model
	if resumed != nil {
		var rNote string
		providerID, modelID, rNote = ResumeChoice(resumed.Meta, reg, fallbackProvider, args.provider, args.model)
		if rNote != "" && note != nil {
			note(rNote)
		}
	}
	if providerID != "" && !cfg.Has(providerID) {
		extra := ""
		if cfgErr := cfg.Error(); cfgErr != "" {
			extra = fmt.Sprintf(" (%s)", cfgErr)
		}
		return "", "", fmt.Sprintf("unknown provider %q. Available: %s%s", providerID, strings.Join(cfg.IDs(), ", "), extra)
	}
	if providerID == "" && modelID != "" && note != nil {
		until := "you configure a provider"
		if vstore.NeedsUnlock() {
			until = "you unlock the vault"
		}
		note(fmt.Sprintf("no provider can run %s yet; it will be used once %s", modelID, until))
	}
	return providerID, modelID, ""
}
