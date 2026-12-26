package server

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/store"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

func TestExtendWorkspacesKeepsWhatIsThere(t *testing.T) {
	dir := t.TempDir()
	mkdirs(t, dir, "work/api/src", "work/api/Web", "web", "docs", "other/docs", "foo/foo")
	at := func(name string) string { return filepath.Join(dir, filepath.FromSlash(name)) }
	api, web, docs := at("work/api"), at("web"), at("docs")

	one := types.SingleRoot(api)
	// api has a folder called Web, and "Web/x" in the conversation so far is a file in there.
	two, err := extendWorkspaces(one, []string{web, api})
	want := []types.WorkspaceRoot{{Name: "api", Path: api}, {Name: "web-2", Path: web}}
	if err != nil || !slices.Equal(two, want) {
		t.Fatalf("got %+v, %v; want %+v", two, err, want)
	}
	three, err := extendWorkspaces(two, []string{api, web, docs})
	if want = append(want, types.WorkspaceRoot{Name: "docs", Path: docs}); err != nil || !slices.Equal(three, want) {
		t.Errorf("got %+v, %v; want %+v", three, err, want)
	}
	if got, err := extendWorkspaces(two, []string{web, api}); err != nil || !slices.Equal(got, two) {
		t.Errorf("the same folders: %+v, %v", got, err)
	}
	// The name of an only folder has not been in a path yet either.
	foo := types.SingleRoot(at("foo"))
	want = []types.WorkspaceRoot{{Name: "foo-2", Path: at("foo")}, {Name: "docs", Path: docs}}
	if got, err := extendWorkspaces(foo, []string{at("foo"), docs}); err != nil || !slices.Equal(got, want) {
		t.Errorf("got %+v, %v; want %+v", got, err, want)
	}

	many := []string{api}
	for name := range strings.SplitSeq("abcdefgh", "") {
		mkdirs(t, dir, "many/"+name)
		many = append(many, at("many/"+name))
	}
	for what, tc := range map[string]struct {
		folders []string
		want    string
	}{
		"without the first":  {[]string{web, docs}, "not removed"},
		"without the second": {[]string{api, docs}, "not removed"},
		"inside one":         {[]string{api, web, at("work/api/src")}, "overlap"},
		"around one":         {[]string{api, web, at("work")}, "overlap"},
		"one twice":          {[]string{api, web, api}, "overlap"},
		"a new one twice":    {[]string{api, web, docs, docs}, "overlap"},
		"missing":            {[]string{api, web, at("gone")}, "gone: "},
		"too many":           {many, "at most"},
	} {
		if got, err := extendWorkspaces(two, tc.folders); err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), dir) {
			t.Errorf("%s: got %+v, %v; want an error with %q and without a path", what, got, err, tc.want)
		}
	}
}

// A session that has worked in one folder goes on in two: with the tools, in the saved file, in a fork and in a rollback.
func TestAddFolderToASessionThatHasBeenWorking(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mkdirs(t, dir, "api/web", "web", "cfg")
	api, web := filepath.Join(dir, "api"), filepath.Join(dir, "web")
	put := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) string {
		raw, _ := os.ReadFile(path)
		return string(raw)
	}
	put(filepath.Join(api, "main.txt"), "one")
	put(filepath.Join(web, "AGENTS.md"), "Use tabs in web.")

	write := func(path, text string) provider.ScriptStep {
		return provider.ScriptStep{ToolCalls: []provider.ScriptedToolCall{{Name: "write_file", Input: map[string]any{"path": path, "contents": text}}}}
	}
	sp := provider.NewScriptedProvider([]provider.ScriptStep{
		write("main.txt", "two"), {Text: "done"},
		// "web/x.txt" is as it was before: a file in api, which is not guessed at.
		write("web/x.txt", "lost"), write("web-2/new.txt", "new"), write("api/main.txt", "three"), {Text: "done"},
	}, "mock")
	newManager := func() *SessionManager {
		return NewSessionManager(ManagerOptions{
			Registry: makeServerScriptedRegistry(sp), Provider: "mock",
			Store:        store.NewSessionStore(filepath.Join(dir, "cfg", "sessions")),
			SnapshotsDir: filepath.Join(dir, "cfg", "snapshots"),
			AutoApprove:  []core.Risk{core.RiskRead, core.RiskWrite, core.RiskExec},
		})
	}
	mgr := newManager()
	t.Cleanup(func() { _ = mgr.Dispose(ctx) })
	ms, err := mgr.Create(ctx, CreateSessionOptions{Folders: []string{api}, WorkspaceMode: types.WorkspaceModeGeneral})
	if err != nil {
		t.Fatal(err)
	}
	if err := ms.Session.Send(ctx, "first"); err != nil {
		t.Fatal(err)
	}
	first := ms.Session.Checkpoints()[0].ID

	// The mode may go up in the same step.
	if _, err := mgr.UpdateWorkspace(ctx, ms.ID, []string{api, web}, types.WorkspaceModeCoding); err != nil {
		t.Fatal(err)
	}
	roots := []types.WorkspaceRoot{{Name: "api", Path: api}, {Name: "web-2", Path: web}}
	if got := ms.Session.Roots(); !slices.Equal(got, roots) || ms.Session.WorkspaceMode() != types.WorkspaceModeCoding {
		t.Fatalf("works in %+v (%s), want %+v", got, ms.Session.WorkspaceMode(), roots)
	}
	if _, err := mgr.UpdateWorkspace(ctx, ms.ID, []string{web}, types.WorkspaceModeCoding); err == nil {
		t.Error("the first folder was removed")
	}
	if err := ms.Session.Send(ctx, "second"); err != nil {
		t.Fatal(err)
	}
	if read(filepath.Join(web, "new.txt")) != "new" || read(filepath.Join(api, "main.txt")) != "three" {
		t.Error("the tools do not work in both folders")
	}
	if read(filepath.Join(web, "x.txt"))+read(filepath.Join(api, "web", "x.txt")) != "" {
		t.Error("a path from before the folder was added was guessed at")
	}
	req := sp.Requests[len(sp.Requests)-1]
	for _, want := range []string{"- web-2: " + web, "starts with none of these names is in `api`", "Use tabs in web."} {
		if strings.Count(req.System, want) != 1 {
			t.Errorf("the prompt has %q %d times, want once:\n%s", want, strings.Count(req.System, want), req.System)
		}
	}
	hasCwd := false
	for _, tool := range req.Tools {
		props, _ := tool.InputSchema["properties"].(map[string]any)
		hasCwd = hasCwd || tool.Name == "run_command" && props["cwd"] != nil
	}
	if !hasCwd {
		t.Error("run_command does not ask for the folder")
	}

	fork, err := mgr.Fork(ctx, ms.ID, ForkSessionOptions{TargetNodeID: &first})
	if err != nil || !slices.Equal(fork.Session.Roots(), roots) {
		t.Errorf("a fork from before: %+v, %v", fork, err)
	}

	id := ms.ID
	_ = mgr.Dispose(ctx)
	mgr = newManager()
	if ms, err = mgr.Open(ctx, id, OpenOverrides{}); err != nil {
		t.Fatal(err)
	}
	if got := ms.Session.Roots(); !slices.Equal(got, roots) || ms.Session.WorkspaceMode() != types.WorkspaceModeCoding {
		t.Errorf("opened again in %+v (%s), want %+v", got, ms.Session.WorkspaceMode(), roots)
	}

	opts := RollbackSessionOptions{TargetID: &first, Scope: types.RollbackBoth}
	preview, err := mgr.PreviewRollback(ctx, id, opts)
	if err != nil || !preview.WorkspaceAvailable || !preview.Partial || len(preview.Files) != 1 || preview.Files[0].Path != "api/main.txt" ||
		!strings.Contains(strings.Join(preview.Warnings, "\n"), "web-2") {
		t.Errorf("preview: %+v, %v", preview, err)
	}
	if _, err := mgr.Rollback(ctx, id, opts); err != nil {
		t.Fatal(err)
	}
	if read(filepath.Join(api, "main.txt")) != "one" || read(filepath.Join(web, "new.txt")) != "new" {
		t.Error("the rollback did not restore api alone")
	}
}

func TestFolderIsNotAddedWhileATurnRuns(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mkdirs(t, dir, "api", "web")
	api, web := filepath.Join(dir, "api"), filepath.Join(dir, "web")
	sp := provider.NewScriptedProvider([]provider.ScriptStep{
		{ToolCalls: []provider.ScriptedToolCall{{Name: "write_file", Input: map[string]any{"path": "a.txt", "contents": "a"}}}}, {Text: "done"},
	}, "mock")
	mgr := NewSessionManager(ManagerOptions{Registry: makeServerScriptedRegistry(sp), Provider: "mock"})
	t.Cleanup(func() { _ = mgr.Dispose(ctx) })
	ms, err := mgr.Create(ctx, CreateSessionOptions{Folders: []string{api}})
	if err != nil {
		t.Fatal(err)
	}
	asked := false
	ms.Session.On(func(ev core.LoggedEvent) {
		if ev.Type != core.EventApprovalRequest {
			return
		}
		asked = true
		if _, err := mgr.UpdateWorkspace(ctx, ms.ID, []string{api, web}, types.WorkspaceModeCoding); err == nil {
			t.Error("a folder was added during a turn")
		}
		ms.Session.Approve(ev.ID, core.ApprovalResponse{Allow: true})
	})
	if err := ms.Session.Send(ctx, "go"); err != nil || !asked {
		t.Fatalf("asked %v, %v", asked, err)
	}
	if got := ms.Session.Roots(); len(got) != 1 {
		t.Errorf("works in %+v", got)
	}
}
