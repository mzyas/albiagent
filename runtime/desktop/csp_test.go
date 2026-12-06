package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/server"
	"github.com/wailsapp/wails/v2/pkg/assetserver"
	assetopts "github.com/wailsapp/wails/v2/pkg/options/assetserver"
)

const testAPIOrigin = "http://127.0.0.1:4321"

// panelCSP is the policy of packages/panel/index.html; TestWidenPanelCSPOnBuiltPanel checks the real one.
const panelCSP = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; img-src data:; base-uri 'none'; form-action 'none'"

// testPage has the CSP meta tag and, in the script, text that looks like it and must stay untouched.
func testPage(policy string) string {
	return `<!doctype html><html><head>
<meta
  http-equiv="Content-Security-Policy"
  content="` + policy + `"
/>
</head><body><script>const note = "connect-src 'self'; script-src 'unsafe-inline'";</script></body></html>`
}

func policyOf(t *testing.T, page string) string {
	t.Helper()
	tag := cspMetaTag.FindString(page)
	attr := cspContentAttr.FindStringSubmatch(tag)
	if attr == nil {
		t.Fatalf("no CSP in page: %s", page)
	}
	return attr[2]
}

func directive(policy, name string) string {
	for _, part := range strings.Split(policy, ";") {
		fields := strings.Fields(part)
		if len(fields) > 0 && fields[0] == name {
			return strings.Join(fields[1:], " ")
		}
	}
	return "<missing>"
}

func TestWidenPanelCSPWidensOnlyConnectSrc(t *testing.T) {
	out, err := widenPanelCSP([]byte(testPage(panelCSP)), testAPIOrigin)
	if err != nil {
		t.Fatal(err)
	}
	got := policyOf(t, string(out))
	for name, want := range map[string]string{
		"script-src":  "'unsafe-inline'",
		"connect-src": "'self' " + testAPIOrigin,
		"default-src": "'none'",
		"style-src":   "'unsafe-inline'",
		"img-src":     "data:",
		"base-uri":    "'none'",
		"form-action": "'none'",
	} {
		if have := directive(got, name); have != want {
			t.Errorf("%s = %q, want %q (policy: %s)", name, have, want, got)
		}
	}
	if !strings.Contains(string(out), `const note = "connect-src 'self'; script-src 'unsafe-inline'";`) {
		t.Fatalf("the script text outside the meta tag changed:\n%s", out)
	}
}

func TestWidenPanelCSPIsIdempotent(t *testing.T) {
	once, err := widenPanelCSP([]byte(testPage(panelCSP)), testAPIOrigin)
	if err != nil {
		t.Fatal(err)
	}
	twice, err := widenPanelCSP(once, testAPIOrigin)
	if err != nil {
		t.Fatal(err)
	}
	if string(once) != string(twice) {
		t.Fatalf("widening twice changed the policy:\n%s\n%s", policyOf(t, string(once)), policyOf(t, string(twice)))
	}
}

func TestWidenPanelCSPRefusesWhatItDoesNotUnderstand(t *testing.T) {
	for name, tc := range map[string]struct {
		page   string
		origin string
		want   string
	}{
		"no meta tag":          {"<html><head></head></html>", testAPIOrigin, "no Content-Security-Policy <meta>"},
		"no connect-src":       {testPage("default-src 'none'; script-src 'unsafe-inline'"), testAPIOrigin, "no connect-src"},
		"other host":           {testPage(panelCSP), "http://example.com:4321", "not a loopback origin"},
		"no port":              {testPage(panelCSP), "http://127.0.0.1", "not a loopback origin"},
		"path":                 {testPage(panelCSP), testAPIOrigin + "/x", "not a loopback origin"},
		"directive injection":  {testPage(panelCSP), testAPIOrigin + "; script-src *", "not a loopback origin"},
		"https":                {testPage(panelCSP), "https://127.0.0.1:4321", "not a loopback origin"},
		"empty origin":         {testPage(panelCSP), "", "not a loopback origin"},
		"wildcard port origin": {testPage(panelCSP), "http://127.0.0.1:*", "not a loopback origin"},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := widenPanelCSP([]byte(tc.page), tc.origin)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got out=%q err=%v, want an error containing %q", out, err, tc.want)
			}
		})
	}
}

// The panel in the repository is what ships inside the desktop app, so its real policy must still be one
// this code can widen. Skipped when the panel has not been built; CI builds it before the Go tests.
func TestWidenPanelCSPOnBuiltPanel(t *testing.T) {
	built := filepath.Join("..", "..", "packages", "panel", "dist", "index.html")
	page, err := os.ReadFile(built)
	if err != nil {
		t.Skipf("panel not built (%v); run pnpm build", err)
	}
	out, err := widenPanelCSP(page, testAPIOrigin)
	if err != nil {
		t.Fatalf("the built panel's CSP can no longer be widened for Wails: %v", err)
	}
	before, after := policyOf(t, string(page)), policyOf(t, string(out))
	if got := directive(after, "connect-src"); got != directive(before, "connect-src")+" "+testAPIOrigin {
		t.Errorf("connect-src = %q (was %q)", got, directive(before, "connect-src"))
	}
	for _, name := range []string{"script-src", "default-src", "style-src", "img-src", "base-uri", "form-action"} {
		if directive(after, name) != directive(before, name) {
			t.Errorf("%s changed from %q to %q; only connect-src may be widened", name, directive(before, name), directive(after, name))
		}
	}
}

// pageHandler stands in for Wails' default asset handler.
func pageHandler(page string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/", "/index.html":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Content-Length", "999")
			_, _ = w.Write([]byte(page))
		case "/missing/":
			http.NotFound(w, r)
		default:
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = w.Write([]byte(page))
		}
	})
}

func startedApp() *App {
	app := NewApp()
	app.panel = &server.PanelServer{Addr: "127.0.0.1:4321", Token: "t"}
	app.markReady()
	return app
}

func TestPanelMiddlewareServesTheWidenedPage(t *testing.T) {
	h := startedApp().panelMiddleware(pageHandler(testPage(panelCSP)))
	for _, path := range []string{"/", "/index.html"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		res := rec.Result()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s: status %d: %s", path, res.StatusCode, rec.Body)
		}
		if got := directive(policyOf(t, rec.Body.String()), "connect-src"); got != "'self' "+testAPIOrigin {
			t.Errorf("%s: connect-src = %q", path, got)
		}
		if res.Header.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: Cache-Control = %q, want no-store", path, res.Header.Get("Cache-Control"))
		}
		if !strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") {
			t.Errorf("%s: Content-Type = %q", path, res.Header.Get("Content-Type"))
		}
		if res.Header.Get("Content-Length") != "" {
			t.Errorf("%s: a stale Content-Length (%q) would truncate the longer page", path, res.Header.Get("Content-Length"))
		}
	}
}

func TestPanelMiddlewareLeavesOtherRequestsAlone(t *testing.T) {
	page := testPage(panelCSP)
	h := startedApp().panelMiddleware(pageHandler(page))

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/assets/app.js"},
		{http.MethodPost, "/"},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if tc.method == http.MethodGet && rec.Body.String() != page {
			t.Errorf("%s %s: body was rewritten", tc.method, tc.path)
		}
		if strings.Contains(rec.Body.String(), testAPIOrigin) {
			t.Errorf("%s %s: the API origin leaked into a response that is not the page", tc.method, tc.path)
		}
	}

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/missing/", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("a missing page must stay a 404, got %d", rec.Code)
	}
}

func TestPanelMiddlewareFailsLoudlyOnAPolicyItCannotWiden(t *testing.T) {
	h := startedApp().panelMiddleware(pageHandler(testPage("default-src 'none'")))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "no connect-src") {
		t.Fatalf("got %d %q, want a 500 that says why", rec.Code, rec.Body)
	}
}

func TestPanelMiddlewareWithoutAKernel(t *testing.T) {
	app := NewApp()
	app.markReady() // startKernel failed: ready, but no panel
	h := app.panelMiddleware(pageHandler(testPage(panelCSP)))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503", rec.Code)
	}
}

// On Windows Wails runs OnStartup in a goroutine while the WebView is already asking for the page, so the
// page request has to wait for the kernel instead of being answered without a port.
func TestPanelMiddlewareWaitsForTheKernel(t *testing.T) {
	app := NewApp()
	h := app.panelMiddleware(pageHandler(testPage(panelCSP)))
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		done <- rec
	}()

	select {
	case <-done:
		t.Fatal("the page was served before the kernel was ready")
	case <-time.After(100 * time.Millisecond):
	}

	app.mu.Lock()
	app.panel = &server.PanelServer{Addr: "127.0.0.1:4321", Token: "t"}
	app.mu.Unlock()
	app.markReady()

	select {
	case rec := <-done:
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), testAPIOrigin) {
			t.Fatalf("got %d %q", rec.Code, rec.Body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the page was never served after the kernel became ready")
	}
}

func TestGetBootstrapWaitsForTheKernel(t *testing.T) {
	app := NewApp()
	done := make(chan BootstrapInfo, 1)
	go func() { done <- app.GetBootstrap() }()

	select {
	case <-done:
		t.Fatal("GetBootstrap answered before the kernel was ready")
	case <-time.After(100 * time.Millisecond):
	}

	app.mu.Lock()
	app.panel = &server.PanelServer{Addr: "127.0.0.1:4321", Token: "secret"}
	app.mu.Unlock()
	app.markReady()

	select {
	case info := <-done:
		if info.BaseURL != testAPIOrigin || info.Token != "secret" {
			t.Fatalf("got %+v", info)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("GetBootstrap never answered")
	}
}

func TestPanelMiddlewarePreservesEmpty404WithoutContentType(t *testing.T) {
	h := startedApp().panelMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/missing/", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	if got := rec.Result().Header.Get("Content-Type"); got != "" {
		t.Fatalf("empty 404 must not be stamped with Content-Type %q", got)
	}
}

type fakeRuntimeAssets struct{}

func (fakeRuntimeAssets) DesktopIPC() []byte       { return []byte("/*ipc*/") }
func (fakeRuntimeAssets) WebsocketIPC() []byte     { return []byte("/*ws*/") }
func (fakeRuntimeAssets) RuntimeDesktopJS() []byte { return []byte("/*runtime*/") }

func TestPanelMiddlewareWithWailsAssetServer(t *testing.T) {
	app := startedApp()
	pageBytes := []byte(testPage(panelCSP))
	if built, err := os.ReadFile(filepath.Join("..", "..", "packages", "panel", "dist", "index.html")); err == nil {
		pageBytes = built
	}
	as, err := assetserver.NewAssetServer(`{}`, assetopts.Options{
		Assets:     fstest.MapFS{"index.html": &fstest.MapFile{Data: pageBytes}},
		Middleware: app.panelMiddleware,
	}, false, nil, fakeRuntimeAssets{})
	if err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{"/", "/index.html"} {
		rec := httptest.NewRecorder()
		as.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		res := rec.Result()
		body := rec.Body.String()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s: status = %d", path, res.StatusCode)
		}
		if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Errorf("%s: Content-Type = %q", path, ct)
		}
		if cc := res.Header.Get("Cache-Control"); cc != "no-store" {
			t.Errorf("%s: Cache-Control = %q, want no-store", path, cc)
		}
		ipcAt := strings.Index(body, `src="/wails/ipc.js"`)
		rtAt := strings.Index(body, `src="/wails/runtime.js"`)
		cspAt := strings.Index(body, `Content-Security-Policy`)
		if ipcAt < 0 || rtAt < 0 || cspAt < 0 {
			t.Fatalf("%s: missing expected Wails scripts or CSP meta (ipc=%d rt=%d csp=%d)", path, ipcAt, rtAt, cspAt)
		}
		if ipcAt > cspAt || rtAt > cspAt {
			t.Errorf("%s: Wails runtime scripts must precede CSP meta (ipc=%d rt=%d csp=%d)", path, ipcAt, rtAt, cspAt)
		}
		if !strings.Contains(body, testAPIOrigin) {
			t.Errorf("%s: widened API origin %q missing", path, testAPIOrigin)
		}
	}

	// Regression check: a missing directory route inside Wails AssetServer must not be served as text/plain.
	rec := httptest.NewRecorder()
	as.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/missing/", nil))
	if ct := rec.Result().Header.Get("Content-Type"); strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("/missing/: Content-Type = %q; empty 404 from middleware polluted fallback MIME type", ct)
	}
}
