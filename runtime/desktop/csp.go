package main

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

// The panel (packages/panel/index.html) ships a strict Content-Security-Policy in a <meta> tag: scripts
// only inline, connections only to its own origin. That is right when a server serves the page, because
// the API is then the page's own origin. Under Wails the page comes from Wails' asset server
// (http://wails.localhost, wails://wails) and the API is a loopback port, so panelMiddleware adds this
// launch's API origin (the port changes every launch) to connect-src in the copy it serves, and changes
// nothing else. Not http://127.0.0.1:*: that would let the page reach every other service on the machine.
//
// script-src stays as it is on purpose. Wails injects /wails/runtime.js and /wails/ipc.js (which create
// window.go and its bindings) as <script src> at the very start of <head>, before the policy's <meta>,
// and a <meta> policy governs only what comes after it. If a Wails upgrade moves them behind the <meta>,
// the page runs without bindings, and script-src then needs 'self'.
//
// If the panel's policy changes shape, widenPanelCSP fails and the page is not served; csp_test.go
// runs it against the built panel so a CI run catches that first.

var (
	// loopbackOrigin is the only kind of origin that may be put into the policy: the address the
	// panel server listens on (StartPanelServer binds 127.0.0.1).
	loopbackOrigin = regexp.MustCompile(`^http://127\.0\.0\.1:[0-9]{1,5}$`)
	cspMetaTag     = regexp.MustCompile(`(?is)<meta\b[^>]*\shttp-equiv\s*=\s*"Content-Security-Policy"[^>]*>`)
	// A policy always holds single quotes ('self'), so its attribute is always double-quoted.
	cspContentAttr = regexp.MustCompile(`(?is)(\scontent\s*=\s*")([^"]*)(")`)
)

// widenPanelCSP returns page with the API at apiOrigin added to the connect-src of its CSP.
func widenPanelCSP(page []byte, apiOrigin string) ([]byte, error) {
	if !loopbackOrigin.MatchString(apiOrigin) {
		return nil, fmt.Errorf("refusing to allow %q in the CSP: not a loopback origin", apiOrigin)
	}
	tagAt := cspMetaTag.FindIndex(page)
	if tagAt == nil {
		return nil, errors.New("the panel page has no Content-Security-Policy <meta> tag")
	}
	tag := page[tagAt[0]:tagAt[1]]
	attrAt := cspContentAttr.FindSubmatchIndex(tag)
	if attrAt == nil {
		return nil, errors.New("the panel's Content-Security-Policy <meta> tag has no content attribute")
	}
	widened, err := widenPolicy(string(tag[attrAt[4]:attrAt[5]]), apiOrigin)
	if err != nil {
		return nil, err
	}

	var out bytes.Buffer
	out.Grow(len(page) + len(widened))
	out.Write(page[:tagAt[0]+attrAt[4]])
	out.WriteString(widened)
	out.Write(page[tagAt[0]+attrAt[5]:])
	return out.Bytes(), nil
}

// widenPolicy adds apiOrigin to the connect-src directive, which must already exist: a policy that lost
// it has changed in a way this code was not written for.
func widenPolicy(policy, apiOrigin string) (string, error) {
	parts := strings.Split(policy, ";")
	found := false
	for i, part := range parts {
		fields := strings.Fields(part)
		if len(fields) == 0 || !strings.EqualFold(fields[0], "connect-src") {
			continue
		}
		parts[i] = " " + strings.Join(addSources(fields, "'self'", apiOrigin), " ")
		found = true
	}
	if !found {
		return "", errors.New("the panel's Content-Security-Policy has no connect-src directive")
	}
	return strings.Join(parts, ";"), nil
}

func addSources(fields []string, sources ...string) []string {
	for _, source := range sources {
		present := false
		for _, f := range fields[1:] {
			if strings.EqualFold(f, source) {
				present = true
				break
			}
		}
		if !present {
			fields = append(fields, source)
		}
	}
	return fields
}

// isPagePath matches the requests Wails injects its runtime scripts into: the page itself.
func isPagePath(path string) bool {
	return path == "" || strings.HasSuffix(path, "/") || strings.HasSuffix(path, "/index.html")
}

// panelMiddleware is the AssetServer middleware: it serves the panel page with the CSP widened for this
// launch's API origin and passes every other request through. It waits for the kernel first, because the
// origin is only known once the loopback server is listening.
func (a *App) panelMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !isPagePath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		a.waitReady(r.Context())
		origin := a.apiBaseURL()
		if origin == "" {
			http.Error(w, "The Albiagent kernel is not running.", http.StatusServiceUnavailable)
			return
		}

		rec := &pageRecorder{header: http.Header{}, code: http.StatusOK}
		next.ServeHTTP(rec, r)
		body := rec.body.Bytes()
		contentType := rec.header.Get("Content-Type")
		if contentType == "" && len(body) > 0 {
			contentType = http.DetectContentType(body)
		}
		if rec.code == http.StatusOK && strings.Contains(contentType, "text/html") {
			widened, err := widenPanelCSP(body, origin)
			if err != nil {
				http.Error(w, "Albiagent desktop: "+err.Error(), http.StatusInternalServerError)
				return
			}
			body = widened
			// The policy names this launch's port, so the page must not be reused by the next one.
			rec.header.Set("Cache-Control", "no-store")
		}

		h := w.Header()
		for k, v := range rec.header {
			h[k] = v
		}
		if contentType != "" {
			h.Set("Content-Type", contentType)
		}
		h.Del("Content-Length")
		w.WriteHeader(rec.code)
		_, _ = w.Write(body)
	})
}

// pageRecorder buffers a response so the page can be rewritten before it is sent.
type pageRecorder struct {
	header http.Header
	body   bytes.Buffer
	code   int
	wrote  bool
}

func (p *pageRecorder) Header() http.Header { return p.header }

func (p *pageRecorder) WriteHeader(code int) {
	if !p.wrote {
		p.code = code
		p.wrote = true
	}
}

func (p *pageRecorder) Write(b []byte) (int, error) {
	p.wrote = true
	return p.body.Write(b)
}
