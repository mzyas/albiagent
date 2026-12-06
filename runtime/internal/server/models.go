package server

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/vault"
)

// handleProviderModels answers `GET /providers/<id>/models` with what the provider's own models endpoint lists
// now, so the picker does not rely on a list that was written once and has since gone stale. The key is read
// from the vault here and never leaves the server; nothing is stored.
//
// A provider that cannot make requests (no key, locked vault, a base URL that fails the checks) gets the same
// reason the panel already shows for it. One that is asked and refuses is a 502 with its answer, redacted.
func (s *PanelServer) handleProviderModels(w http.ResponseWriter, r *http.Request, id string, replyErr func(error)) {
	secrets := s.opts.Secrets
	if secrets.Config == nil {
		replyErr(vault.NewError(vault.ErrUnavailable, "Provider configuration store is not enabled."))
		return
	}
	def, ok := secrets.Config.Get(id)
	if !ok {
		replyErr(vault.NewError(vault.ErrInvalid, fmt.Sprintf("Unknown provider %q.", id)))
		return
	}

	var secret *vault.ProviderSecret
	if secrets.Vault.State() == vault.StateUnlocked {
		if all, err := secrets.Vault.Read(); err == nil {
			if entry, found := all.Providers[id]; found {
				secret = &entry
			}
		}
	}
	if problem := vault.ProblemWith(secrets.Vault, def, secret); problem != nil {
		replyErr(vault.NewError(vault.ErrInvalid, problem.Message))
		return
	}

	cfg := provider.ResolveProviderConfig(def, secret)
	models, err := provider.ListModels(r.Context(), nil, cfg)
	if err != nil {
		msg := strings.TrimSpace(vault.RedactError(err, cfg.APIKey).Error())
		replyJSON(w, http.StatusBadGateway, map[string]string{"error": msg})
		return
	}
	if models == nil {
		models = []provider.ModelInfo{}
	}
	replyJSON(w, http.StatusOK, map[string]any{"provider": id, "models": models})
}
