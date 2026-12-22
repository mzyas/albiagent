package provider

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

// ModelInfo is one model a provider says it serves.
type ModelInfo struct {
	ID string `json:"id"`
	// ContextWindow is the input window in tokens, when the provider reports it.
	ContextWindow int `json:"contextWindow,omitempty"`
}

const (
	modelListTimeout  = 20 * time.Second
	maxModelListBytes = 8 << 20
	// A provider that keeps saying there is another page is not trusted for more than this many.
	maxModelListPages = 10
	maxModelsListed   = 2000
)

// ListModels asks a provider's own models endpoint what it offers right now, so the model picker does not
// depend on a list that was typed in once and has since gone stale. It makes one authenticated GET (a few for a
// paged answer) and stores nothing. client may be nil for DefaultHTTPClient.
//
// Every wire API has such an endpoint, and its shape is the only part that differs: the OpenAI-style
// `{"data": [...]}` is what most compatible vendors copy, Anthropic pages with `after_id`, and Google pages with
// `pageToken` and lists models that cannot generate text too, which are dropped.
func ListModels(ctx context.Context, client *http.Client, cfg ResolvedProviderConfig) ([]ModelInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, modelListTimeout)
	defer cancel()
	client = guardPlaintextCredentials(httpClientOrDefault(client), cfg.ID, allowPlaintextCredentials(cfg))

	out := []ModelInfo{}
	seen := map[string]bool{}
	cursor := ""
	useFallback := false
	for range maxModelListPages {
		primary, fallback, err := modelsEndpoint(cfg, cursor)
		if err != nil {
			return nil, err
		}
		target := primary
		if useFallback && fallback != "" {
			target = fallback
		}
		body, status, err := getModelsPage(ctx, client, cfg, target)
		if err != nil && cursor == "" && !useFallback && fallback != "" &&
			(status == http.StatusNotFound || status == http.StatusMethodNotAllowed) {
			if fbBody, _, fbErr := getModelsPage(ctx, client, cfg, fallback); fbErr == nil {
				body, err = fbBody, nil
				useFallback = true
			}
		}
		if err != nil {
			return nil, err
		}
		models, next, err := parseModelsPage(cfg.API, body)
		if err != nil {
			return nil, err
		}
		for _, m := range models {
			if m.ID != "" && !seen[m.ID] && len(out) < maxModelsListed {
				seen[m.ID] = true
				out = append(out, m)
			}
		}
		if next == "" || next == cursor || len(out) >= maxModelsListed {
			return out, nil
		}
		cursor = next
	}
	return out, nil
}

// getModelsPage fetches one page of the list from endpoint.
func getModelsPage(ctx context.Context, client *http.Client, cfg ResolvedProviderConfig, endpoint string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("accept", "application/json")
	setModelsAuth(req.Header, cfg)
	applyHeaders(req.Header, cfg.Headers)

	resp, err := client.Do(req)
	if err != nil {
		// For the refusal of plaintextCredentialGuard: its message alone, not the *url.Error around it, which
		// repeats the URL, query and all.
		return nil, 0, wrapBridgeError("", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		detail := readErrorSnippet(resp.Body, 300)
		switch {
		case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed:
			return nil, resp.StatusCode, fmt.Errorf("this provider does not offer a model list (HTTP %d)", resp.StatusCode)
		case detail != "":
			return nil, resp.StatusCode, fmt.Errorf("the provider refused the model list (HTTP %d): %s", resp.StatusCode, detail)
		default:
			return nil, resp.StatusCode, fmt.Errorf("the provider refused the model list (HTTP %d)", resp.StatusCode)
		}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxModelListBytes+1))
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if len(body) > maxModelListBytes {
		return nil, resp.StatusCode, errors.New("the provider's model list is too large")
	}
	return body, resp.StatusCode, nil
}

// modelsEndpoint is the list URL for cfg (and an optional fallback URL for Google/Vertex gateways),
// asking for the most a page holds (the adapters build their own URLs from the same base the same way).
func modelsEndpoint(cfg ResolvedProviderConfig, cursor string) (primary, fallback string, err error) {
	var suffix string
	q := url.Values{}
	switch cfg.API {
	case types.WireAPIAnthropicMessages:
		suffix = "/v1/models"
		q.Set("limit", "1000")
		if cursor != "" {
			q.Set("after_id", cursor)
		}
	case types.WireAPIGoogleGenerativeAI:
		ep, err := parseGoogleBaseURL(cfg.BaseURL)
		if err != nil {
			return "", "", err
		}
		if ep.hasModelsFallback() {
			fallback = ep.modelsURL(cursor, true)
		}
		return ep.modelsURL(cursor, false), fallback, nil
	default:
		suffix = "/models"
	}
	endpoint, err := joinEndpointURL(cfg.BaseURL, suffix)
	if err != nil {
		return "", "", err
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", "", err
	}
	// The base URL may carry a version query (api-version); keep it next to ours.
	merged := u.Query()
	maps.Copy(merged, q)
	u.RawQuery = merged.Encode()
	return u.String(), "", nil
}

// setModelsAuth authenticates the request the way the adapter for the same wire API does.
func setModelsAuth(h http.Header, cfg ResolvedProviderConfig) {
	if cfg.API == types.WireAPIAnthropicMessages {
		h.Set("anthropic-version", anthropicVersionHeader)
	}
	if cfg.Auth == types.AuthModeNone || cfg.APIKey == "" {
		return
	}
	if cfg.Auth != types.AuthModeBearer {
		switch cfg.API {
		case types.WireAPIAnthropicMessages:
			h.Set("x-api-key", cfg.APIKey)
			return
		case types.WireAPIGoogleGenerativeAI:
			h.Set("x-goog-api-key", cfg.APIKey)
			return
		}
	}
	h.Set("authorization", "Bearer "+cfg.APIKey)
}

// flexInt reads a JSON number that some vendors send as a string.
type flexInt int

func (n *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "null" {
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v < 0 || v > 1e9 {
		return nil
	}
	*n = flexInt(v)
	return nil
}

// parseModelsPage reads one page and the cursor for the next ("" when this is the last).
func parseModelsPage(api types.WireAPI, body []byte) ([]ModelInfo, string, error) {
	switch api {
	case types.WireAPIAnthropicMessages:
		var page struct {
			Data []struct {
				ID             string  `json:"id"`
				MaxInputTokens flexInt `json:"max_input_tokens"`
			} `json:"data"`
			HasMore bool   `json:"has_more"`
			LastID  string `json:"last_id"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, "", badModelList(err)
		}
		out := make([]ModelInfo, 0, len(page.Data))
		for _, m := range page.Data {
			out = append(out, ModelInfo{ID: m.ID, ContextWindow: int(m.MaxInputTokens)})
		}
		if page.HasMore {
			return out, page.LastID, nil
		}
		return out, "", nil

	case types.WireAPIGoogleGenerativeAI:
		type googleModelEntry struct {
			Name             string   `json:"name"`
			ID               string   `json:"id"`
			InputTokenLimit  flexInt  `json:"inputTokenLimit"`
			ContextLength    flexInt  `json:"context_length"`
			MaxContextLength flexInt  `json:"max_context_length"`
			ContextWindow    flexInt  `json:"context_window"`
			Methods          []string `json:"supportedGenerationMethods"`
		}
		var page struct {
			Models        []googleModelEntry `json:"models"`
			Data          []googleModelEntry `json:"data"`
			NextPageToken string             `json:"nextPageToken"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, "", badModelList(err)
		}
		entries, preferID := page.Models, false
		if len(entries) == 0 {
			entries, preferID = page.Data, true
		}
		out := make([]ModelInfo, 0, len(entries))
		for _, m := range entries {
			// Embedding and image models are listed too; only those that can generate text are of use here.
			if len(m.Methods) > 0 && !slices.Contains(m.Methods, "generateContent") {
				continue
			}
			rawID := cmp.Or(m.Name, m.ID)
			if preferID {
				rawID = cmp.Or(m.ID, m.Name)
			}
			window := max(int(m.InputTokenLimit), int(m.ContextLength), int(m.MaxContextLength), int(m.ContextWindow))
			out = append(out, ModelInfo{
				ID:            cleanGoogleModelID(rawID),
				ContextWindow: window,
			})
		}
		return out, page.NextPageToken, nil

	default:
		// OpenAI style. The window goes by a different name at each vendor that reports one.
		var page struct {
			Data []struct {
				ID               string  `json:"id"`
				ContextLength    flexInt `json:"context_length"`
				MaxContextLength flexInt `json:"max_context_length"`
				ContextWindow    flexInt `json:"context_window"`
			} `json:"data"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, "", badModelList(err)
		}
		out := make([]ModelInfo, 0, len(page.Data))
		for _, m := range page.Data {
			window := max(int(m.ContextLength), int(m.MaxContextLength), int(m.ContextWindow))
			out = append(out, ModelInfo{ID: m.ID, ContextWindow: window})
		}
		return out, "", nil
	}
}

func badModelList(err error) error {
	return fmt.Errorf("the provider's model list could not be read: %w", err)
}
