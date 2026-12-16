package main

import (
	"fmt"
	"strings"

	"github.com/mzyas/albiagent/runtime/internal/server"
	"github.com/mzyas/albiagent/runtime/internal/store"
	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/internal/vault"
)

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
	var latest *store.SessionMeta
	var err error
	if cwd == "" {
		list, lerr := st.List(store.ListFilter{})
		if lerr != nil {
			return nil, "", lerr
		}
		for i := range list {
			if list[i].Cwd == "" {
				latest = &list[i]
				break
			}
		}
	} else {
		latest, err = st.Latest(cwd)
		if err != nil {
			return nil, "", err
		}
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
