package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

// twoFolderServer is a panel server and two folders: api, a git repository with changes, and web, which is none.
type twoFolderServer struct {
	base, token string
	api, web    string
	opened      []string // by POST /workspace/open
}

func newTwoFolderServer(t *testing.T) *twoFolderServer {
	t.Helper()
	requireGit(t)
	dir := isolatedGitTempDir(t)
	s := &twoFolderServer{api: filepath.Join(dir, "api"), web: filepath.Join(dir, "web")}
	mkdirs(t, dir, "api/src", "web/src")
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("api/src/main.go", "package main\n")
	write("api/old.txt", "a long enough file\nso that git sees a rename\nwhen it moves\n")
	runTestGit(t, s.api, "init", "-q", "-b", "trunk")
	runTestGit(t, s.api, "add", ".")
	runTestGit(t, s.api, "commit", "-q", "-m", "first")
	write("api/src/main.go", "package changed\n")
	runTestGit(t, s.api, "mv", "old.txt", "moved.txt")
	write("web/src/main.ts", "export {};\n")
	write("web/notes.md", "# Notes\n")
	write("web/page.html", "<h1>Page</h1>")
	write("secret.txt", "TOPSECRET\n")

	mgr := NewSessionManager(ManagerOptions{
		Registry: makeServerScriptedRegistry(provider.NewScriptedProvider(nil, "mock")),
		Provider: "mock",
	})
	srv, err := StartPanelServer(mgr, PanelServerOptions{OpenFileInBrowser: func(path string) error {
		s.opened = append(s.opened, path)
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = srv.Close(context.Background())
		_ = mgr.Dispose(context.Background())
	})
	s.base, s.token = "http://"+srv.Addr, srv.Token
	return s
}

// ask makes a request that must be answered with want, and decodes the answer into out unless that is nil.
func (s *twoFolderServer) ask(t *testing.T, want int, method, path string, body, out any) string {
	t.Helper()
	code, _, text := httpJSON(t, s.base, method, path, s.token, body)
	if code != want {
		t.Fatalf("%s %s %v: %d %s, want %d", method, path, body, code, text, want)
	}
	if out != nil {
		if err := json.Unmarshal([]byte(text), out); err != nil {
			t.Fatalf("%s %s: %v in %s", method, path, err, text)
		}
	}
	return text
}

func (s *twoFolderServer) create(t *testing.T, body map[string]any) SessionSummary {
	t.Helper()
	var res struct{ Session SessionSummary }
	s.ask(t, http.StatusOK, http.MethodPost, "/sessions", body, &res)
	return res.Session
}

func (s *twoFolderServer) roots() []types.WorkspaceRoot {
	return []types.WorkspaceRoot{{Name: "api", Path: s.api}, {Name: "web", Path: s.web}}
}

func rootsOf(t *testing.T, ev map[string]any) []types.WorkspaceRoot {
	t.Helper()
	raw, err := json.Marshal(ev["roots"])
	if err != nil {
		t.Fatal(err)
	}
	var roots []types.WorkspaceRoot
	if err := json.Unmarshal(raw, &roots); err != nil || roots == nil {
		t.Fatalf("no list of roots in %v", ev)
	}
	return roots
}

// Every answer about a session lists its folders: all of them, the one, or an empty list.
func TestPanelIsToldTheFoldersOfASession(t *testing.T) {
	s := newTwoFolderServer(t)
	both := s.create(t, map[string]any{"folders": []string{s.api, s.web}})
	if !slices.Equal(both.Roots, s.roots()) || both.Cwd != s.api || both.WorkspaceMode != types.WorkspaceModeCoding {
		t.Errorf("created %+v, want both folders in coding mode", both)
	}
	for _, body := range []map[string]any{{"cwd": s.web}, {"folders": []string{s.web}}} {
		if one := s.create(t, body); !slices.Equal(one.Roots, types.SingleRoot(s.web)) || one.Cwd != s.web {
			t.Errorf("%v: created %+v, want the one folder", body, one)
		}
	}
	none := s.create(t, map[string]any{"workspaceMode": "none"})

	var list SessionsResponse
	text := s.ask(t, http.StatusOK, http.MethodGet, "/sessions", nil, &list)
	for _, row := range list.Sessions {
		if row.ID == both.ID && !slices.Equal(row.Roots, s.roots()) {
			t.Errorf("listed with %+v", row.Roots)
		}
	}
	if !strings.Contains(text, `"roots":[]`) || strings.Contains(text, `"roots":null`) {
		t.Errorf("a session without a folder has no empty list in %s", text)
	}
	slices.Sort(list.Workspaces)
	if want := []string{s.api, s.web}; !slices.Equal(list.Workspaces, want) {
		t.Errorf("folders used before: %q, want %q", list.Workspaces, want)
	}

	sse := openTestSSE(t, s.base, s.token, none.ID)
	defer sse.Close()
	first := sse.WaitFor(t, "the snapshot", func(evs []map[string]any) bool { return len(evs) > 0 })[0]
	if roots := rootsOf(t, first); len(roots) != 0 {
		t.Errorf("snapshot of a session without a folder: %+v", roots)
	}
	var attached struct{ Session SessionSummary }
	s.ask(t, http.StatusOK, http.MethodPost, "/sessions/"+none.ID+"/workspace",
		map[string]any{"folders": []string{s.api, s.web}, "workspaceMode": "general"}, &attached)
	if !slices.Equal(attached.Session.Roots, s.roots()) {
		t.Errorf("attached %+v", attached.Session.Roots)
	}
	evs := sse.WaitFor(t, "the change", func(evs []map[string]any) bool { return countEvents(evs, "workspace_changed") == 1 })
	if roots := rootsOf(t, lastEventOfType(evs, "workspace_changed")); !slices.Equal(roots, s.roots()) {
		t.Errorf("workspace_changed with %+v", roots)
	}

	again := openTestSSE(t, s.base, s.token, none.ID)
	defer again.Close()
	snap := again.WaitFor(t, "the snapshot", func(evs []map[string]any) bool { return len(evs) > 0 })[0]
	if roots := rootsOf(t, snap); !slices.Equal(roots, s.roots()) {
		t.Errorf("snapshot with %+v", roots)
	}
}

// The mode of a session with several folders can still go up. Its folders are fixed, and may be named in any order.
func TestUpgradeKeepsTheFolders(t *testing.T) {
	s := newTwoFolderServer(t)
	path := "/sessions/" + s.create(t, map[string]any{"folders": []string{s.api, s.web}, "workspaceMode": "general"}).ID + "/workspace"
	for _, folders := range [][]string{{s.api}, {s.web}, {s.api, filepath.Join(s.web, "src")}, {s.api, s.api}} {
		for _, mode := range []string{"general", "coding"} {
			s.ask(t, http.StatusBadRequest, http.MethodPost, path, map[string]any{"folders": folders, "workspaceMode": mode}, nil)
		}
	}
	s.ask(t, http.StatusOK, http.MethodPost, path, map[string]any{"folders": []string{s.web, s.api}, "workspaceMode": "general"}, nil)
	var res struct{ Session SessionSummary }
	s.ask(t, http.StatusOK, http.MethodPost, path, map[string]any{"workspaceMode": "coding"}, &res)
	if res.Session.WorkspaceMode != types.WorkspaceModeCoding || !slices.Equal(res.Session.Roots, s.roots()) {
		t.Errorf("upgraded to %+v", res.Session)
	}
}

func TestFoldersOfARequestAreChecked(t *testing.T) {
	s := newTwoFolderServer(t)
	none := s.create(t, map[string]any{"workspaceMode": "none"})
	for what, tc := range map[string]struct {
		body map[string]any
		want string // part of the message
	}{
		"cwd as well":    {map[string]any{"cwd": s.api, "folders": []string{s.web}}, "not both"},
		"not a list":     {map[string]any{"folders": s.api}, "folders must be a list"},
		"not all text":   {map[string]any{"folders": []any{s.api, 3}}, "folders must be a list"},
		"a blank one":    {map[string]any{"folders": []string{s.api, " "}}, "folder is required"},
		"overlapping":    {map[string]any{"folders": []string{s.api, filepath.Join(s.api, "src")}}, "overlap"},
		"one is missing": {map[string]any{"folders": []string{s.api, filepath.Join(s.web, "gone")}}, "gone: That folder does not exist."},
	} {
		tc.body["workspaceMode"] = "general"
		for _, path := range []string{"/sessions", "/sessions/" + none.ID + "/workspace"} {
			if text := s.ask(t, http.StatusBadRequest, http.MethodPost, path, tc.body, nil); !strings.Contains(text, tc.want) {
				t.Errorf("%s: %s says %s, want %q", what, path, text, tc.want)
			}
		}
	}
	s.ask(t, http.StatusBadRequest, http.MethodPost, "/sessions", map[string]any{"folders": []string{s.api, s.web}, "workspaceMode": "none"}, nil)
}

func TestWorkspaceRoutesInSeveralFolders(t *testing.T) {
	s := newTwoFolderServer(t)
	id := s.create(t, map[string]any{"folders": []string{s.api, s.web}}).ID
	route := func(name string, query ...string) string {
		q := url.Values{"session": {id}}
		for i := 0; i < len(query); i += 2 {
			q.Set(query[i], query[i+1])
		}
		return "/workspace/" + name + "?" + q.Encode()
	}

	var changes Changes
	s.ask(t, http.StatusOK, http.MethodGet, route("changes"), nil, &changes)
	if len(changes.Folders) != 2 {
		t.Fatalf("changes of %d folders, want 2: %+v", len(changes.Folders), changes)
	}
	api, web := changes.Folders[0], changes.Folders[1]
	if api.Name != "api" || !api.Git || api.Branch != "trunk" || len(api.Files) != 2 ||
		api.Files[0].Path != "api/moved.txt" || api.Files[0].From != "api/old.txt" || api.Files[1].Path != "api/src/main.go" {
		t.Errorf("changes in api: %+v", api)
	}
	if web.Name != "web" || web.Git || web.Reason != "no-repo" || web.Files == nil || len(web.Files) != 0 {
		t.Errorf("changes in web: %+v", web)
	}

	var files FileList
	s.ask(t, http.StatusOK, http.MethodGet, route("files", "q", "main"), nil, &files)
	if want := []string{"api/src/main.go", "web/src/main.ts"}; !slices.Equal(files.Files, want) || files.Total != 5 {
		t.Errorf("files matching main: %+v, want %q of 5", files, want)
	}
	s.ask(t, http.StatusOK, http.MethodGet, route("files", "q", "main.ts", "limit", "1"), nil, &files)
	if want := []string{"web/src/main.ts"}; !slices.Equal(files.Files, want) {
		t.Errorf("the best match is %q, want %q, which is not in the first folder", files.Files, want)
	}

	var diff FileDiff
	s.ask(t, http.StatusOK, http.MethodGet, route("diff", "path", "api/src/main.go"), nil, &diff)
	if diff.Path != "api/src/main.go" || !strings.Contains(diff.Diff, "+package changed") {
		t.Errorf("diff: %+v", diff)
	}
	s.ask(t, http.StatusOK, http.MethodGet, route("diff", "path", "api/moved.txt", "from", "api/old.txt"), nil, &diff)
	if !strings.Contains(diff.Diff, "rename from old.txt") {
		t.Errorf("diff of a renamed file: %+v", diff)
	}
	s.ask(t, http.StatusNotFound, http.MethodGet, route("diff", "path", "web/notes.md"), nil, nil)

	var preview FilePreview
	s.ask(t, http.StatusOK, http.MethodGet, route("file", "path", "web/notes.md"), nil, &preview)
	if preview.Path != "web/notes.md" || preview.Content != "# Notes\n" {
		t.Errorf("preview: %+v", preview)
	}
	s.ask(t, http.StatusNotFound, http.MethodGet, route("file", "path", "api/notes.md"), nil, nil)

	var opened struct{ Path string }
	s.ask(t, http.StatusOK, http.MethodPost, route("open"), map[string]any{"path": "web/page.html"}, &opened)
	if opened.Path != "web/page.html" || len(s.opened) != 1 || filepath.Base(filepath.Dir(s.opened[0])) != "web" {
		t.Errorf("answered %q and opened %q", opened.Path, s.opened)
	}

	// Nothing leads out of a folder, not even into another one, and a path without a folder's name is not guessed at.
	for _, p := range []string{
		"notes.md", "src/main.go", "other/notes.md", "api", "api/", "api/.", ".", "", "/notes.md",
		"api/../web/notes.md", "api/../web/page.html", "../secret.txt", "api/../../secret.txt", "web/../../secret.txt", "../web/notes.md",
		"api//../../secret.txt", filepath.Join(filepath.Dir(s.api), "secret.txt"), "web/\x00",
	} {
		for _, what := range []string{"diff", "file"} {
			text := s.ask(t, http.StatusBadRequest, http.MethodGet, route(what, "path", p), nil, nil)
			if strings.Contains(text, "TOPSECRET") {
				t.Errorf("%s %q: %s", what, p, text)
			}
		}
		s.ask(t, http.StatusBadRequest, http.MethodPost, route("open"), map[string]any{"path": p}, nil)
	}
	for _, from := range []string{"old.txt", "web/notes.md", "../secret.txt"} {
		s.ask(t, http.StatusBadRequest, http.MethodGet, route("diff", "path", "api/moved.txt", "from", from), nil, nil)
	}
	s.ask(t, http.StatusBadRequest, http.MethodGet, route("file", "path", "api/.git/config"), nil, nil)
	if len(s.opened) != 1 {
		t.Errorf("opened %q", s.opened)
	}
}

// A folder that can't be read does not take the others with it.
func TestWorkspaceRoutesWithoutOneOfTheFolders(t *testing.T) {
	s := newTwoFolderServer(t)
	id := s.create(t, map[string]any{"folders": []string{s.web, s.api}}).ID
	if err := os.RemoveAll(s.web); err != nil {
		t.Fatal(err)
	}
	var changes Changes
	s.ask(t, http.StatusOK, http.MethodGet, "/workspace/changes?session="+id, nil, &changes)
	if len(changes.Folders) != 2 || changes.Folders[0].Reason != "failed" || changes.Folders[0].Files == nil || len(changes.Folders[1].Files) != 2 {
		t.Errorf("changes: %+v", changes)
	}
	var files FileList
	s.ask(t, http.StatusOK, http.MethodGet, "/workspace/files?session="+id, nil, &files)
	if want := []string{"api/moved.txt", "api/src/main.go"}; !slices.Equal(files.Files, want) || files.Total != 2 {
		t.Errorf("files: %+v, want %q", files, want)
	}

	if err := os.Rename(s.api, s.api+"-away"); err != nil {
		t.Fatal(err)
	}
	s.ask(t, http.StatusInternalServerError, http.MethodGet, "/workspace/changes?session="+id, nil, nil)
}

// A server started in several folders starts new sessions in all of them, unless told otherwise.
func TestSeveralDefaultFolders(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mkdirs(t, dir, "api", "web", "docs")
	both := []string{filepath.Join(dir, "api"), filepath.Join(dir, "web")}
	mgr := NewSessionManager(ManagerOptions{
		Registry:       makeServerScriptedRegistry(provider.NewScriptedProvider(nil, "mock")),
		Provider:       "mock",
		DefaultFolders: both,
	})
	t.Cleanup(func() { _ = mgr.Dispose(ctx) })

	list, err := mgr.List()
	if err != nil || !slices.Equal(list.DefaultFolders, both) || !slices.Equal(list.Workspaces, both) || list.DefaultWorkspaceMode != types.WorkspaceModeCoding {
		t.Errorf("the list says %q, used before %q (%s), %v; want %q", list.DefaultFolders, list.Workspaces, list.DefaultWorkspaceMode, err, both)
	}
	ms, err := mgr.Create(ctx, CreateSessionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ms.Session.Roots(), types.NameRoots(both)) {
		t.Errorf("a new session works in %+v, want %q", ms.Session.Roots(), both)
	}
	docs := filepath.Join(dir, "docs")
	if ms, err = mgr.Create(ctx, CreateSessionOptions{Folders: []string{docs}}); err != nil || ms.Session.Cwd() != docs || len(ms.Session.Roots()) != 1 {
		t.Errorf("one for docs: %v, %v", ms, err)
	}

	// Whatever the mode by default: without folders there is none.
	bare := NewSessionManager(ManagerOptions{Registry: provider.NewRegistry(), DefaultWorkspaceMode: types.WorkspaceModeGeneral})
	t.Cleanup(func() { _ = bare.Dispose(ctx) })
	list, err = bare.List()
	if err != nil || list.DefaultFolders == nil || len(list.DefaultFolders) != 0 || list.DefaultWorkspaceMode != types.WorkspaceModeNone {
		t.Errorf("a server without folders says %#v (%s), %v; want none, not null", list.DefaultFolders, list.DefaultWorkspaceMode, err)
	}
}
