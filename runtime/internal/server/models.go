package server

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/vault"
)

// handleProviderModels answers `GET /providers/<id>/models` with what the provider's own models endpoint lists
// now (see provider.ListModels for why). The key is read from the vault here and never leaves the server;
// nothing is stored.
//
// A provider that cannot make requests (no key, locked vault, a base URL that fails the checks) gets the same
// reason the panel already shows for it. One that is asked and refuses is a 502 with its answer, redacted.
func (s *PanelServer) handleProviderModels(w http.ResponseWriter, r *http.Request, id string) {
	secrets := s.opts.Secrets
	if secrets.Config == nil {
		replyVaultError(w, vault.NewError(vault.ErrUnavailable, "Provider configuration store is not enabled."))
		return
	}
	def, ok := secrets.Config.Get(id)
	if !ok {
		replyVaultError(w, vault.NewError(vault.ErrInvalid, fmt.Sprintf("Unknown provider %q.", id)))
		return
	}

	secret := secrets.Vault.ProviderSecret(id)
	if problem := vault.ProblemWith(secrets.Vault, def, secret); problem != nil {
		replyVaultError(w, vault.NewError(vault.ErrInvalid, problem.Message))
		return
	}

	cfg := provider.ResolveProviderConfig(def, secret)
	models, err := provider.ListModels(r.Context(), nil, cfg)
	if err != nil {
		msg := strings.TrimSpace(vault.RedactError(err, cfg.APIKey).Error())
		replyJSON(w, http.StatusBadGateway, map[string]string{"error": msg})
		return
	}
	replyJSON(w, http.StatusOK, map[string]any{"provider": id, "models": models})
}
