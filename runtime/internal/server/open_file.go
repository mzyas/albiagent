package server

import (
	"errors"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/mzyas/albiagent/runtime/internal/tools"
)

// ResolveOpenableHTML verifies that file names an existing regular .html/.htm file inside the workspace,
// resolving links safely via tools.ResolveInside while blocking .git and non-HTML files. shown is what the session calls it.
func (w *Workspace) ResolveOpenableHTML(file string) (absPath, shown string, err error) {
	i, rest, err := w.find(file)
	if err != nil {
		return "", "", err
	}
	absPath, rel, err := w.folders[i].resolveOpenableHTML(rest)
	if err != nil {
		return "", "", err
	}
	return absPath, w.shown(i, rel), nil
}

func (f *folderView) resolveOpenableHTML(file string) (absPath, rel string, err error) {
	rel, err = f.relative(file)
	if err != nil {
		return "", "", err
	}
	if rel == ".git" || strings.HasPrefix(rel, ".git/") {
		return "", "", &WorkspaceError{Code: WorkspaceErrInvalid, Message: "Git's own files cannot be opened."}
	}
	ext := strings.ToLower(filepath.Ext(rel))
	if ext != ".html" && ext != ".htm" {
		return "", "", &WorkspaceError{Code: WorkspaceErrInvalid, Message: "Only HTML files (.html or .htm) can be opened in the browser."}
	}
	resolved, err := tools.ResolveInside(f.dir, rel)
	if err != nil {
		return "", "", &WorkspaceError{Code: WorkspaceErrInvalid, Message: "That path is outside the workspace."}
	}
	resolvedExt := strings.ToLower(filepath.Ext(resolved))
	if resolvedExt != ".html" && resolvedExt != ".htm" {
		return "", "", &WorkspaceError{Code: WorkspaceErrInvalid, Message: "Only HTML files (.html or .htm) can be opened in the browser."}
	}
	rootReal := f.dir
	if evalRoot, err := filepath.EvalSymlinks(f.dir); err == nil {
		rootReal = evalRoot
	}
	if resolvedRel, err := filepath.Rel(rootReal, resolved); err == nil {
		resolvedRel = filepath.ToSlash(resolvedRel)
		if resolvedRel == ".git" || strings.HasPrefix(resolvedRel, ".git/") {
			return "", "", &WorkspaceError{Code: WorkspaceErrInvalid, Message: "Git's own files cannot be opened."}
		}
	}
	info, err := os.Lstat(resolved)
	if err != nil {
		return "", "", &WorkspaceError{Code: WorkspaceErrNotFound, Message: "No such file."}
	}
	if !info.Mode().IsRegular() {
		return "", "", &WorkspaceError{Code: WorkspaceErrInvalid, Message: "That is not a regular file."}
	}
	return resolved, rel, nil
}

func fileURLFromPath(absPath string) string {
	slashed := filepath.ToSlash(absPath)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	return (&url.URL{Scheme: "file", Path: slashed}).String()
}

func startDetachedCmd(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		_ = cmd.Wait()
	}()
	return nil
}

func (s *PanelServer) handleWorkspaceOpen(w http.ResponseWriter, r *http.Request, querySession string) {
	body, err := readJSONObject(r.Body)
	if err != nil {
		replyJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": WorkspaceErrInvalid})
		return
	}
	sessID := querySession
	if sessID == "" {
		if rawSess, ok := body["session"].(string); ok {
			sessID = rawSess
		}
	}
	ms := s.targetSession(sessID)
	if ms == nil {
		noSuchSession(w)
		return
	}
	ws := s.workspaces.Of(ms.Session.Roots())
	if ws == nil {
		replyJSON(w, http.StatusBadRequest, map[string]any{"error": "This session has no workspace.", "code": WorkspaceErrInvalid})
		return
	}
	filePath, err := optionalString(body, "path")
	if err != nil {
		replyJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error(), "code": WorkspaceErrInvalid})
		return
	}
	absPath, shown, err := ws.ResolveOpenableHTML(filePath)
	if err != nil {
		if we, ok := errors.AsType[*WorkspaceError](err); ok {
			status := http.StatusBadRequest
			if we.Code == WorkspaceErrNotFound {
				status = http.StatusNotFound
			}
			replyJSON(w, status, map[string]any{"error": we.Message, "code": we.Code})
			return
		}
		replyJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}

	openFn := s.opts.OpenFileInBrowser
	if openFn == nil {
		openFn = openHTMLInSystemBrowser
	}
	if err := openFn(absPath); err != nil {
		replyJSON(w, http.StatusInternalServerError, map[string]string{"error": "Could not open file in browser."})
		return
	}
	replyJSON(w, http.StatusOK, map[string]any{"ok": true, "path": shown})
}
