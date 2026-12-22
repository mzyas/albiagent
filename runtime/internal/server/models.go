package server

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/types"
	"github.com/mzyas/albiagent/runtime/internal/vault"
)

// handleProviderModels answers `GET /providers/<id>/models` with what the provider's own models endpoint lists
// now (see provider.ListModels for why). The key is read from the vault here and never leaves the server;
// nothing is stored.
//
// A provider that cannot make requests (no key, locked vault, a base URL that fails the checks) gets the same
// reason the panel already shows for it. One that is asked and refuses is a 502 with its answer, redacted. A
// key that would go over plain http:// to another machine is a 400 and is never sent: vault.ProblemWith says so
// for a saved provider, and the provider's client refuses it for a probe of unsaved values
// (provider.ErrPlaintextCredentials).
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
	replyProviderModels(w, r, id, cfg)
}

// handleProbeProviderModels answers `POST /providers/models` by querying a provider's models endpoint using
// unsaved connection details (and optionally falling back to a saved provider's definition and vault key).
// Nothing is persisted, and any error is redacted against the key used.
func (s *PanelServer) handleProbeProviderModels(w http.ResponseWriter, r *http.Request, body map[string]any) {
	secrets := s.opts.Secrets

	readStr := func(key string) (string, bool, error) {
		raw, exists := body[key]
		if !exists || raw == nil {
			return "", false, nil
		}
		str, ok := raw.(string)
		if !ok {
			return "", false, vault.NewError(vault.ErrInvalid, key+" must be a string.")
		}
		return str, true, nil
	}

	provID, _, err := readStr("provider")
	if err != nil {
		replyVaultError(w, err)
		return
	}
	rawAPI, hasAPI, err := readStr("api")
	if err != nil {
		replyVaultError(w, err)
		return
	}
	rawAuth, hasAuth, err := readStr("auth")
	if err != nil {
		replyVaultError(w, err)
		return
	}
	rawBaseURL, hasBaseURL, err := readStr("baseURL")
	if err != nil {
		replyVaultError(w, err)
		return
	}
	rawAPIKey, hasAPIKey, err := readStr("apiKey")
	if err != nil {
		replyVaultError(w, err)
		return
	}

	provID = strings.TrimSpace(provID)
	var cfg provider.ResolvedProviderConfig
	var existingDef *vault.ResolvedProviderDefinition
	var savedSecret *vault.ProviderSecret
	var savedBaseURL string
	if provID != "" {
		if secrets.Config == nil {
			replyVaultError(w, vault.NewError(vault.ErrUnavailable, "Provider configuration store is not enabled."))
			return
		}
		def, ok := secrets.Config.Get(provID)
		if !ok {
			replyVaultError(w, vault.NewError(vault.ErrInvalid, fmt.Sprintf("Unknown provider %q.", provID)))
			return
		}
		existingDef = &def
		if secrets.Vault != nil {
			savedSecret = secrets.Vault.ProviderSecret(provID)
		}
		cfg = provider.ResolveProviderConfig(def, savedSecret)
		savedBaseURL = cfg.BaseURL
	} else {
		cfg.Auth = types.AuthModeAPIKey
	}

	if hasAPI && strings.TrimSpace(rawAPI) != "" {
		api, ok := parseWireAPI(strings.TrimSpace(rawAPI))
		if !ok {
			replyVaultError(w, vault.NewError(vault.ErrInvalid, fmt.Sprintf("Unsupported wire API %q.", rawAPI)))
			return
		}
		cfg.API = api
	}
	if cfg.API == "" {
		replyVaultError(w, vault.NewError(vault.ErrInvalid, "api is required when provider is not specified."))
		return
	}

	if hasAuth && strings.TrimSpace(rawAuth) != "" {
		auth, ok := parseAuthMode(strings.TrimSpace(rawAuth))
		if !ok {
			replyVaultError(w, vault.NewError(vault.ErrInvalid, fmt.Sprintf("Unsupported auth mode %q.", rawAuth)))
			return
		}
		cfg.Auth = auth
	}

	if hasBaseURL {
		trimmed := strings.TrimSpace(rawBaseURL)
		if trimmed != "" {
			if _, uerr := vault.ParseBaseURL(trimmed, "The base URL", cfg.API); uerr != nil {
				replyVaultError(w, uerr)
				return
			}
			cfg.BaseURL = trimmed
		} else if existingDef != nil {
			cfg.BaseURL = existingDef.BaseURL
		} else {
			cfg.BaseURL = ""
		}
	}
	if cfg.BaseURL == "" {
		replyVaultError(w, vault.NewError(vault.ErrInvalid, "Base URL is required."))
		return
	}
	if _, uerr := vault.ParseBaseURL(cfg.BaseURL, "The base URL", cfg.API); uerr != nil {
		replyVaultError(w, uerr)
		return
	}

	suppliedAPIKey := false
	if hasAPIKey {
		trimmed := strings.TrimSpace(rawAPIKey)
		if trimmed != "" {
			if strings.ContainsAny(trimmed, " \t\r\n") {
				replyVaultError(w, vault.NewError(vault.ErrInvalid, "The API key must not contain whitespace."))
				return
			}
			cfg.APIKey = trimmed
			suppliedAPIKey = true
		}
	}
	if cfg.Auth == types.AuthModeNone {
		cfg.APIKey = ""
	}

	if existingDef != nil && (cfg.BaseURL != savedBaseURL || cfg.API != existingDef.API || cfg.Auth != existingDef.Auth) {
		cfg.Headers = nil
		if !suppliedAPIKey {
			cfg.APIKey = ""
			if cfg.Auth != types.AuthModeNone {
				replyVaultError(w, vault.NewError(vault.ErrInvalid, "Save the new Base URL first, or enter an API key to probe it."))
				return
			}
		}
	}

	if cfg.Auth != types.AuthModeNone && cfg.APIKey == "" {
		if existingDef != nil {
			if problem := vault.ProblemWith(secrets.Vault, *existingDef, savedSecret); problem != nil {
				replyVaultError(w, vault.NewError(vault.ErrInvalid, problem.Message))
				return
			}
		}
		replyVaultError(w, vault.NewError(vault.ErrInvalid, "Enter or save an API key first."))
		return
	}

	replyProviderModels(w, r, provID, cfg)
}

func replyProviderModels(w http.ResponseWriter, r *http.Request, id string, cfg provider.ResolvedProviderConfig) {
	models, err := provider.ListModels(r.Context(), nil, cfg)
	if err != nil {
		status := http.StatusBadGateway
		if errors.Is(err, provider.ErrPlaintextCredentials) {
			status = http.StatusBadRequest // refused here: the provider was never asked
		}
		msg := strings.TrimSpace(vault.RedactError(err, cfg.APIKey).Error())
		replyJSON(w, status, map[string]string{"error": msg})
		return
	}
	res := map[string]any{"models": models}
	if id != "" {
		res["provider"] = id
	}
	replyJSON(w, http.StatusOK, res)
}

func parseWireAPI(raw string) (types.WireAPI, bool) {
	switch types.WireAPI(raw) {
	case types.WireAPIAnthropicMessages,
		types.WireAPIOpenAICompletions,
		types.WireAPIOpenAIResponses,
		types.WireAPIGoogleGenerativeAI:
		return types.WireAPI(raw), true
	default:
		return "", false
	}
}

func parseAuthMode(raw string) (types.ProviderAuthMode, bool) {
	switch types.ProviderAuthMode(raw) {
	case types.AuthModeAPIKey, types.AuthModeBearer, types.AuthModeNone:
		return types.ProviderAuthMode(raw), true
	default:
		return "", false
	}
}
