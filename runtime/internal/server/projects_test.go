package server

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/store"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

// projectManager makes managers over one config folder in dir, as a program that is started again does.
func projectManager(t *testing.T, dir string, steps ...provider.ScriptStep) *SessionManager {
	t.Helper()
	mgr := NewSessionManager(ManagerOptions{
		Registry: makeServerScriptedRegistry(provider.NewScriptedProvider(steps, "mock")),
		Provider: "mock",
		Store:    store.NewSessionStore(filepath.Join(dir, "cfg", "sessions")),
		Projects: store.NewProjectStore(filepath.Join(dir, "cfg", "projects.json")),
	})
	t.Cleanup(func() { _ = mgr.Dispose(context.Background()) })
	return mgr
}

func worksIn(ms *ManagedSession, folders ...string) bool {
	return slices.Equal(types.RootPaths(ms.Session.Roots()), folders)
}

func TestProjectFoldersReachItsSessions(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mkdirs(t, dir, "api", "web", "docs", "own")
	at := func(name string) string { return filepath.Join(dir, name) }
	api, web, docs, own := at("api"), at("web"), at("docs"), at("own")
	mgr := projectManager(t, dir, provider.ScriptStep{Text: "hello"})

	p, _, err := mgr.CreateProject(ctx, ProjectOptions{Folders: []string{api, web}}, nil)
	if err != nil || p.Name != "api" {
		t.Fatalf("%+v, %v", p, err)
	}
	started, err := mgr.Create(ctx, CreateSessionOptions{ProjectID: p.ID})
	if err != nil || !worksIn(started, api, web) {
		t.Fatalf("a session started in the project: %+v, %v", started, err)
	}
	if err := started.Session.Send(ctx, "hi"); err != nil {
		t.Fatal(err)
	}

	moved, err := mgr.Create(ctx, CreateSessionOptions{Folders: []string{own}})
	if err != nil {
		t.Fatal(err)
	}
	if warnings, err := mgr.MoveSession(ctx, moved.ID, p.ID); err != nil || len(warnings) != 0 || !worksIn(moved, own, api, web) {
		t.Errorf("moved in: %+v, %v, %v", moved.Session.Roots(), warnings, err)
	}
	// A session that had no folder may not run commands because of the project.
	bare, err := mgr.Create(ctx, CreateSessionOptions{WorkspaceMode: types.WorkspaceModeNone})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.MoveSession(ctx, bare.ID, p.ID); err != nil || !worksIn(bare, api, web) || bare.Session.WorkspaceMode() != types.WorkspaceModeGeneral {
		t.Errorf("moved in without folders: %+v (%s), %v", bare.Session.Roots(), bare.Session.WorkspaceMode(), err)
	}

	// Another primary folder, one more and one less. The sessions only get the new one.
	p, warnings, err := mgr.UpdateProject(ctx, p.ID, ProjectOptions{Name: " My  app ", Folders: []string{docs, api}})
	if err != nil || len(warnings) != 0 || p.Name != "My app" || !slices.Equal(p.Folders, []string{docs, api}) {
		t.Fatalf("%+v, %v, %v", p, warnings, err)
	}
	if !worksIn(started, api, web, docs) || !worksIn(moved, own, api, web, docs) {
		t.Errorf("after the change: %+v and %+v", started.Session.Roots(), moved.Session.Roots())
	}
	later, err := mgr.Create(ctx, CreateSessionOptions{ProjectID: p.ID})
	if err != nil || !worksIn(later, docs, api) {
		t.Errorf("a later session: %+v, %v", later, err)
	}

	fork, err := mgr.Fork(ctx, started.ID, ForkSessionOptions{})
	if err != nil || mgr.Summarize(fork).ProjectID != p.ID {
		t.Errorf("a fork is not in the project of its source: %v", err)
	}
	if _, err := mgr.MoveSession(ctx, moved.ID, ""); err != nil || mgr.Summarize(moved).ProjectID != "" || !worksIn(moved, own, api, web, docs) {
		t.Errorf("moved out: %+v, %v", mgr.Summarize(moved), err)
	}
	if err := mgr.Delete(ctx, fork.ID); err != nil {
		t.Fatal(err)
	}
	if got := mgr.projects().Sessions; !maps.Equal(got, map[string]string{started.ID: p.ID, bare.ID: p.ID, later.ID: p.ID}) {
		t.Errorf("the project has %v", got)
	}

	// Saved sessions get the folders when they are opened.
	id := started.ID
	_ = mgr.Dispose(ctx)
	mgr = projectManager(t, dir)
	if _, _, err := mgr.UpdateProject(ctx, p.ID, ProjectOptions{Name: "My app", Folders: []string{docs, api, own}}); err != nil {
		t.Fatal(err)
	}
	if fork, err = mgr.Fork(ctx, id, ForkSessionOptions{}); err != nil || !worksIn(fork, api, web, docs, own) {
		t.Errorf("a fork of a saved session does not have the project's folders: %+v, %v", fork, err)
	}
	if started, err = mgr.Open(ctx, id, OpenOverrides{}); err != nil || !worksIn(started, api, web, docs, own) {
		t.Fatalf("opened again: %+v, %v", started, err)
	}
	if err := mgr.DeleteProject(p.ID); err != nil {
		t.Fatal(err)
	}
	list, err := mgr.List()
	if err != nil || len(list.Projects) != 0 || list.Projects == nil || len(list.Sessions) != 2 || list.Sessions[0].ProjectID+list.Sessions[1].ProjectID != "" {
		t.Errorf("without the project: %+v, %v", list, err)
	}
}

func TestSessionThatCannotHaveAProjectFolderSaysSo(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mkdirs(t, dir, "repo/sub", "web")
	repo, sub, web := filepath.Join(dir, "repo"), filepath.Join(dir, "repo", "sub"), filepath.Join(dir, "web")
	mgr := projectManager(t, dir)
	ms, err := mgr.Create(ctx, CreateSessionOptions{Folders: []string{sub}})
	if err != nil {
		t.Fatal(err)
	}
	_, warnings, err := mgr.CreateProject(ctx, ProjectOptions{Name: "Both", Folders: []string{repo, web}}, []string{ms.ID})
	if err != nil || len(warnings) != 1 || !strings.Contains(warnings[0], "overlap") || !worksIn(ms, sub, web) {
		t.Errorf("%+v, %v, %v", ms.Session.Roots(), warnings, err)
	}
	if mgr.Summarize(ms).ProjectID == "" {
		t.Error("the session is not in the project")
	}
}

func TestProjectFoldersWaitForTheTurnToEnd(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mkdirs(t, dir, "api", "web")
	api, web := filepath.Join(dir, "api"), filepath.Join(dir, "web")
	mgr := projectManager(t, dir, provider.ScriptStep{
		ToolCalls: []provider.ScriptedToolCall{{Name: "write_file", Input: map[string]any{"path": "a.txt", "contents": "a"}}},
	}, provider.ScriptStep{Text: "done"})
	p, _, err := mgr.CreateProject(ctx, ProjectOptions{Folders: []string{api}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ms, err := mgr.Create(ctx, CreateSessionOptions{ProjectID: p.ID})
	if err != nil {
		t.Fatal(err)
	}
	ms.Session.On(func(ev core.LoggedEvent) {
		if ev.Type != core.EventApprovalRequest {
			return
		}
		if _, warnings, err := mgr.UpdateProject(ctx, p.ID, ProjectOptions{Folders: []string{api, web}}); err != nil || len(warnings) != 0 || !worksIn(ms, api) {
			t.Errorf("during a turn: %+v, %v, %v", ms.Session.Roots(), warnings, err)
		}
		ms.Session.Approve(ev.ID, core.ApprovalResponse{Allow: true})
	})
	if err := ms.Session.Send(ctx, "go"); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); !worksIn(ms, api, web); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("after the turn it works in %+v", ms.Session.Roots())
		}
	}
}

func TestProjectRoutes(t *testing.T) {
	dir := t.TempDir()
	mkdirs(t, dir, "api", "api/src")
	api := filepath.Join(dir, "api")
	mgr := projectManager(t, dir)
	srv, err := StartPanelServer(mgr, PanelServerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close(context.Background()) })
	call := func(want int, method, path string, body any) map[string]any {
		t.Helper()
		status, _, raw := httpJSON(t, "http://"+srv.Addr, method, path, srv.Token, body)
		if status != want {
			t.Fatalf("%s %s: %d %s", method, path, status, raw)
		}
		var res map[string]any
		if err := json.Unmarshal([]byte(raw), &res); err != nil {
			t.Fatal(err)
		}
		return res
	}
	type m = map[string]any

	for _, bad := range []m{
		{}, {"name": " "}, {"folders": "x"}, {"name": 1},
		{"name": "a", "folders": []string{"api"}},
		{"name": "a", "folders": []string{api, filepath.Join(api, "src")}},
		{"name": "a", "folders": []string{filepath.Join(dir, "gone")}},
	} {
		call(http.StatusBadRequest, "POST", "/projects", bad)
	}
	call(http.StatusNotFound, "POST", "/projects", m{"name": "a", "sessions": []string{"nope"}})
	if got := call(http.StatusOK, "GET", "/sessions", nil)["projects"].([]any); len(got) != 0 {
		t.Fatalf("a refused project was kept: %v", got)
	}

	// Without folders it only keeps sessions together.
	project := call(http.StatusOK, "POST", "/projects", m{"name": "Notes"})["project"].(m)
	path := "/projects/" + project["id"].(string)
	session := call(http.StatusOK, "POST", "/sessions", m{"projectId": project["id"], "workspaceMode": "none"})["session"].(m)
	if session["projectId"] != project["id"] {
		t.Errorf("started in %v", session["projectId"])
	}
	move := "/sessions/" + session["id"].(string) + "/project"
	call(http.StatusOK, "POST", move, m{"projectId": nil})
	call(http.StatusNotFound, "POST", move, m{"projectId": "nope"})
	call(http.StatusNotFound, "POST", "/sessions/nope/project", m{"projectId": project["id"]})
	call(http.StatusOK, "POST", move, m{"projectId": project["id"]})
	changed := call(http.StatusOK, "POST", path, m{"name": "Notes", "folders": []string{api}})
	if folders := changed["project"].(m)["folders"].([]any); len(folders) != 1 || changed["warnings"] == nil {
		t.Errorf("changed to %v", changed)
	}
	list := call(http.StatusOK, "GET", "/sessions", nil)
	if row := list["sessions"].([]any)[0].(m); row["projectId"] != project["id"] || row["cwd"] != api {
		t.Errorf("listed as %v", row)
	}
	call(http.StatusOK, "DELETE", path, nil)
	call(http.StatusNotFound, "DELETE", path, nil)
	call(http.StatusNotFound, "POST", path, m{"name": "a"})
	call(http.StatusNotFound, "POST", "/projects/a/b", m{"name": "a"})
	call(http.StatusNotFound, "GET", "/projects", nil)
}

func TestProjectWithAMissingFolderCanBeRenamed(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mgr := projectManager(t, dir)
	gone := filepath.Join(dir, "gone")
	if err := mgr.options.Projects.Update(func(all *store.Projects) error {
		all.Projects = []store.Project{{ID: "p", Name: "Old", Folders: []string{gone}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if p, _, err := mgr.UpdateProject(ctx, "p", ProjectOptions{Name: "New", Folders: []string{gone}}); err != nil || p.Name != "New" {
		t.Errorf("%+v, %v", p, err)
	}
	if p, _, err := mgr.UpdateProject(ctx, "p", ProjectOptions{Name: "New"}); err != nil || len(p.Folders) != 0 {
		t.Errorf("%+v, %v", p, err)
	}
}

func TestServerWithoutProjects(t *testing.T) {
	mgr := NewSessionManager(ManagerOptions{Registry: provider.NewRegistry()})
	if list, err := mgr.List(); err != nil || list.Projects != nil {
		t.Errorf("%+v, %v", list.Projects, err)
	}
	if _, _, err := mgr.CreateProject(context.Background(), ProjectOptions{Name: "a"}, nil); err == nil {
		t.Error("made a project")
	}
}
