package provider

import (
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
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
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
	client = httpClientOrDefault(client)

	var out []ModelInfo
	seen := map[string]bool{}
	cursor := ""
	for range maxModelListPages {
		body, err := getModelsPage(ctx, client, cfg, cursor)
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
		if next == "" || next == cursor {
			return out, nil
		}
		cursor = next
	}
	return out, nil
}

// getModelsPage fetches one page of the list. cursor is "" for the first page.
func getModelsPage(ctx context.Context, client *http.Client, cfg ResolvedProviderConfig, cursor string) ([]byte, error) {
	endpoint, err := modelsEndpoint(cfg, cursor)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("accept", "application/json")
	setModelsAuth(req.Header, cfg)
	applyHeaders(req.Header, cfg.Headers)

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		detail := readErrorSnippet(resp.Body, 300)
		switch {
		case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed:
			return nil, fmt.Errorf("this provider does not offer a model list (HTTP %d)", resp.StatusCode)
		case detail != "":
			return nil, fmt.Errorf("the provider refused the model list (HTTP %d): %s", resp.StatusCode, detail)
		default:
			return nil, fmt.Errorf("the provider refused the model list (HTTP %d)", resp.StatusCode)
		}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxModelListBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxModelListBytes {
		return nil, errors.New("the provider's model list is too large")
	}
	return body, nil
}

// modelsEndpoint is the list URL for cfg, asking for the most a page holds (the adapters build their own URLs
// from the same base the same way).
func modelsEndpoint(cfg ResolvedProviderConfig, cursor string) (string, error) {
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
		suffix = "/models"
		q.Set("pageSize", "1000")
		if cursor != "" {
			q.Set("pageToken", cursor)
		}
	default:
		suffix = "/models"
	}
	endpoint, err := joinEndpointURL(cfg.BaseURL, suffix)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	// The base URL may carry a version query (api-version); keep it next to ours.
	merged := u.Query()
	maps.Copy(merged, q)
	u.RawQuery = merged.Encode()
	return u.String(), nil
}

// setModelsAuth authenticates the request the way the adapter for the same wire API does.
func setModelsAuth(h http.Header, cfg ResolvedProviderConfig) {
	if cfg.Auth == types.AuthModeNone || cfg.APIKey == "" {
		if cfg.API == types.WireAPIAnthropicMessages {
			h.Set("anthropic-version", anthropicVersionHeader)
		}
		return
	}
	switch cfg.API {
	case types.WireAPIAnthropicMessages:
		h.Set("anthropic-version", anthropicVersionHeader)
		if cfg.Auth == types.AuthModeBearer {
			h.Set("authorization", "Bearer "+cfg.APIKey)
		} else {
			h.Set("x-api-key", cfg.APIKey)
		}
	case types.WireAPIGoogleGenerativeAI:
		if cfg.Auth == types.AuthModeBearer {
			h.Set("authorization", "Bearer "+cfg.APIKey)
		} else {
			h.Set("x-goog-api-key", cfg.APIKey)
		}
	default:
		h.Set("authorization", "Bearer "+cfg.APIKey)
	}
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
				DisplayName    string  `json:"display_name"`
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
			out = append(out, ModelInfo{ID: m.ID, Name: m.DisplayName, ContextWindow: int(m.MaxInputTokens)})
		}
		if page.HasMore {
			return out, page.LastID, nil
		}
		return out, "", nil

	case types.WireAPIGoogleGenerativeAI:
		var page struct {
			Models []struct {
				Name            string   `json:"name"`
				DisplayName     string   `json:"displayName"`
				InputTokenLimit flexInt  `json:"inputTokenLimit"`
				Methods         []string `json:"supportedGenerationMethods"`
			} `json:"models"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, "", badModelList(err)
		}
		out := make([]ModelInfo, 0, len(page.Models))
		for _, m := range page.Models {
			// Embedding and image models are listed too; only those that can generate text are of use here.
			if len(m.Methods) > 0 && !slices.Contains(m.Methods, "generateContent") {
				continue
			}
			out = append(out, ModelInfo{
				ID:            strings.TrimPrefix(m.Name, "models/"),
				Name:          m.DisplayName,
				ContextWindow: int(m.InputTokenLimit),
			})
		}
		return out, page.NextPageToken, nil

	default:
		// OpenAI style. The window goes by a different name at each vendor that reports one.
		var page struct {
			Data []struct {
				ID               string  `json:"id"`
				Name             string  `json:"name"`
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
			name := m.Name
			if name == m.ID {
				name = ""
			}
			out = append(out, ModelInfo{ID: m.ID, Name: name, ContextWindow: window})
		}
		return out, "", nil
	}
}

func badModelList(err error) error {
	return fmt.Errorf("the provider's model list could not be read: %w", err)
}
