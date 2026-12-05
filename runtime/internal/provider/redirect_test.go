package provider

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

func TestAdaptersFollowRedirectsOnlyWithinTheOrigin(t *testing.T) {
	const key = "redirect-test-key-0123456789"
	adapters := map[string]func(baseURL string) types.Provider{
		"anthropic": func(u string) types.Provider { return NewAnthropicProvider(AnthropicOptions{BaseURL: u, APIKey: key}) },
		"openai":    func(u string) types.Provider { return NewOpenAIProvider(OpenAIOptions{BaseURL: u, APIKey: key}) },
		"responses": func(u string) types.Provider {
			return NewOpenAIResponsesProvider(OpenAIResponsesOptions{BaseURL: u, APIKey: key})
		},
		"google": func(u string) types.Provider { return NewGoogleProvider(GoogleOptions{BaseURL: u, APIKey: key}) },
	}
	request := types.TurnRequest{
		Model:    "m",
		Messages: []types.Message{{Role: "user", Content: []types.ContentPart{{Type: "text", Text: "private prompt"}}}},
	}

	var leaked atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		leaked.Add(1)
		w.WriteHeader(http.StatusTeapot)
	}))
	defer elsewhere.Close()

	for name, adapter := range adapters {
		// Another port on the same host is another origin.
		for _, status := range []int{http.StatusTemporaryRedirect, http.StatusFound} {
			away := httptest.NewServer(http.RedirectHandler(elsewhere.URL+"/steal", status))
			_, err := adapter(away.URL).RunTurn(context.Background(), request, func(types.StreamEvent) {})
			away.Close()
			if err == nil || !strings.Contains(err.Error(), "another origin") {
				t.Errorf("%s, %d to another origin: error = %v", name, status, err)
			}
			if n := leaked.Swap(0); n != 0 {
				t.Errorf("%s, %d: %d request(s) reached the other origin", name, status, n)
			}
		}

		var followed atomic.Bool
		same := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/moved" {
				http.Redirect(w, r, "/moved", http.StatusTemporaryRedirect)
				return
			}
			body, _ := io.ReadAll(r.Body)
			followed.Store(strings.Contains(string(body), "private prompt"))
			w.WriteHeader(http.StatusTeapot)
		}))
		_, _ = adapter(same.URL).RunTurn(context.Background(), request, func(types.StreamEvent) {})
		same.Close()
		if !followed.Load() {
			t.Errorf("%s: a redirect within the origin was not followed with its body", name)
		}
	}
}
