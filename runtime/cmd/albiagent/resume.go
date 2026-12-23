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
// (nil for a new one) and its workspace (no roots without one). The folders named with --cwd, else the one the command
// runs in, are where a new session works and where --continue looks; a saved session brings its own
// (server.ResumeWorkspace). asked is what resolveCLIWorkspaceMode made of args. The error is meant to be shown as it is.
func chooseStart(st *store.SessionStore, args rootCLIArgs, asked types.WorkspaceMode, workingDir string, note func(string)) (resumed *store.LoadedSession, roots []types.WorkspaceRoot, mode types.WorkspaceMode, err error) {
	named := len(args.folders) > 0
	folders := args.folders
	if !named {
		folders = []string{workingDir}
	}
	if args.resume == nil && asked != types.WorkspaceModeNone {
		if roots, err = workspaceFolders(folders); err != nil {
			return nil, nil, "", err
		}
	}
	resumed, choiceNote, err := ChooseSession(st, args.continueLast, args.resume, types.RootPaths(roots))
	if err != nil {
		return nil, nil, "", errors.New(storeErrMessage(err))
	}
	if choiceNote != "" {
		note(choiceNote)
	}
	if resumed == nil {
		return nil, roots, cmp.Or(asked, types.WorkspaceModeCoding), nil
	}
	if resumed.Skipped > 0 {
		note(fmt.Sprintf("%d unreadable line(s) in the saved session were skipped", resumed.Skipped))
	}

	saved := resumed.Meta.Workspace()
	var wanted []string // --continue has found a session in the very folders that were named
	if args.resume != nil && (named || (len(saved) == 0 && asked != "" && asked != types.WorkspaceModeNone)) {
		if roots, err = workspaceFolders(folders); err != nil {
			return nil, nil, "", err
		}
		wanted = types.RootPaths(roots)
	}
	roots, mode, err = server.ResumeWorkspace(resumed.Meta, wanted, asked)
	if err != nil {
		return nil, nil, "", err
	}
	where := types.ListRoots(roots)
	switch {
	case len(roots) == 0:
	case len(saved) == 0:
		note("that session had no workspace; it now works in " + where)
	case !types.SameRoots(saved, roots):
		note(fmt.Sprintf("that session's folder %s is gone; it now works in %s", saved[0].Path, where))
	case !named && len(roots) > 1:
		note("that session works in several folders: " + where)
	case !named && !fsutil.SameDir(roots[0].Path, workingDir):
		note(fmt.Sprintf("that session works in %s, not in the current folder", where))
	}
	return resumed, roots, mode, nil
}

// workspaceFolders checks the folders named on the command line by the rules for a session's workspace. Those take only
// absolute paths; on the command line a relative one is fine.
func workspaceFolders(dirs []string) ([]types.WorkspaceRoot, error) {
	paths := make([]string, len(dirs))
	for i, dir := range dirs {
		var err error
		if paths[i], err = filepath.Abs(dir); err != nil {
			return nil, errors.New("invalid workspace directory")
		}
	}
	return server.CheckWorkspaces(paths)
}

// ChooseSession resolves --resume <id>, or --continue for these folders, against SessionStore.
func ChooseSession(st *store.SessionStore, continueLast bool, resumeID *string, folders []string) (*store.LoadedSession, string, error) {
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
	latest, err := st.Latest(folders)
	if err != nil {
		return nil, "", err
	}
	if latest == nil {
		switch len(folders) {
		case 0:
			return nil, "no earlier no-workspace session; starting a new one", nil
		case 1:
			return nil, "no earlier session in this directory; starting a new one", nil
		default:
			return nil, "no earlier session in exactly these folders; starting a new one", nil
		}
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
