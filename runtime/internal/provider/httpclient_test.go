package provider

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

// agentOf makes one request with client and returns the User-Agent the server saw.
func agentOf(t *testing.T, client *http.Client, header http.Header) (seen string, req *http.Request) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { seen = r.UserAgent() }))
	defer srv.Close()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	maps.Copy(req.Header, header)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return seen, req
}

func TestDefaultHTTPClientNamesTheAgent(t *testing.T) {
	t.Cleanup(func() { SetAgentVersion("") })

	SetAgentVersion("")
	if got, _ := agentOf(t, DefaultHTTPClient, nil); got != "albiagent/dev" {
		t.Fatalf("an unstamped build: got %q, want albiagent/dev", got)
	}
	SetAgentVersion(" 1.2.3 ")
	if got, _ := agentOf(t, DefaultHTTPClient, nil); got != "albiagent/1.2.3" {
		t.Fatalf("got %q, want albiagent/1.2.3", got)
	}
	if got := UserAgent(); got != "albiagent/1.2.3" {
		t.Fatalf("UserAgent() = %q", got)
	}
}

func TestUserAgentTransportKeepsWhatARequestSetsAndDoesNotChangeIt(t *testing.T) {
	t.Cleanup(func() { SetAgentVersion("") })
	SetAgentVersion("1.2.3")

	if got, _ := agentOf(t, DefaultHTTPClient, http.Header{"User-Agent": {"custom/9"}}); got != "custom/9" {
		t.Fatalf("a request that names itself was renamed: %q", got)
	}
	// Setting it to nothing asks for no User-Agent at all.
	if got, _ := agentOf(t, DefaultHTTPClient, http.Header{"User-Agent": {""}}); got != "" {
		t.Fatalf("an explicit empty User-Agent was filled in: %q", got)
	}
	// The caller's request is left as it was: a RoundTripper must not change it.
	if _, req := agentOf(t, DefaultHTTPClient, nil); req.Header.Get("User-Agent") != "" {
		t.Fatalf("the caller's request was changed: %v", req.Header)
	}
}

func TestAdaptersSendTheAgentName(t *testing.T) {
	t.Cleanup(func() { SetAgentVersion("") })
	SetAgentVersion("1.2.3")

	var seen string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.UserAgent()
		w.Header().Set("content-type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n"))
	}))
	defer srv.Close()

	p := NewOpenAIProvider(OpenAIOptions{Auth: types.AuthModeNone, BaseURL: srv.URL + "/v1"})
	runOnce(t, p, "any-model")
	if seen != "albiagent/1.2.3" {
		t.Fatalf("a model request carried User-Agent %q, want albiagent/1.2.3", seen)
	}
}
