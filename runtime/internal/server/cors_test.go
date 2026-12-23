package server

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

const corsOrigin = "http://wails.localhost"

// startCORSServer starts a panel server over one scripted session. origins is PanelServerOptions.AllowedOrigins.
func startCORSServer(t *testing.T, origins []string) (base, token string) {
	t.Helper()
	ctx := context.Background()
	sess, err := core.NewSession(core.SessionOptions{
		Providers: makeServerScriptedRegistry(provider.NewScriptedProvider(nil)),
		Provider:  "scripted",
		Roots:     types.SingleRoot(t.TempDir()),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sess.Dispose(ctx) })

	srv, err := StartSingleSessionServer(sess, PanelServerOptions{
		PanelHTML:      []byte("<!doctype html><title>panel</title>"),
		AllowedOrigins: origins,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close(ctx) })
	return "http://" + srv.Addr, srv.Token
}

// corsReq sends one request as a browser page would: with an Origin and, when token is set, the token header.
func corsReq(t *testing.T, base, method, path, origin, token, host string, extra map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if host != "" {
		req.Host = host
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if token != "" {
		req.Header.Set("X-Albiagent-Token", token)
	}
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var sb strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := res.Body.Read(buf)
		sb.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return res, sb.String()
}

func preflight(t *testing.T, base, origin, host string) *http.Response {
	t.Helper()
	res, _ := corsReq(t, base, http.MethodOptions, "/sessions", origin, "", host, map[string]string{
		"Access-Control-Request-Method":  "POST",
		"Access-Control-Request-Headers": "x-albiagent-token, content-type",
	})
	return res
}

func TestCORSPreflightFromAllowedOrigin(t *testing.T) {
	base, _ := startCORSServer(t, []string{corsOrigin, "wails://wails"})
	res := preflight(t, base, corsOrigin, "")

	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("preflight status = %d, want 204 (a preflight cannot carry the token)", res.StatusCode)
	}
	h := res.Header
	if got := h.Get("Access-Control-Allow-Origin"); got != corsOrigin {
		t.Errorf("Access-Control-Allow-Origin = %q, want the request's origin, never *", got)
	}
	if !strings.Contains(h.Get("Vary"), "Origin") {
		t.Errorf("Vary = %q, want Origin", h.Get("Vary"))
	}
	methods := h.Get("Access-Control-Allow-Methods")
	for _, m := range []string{"GET", "POST", "DELETE"} {
		if !strings.Contains(methods, m) {
			t.Errorf("Access-Control-Allow-Methods = %q, missing %s (the panel uses it)", methods, m)
		}
	}
	allowed := strings.ToLower(h.Get("Access-Control-Allow-Headers"))
	for _, name := range []string{"x-albiagent-token", "content-type"} {
		if !strings.Contains(allowed, name) {
			t.Errorf("Access-Control-Allow-Headers = %q, missing %s", allowed, name)
		}
	}
}

func TestCORSOriginMatchIsExact(t *testing.T) {
	base, _ := startCORSServer(t, []string{corsOrigin})
	for _, origin := range []string{
		"http://wails.localhost:34115",
		"https://wails.localhost",
		"http://wails.localhost.evil.example",
		"http://evil.example",
		"HTTP://WAILS.LOCALHOST",
		"null",
		"",
	} {
		res := preflight(t, base, origin, "")
		if res.StatusCode != http.StatusUnauthorized {
			t.Errorf("origin %q: status = %d, want 401 from the token gate", origin, res.StatusCode)
		}
		if got := res.Header.Get("Access-Control-Allow-Origin"); got != "" {
			t.Errorf("origin %q: got Access-Control-Allow-Origin %q, want none", origin, got)
		}
	}
}

func TestCORSKeepsTheTokenAndHostGates(t *testing.T) {
	base, token := startCORSServer(t, []string{corsOrigin})

	// A listed origin does not replace the token: the request is still refused, and the page can read why.
	res, _ := corsReq(t, base, http.MethodGet, "/sessions", corsOrigin, "", "", nil)
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("no token: status = %d, want 401", res.StatusCode)
	}
	if res.Header.Get("Access-Control-Allow-Origin") != corsOrigin {
		t.Errorf("no token: the 401 carries no CORS header, so the page could not read it")
	}
	res, _ = corsReq(t, base, http.MethodGet, "/sessions", corsOrigin, "wrong", "", nil)
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("wrong token: status = %d, want 401", res.StatusCode)
	}

	// The Host check comes first: DNS rebinding to another name gets no CORS headers either.
	res = preflight(t, base, corsOrigin, "evil.example")
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("foreign Host: status = %d, want 403", res.StatusCode)
	}
	if got := res.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("foreign Host: got Access-Control-Allow-Origin %q, want none", got)
	}
	res, _ = corsReq(t, base, http.MethodGet, "/sessions", corsOrigin, token, "evil.example", nil)
	if res.StatusCode != http.StatusForbidden {
		t.Errorf("foreign Host with a valid token: status = %d, want 403", res.StatusCode)
	}
}

func TestCORSHeadersOnTheRealRequest(t *testing.T) {
	base, token := startCORSServer(t, []string{corsOrigin})

	res, _ := corsReq(t, base, http.MethodGet, "/sessions", corsOrigin, token, "", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", res.StatusCode)
	}
	if got := res.Header.Get("Access-Control-Allow-Origin"); got != corsOrigin {
		t.Errorf("Access-Control-Allow-Origin = %q, want %q", got, corsOrigin)
	}

	// An origin that is not listed still gets its answer (the token is the gate), but without the header
	// that lets a page read it.
	res, _ = corsReq(t, base, http.MethodGet, "/sessions", "http://evil.example", token, "", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("unlisted origin with a valid token: status = %d, want 200", res.StatusCode)
	}
	if got := res.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("unlisted origin: got Access-Control-Allow-Origin %q, want none", got)
	}
}

// The panel streams with EventSource, which is a cross-origin request too and cannot send headers.
func TestCORSHeadersOnTheEventStream(t *testing.T) {
	base, token := startCORSServer(t, []string{corsOrigin})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/events?token="+token, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", corsOrigin)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("status = %d, content type = %q", res.StatusCode, res.Header.Get("Content-Type"))
	}
	if got := res.Header.Get("Access-Control-Allow-Origin"); got != corsOrigin {
		t.Errorf("Access-Control-Allow-Origin = %q, want %q", got, corsOrigin)
	}
}

func TestCORSIsOffByDefault(t *testing.T) {
	for name, origins := range map[string][]string{
		"nil":           nil,
		"empty":         {},
		"blank entries": {"", "   "},
	} {
		t.Run(name, func(t *testing.T) {
			base, token := startCORSServer(t, origins)

			res := preflight(t, base, corsOrigin, "")
			if res.StatusCode != http.StatusUnauthorized {
				t.Errorf("preflight status = %d, want 401: nothing is allowed unless configured", res.StatusCode)
			}
			if got := res.Header.Get("Access-Control-Allow-Origin"); got != "" {
				t.Errorf("preflight: got Access-Control-Allow-Origin %q, want none", got)
			}
			res, _ = corsReq(t, base, http.MethodGet, "/sessions", corsOrigin, token, "", nil)
			if res.StatusCode != http.StatusOK || res.Header.Get("Access-Control-Allow-Origin") != "" {
				t.Errorf("GET: status = %d, Access-Control-Allow-Origin = %q", res.StatusCode, res.Header.Get("Access-Control-Allow-Origin"))
			}
		})
	}
}

func TestCORSAllowedOriginsAreTrimmed(t *testing.T) {
	base, _ := startCORSServer(t, []string{"  " + corsOrigin + " ", ""})
	res := preflight(t, base, corsOrigin, "")
	if res.StatusCode != http.StatusNoContent || res.Header.Get("Access-Control-Allow-Origin") != corsOrigin {
		t.Fatalf("status = %d, Access-Control-Allow-Origin = %q", res.StatusCode, res.Header.Get("Access-Control-Allow-Origin"))
	}
}
