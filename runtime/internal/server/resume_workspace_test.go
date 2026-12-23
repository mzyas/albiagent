package server

import (
	"bytes"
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

// saveIn saves a session that works in roots, and returns its id.
func saveIn(ss *store.SessionStore, roots []types.WorkspaceRoot, mode types.WorkspaceMode) string {
	rec := ss.Record("mock", "m", roots, store.RecordingOptions{WorkspaceMode: mode})
	rec.RecordEvent(types.HistoryEvent{Type: types.HistoryEventMessage, Node: &types.HistoryNode{
		ID: "u1", At: 1,
		Message: types.Message{ID: "u1", Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}},
	}})
	rec.Stop()
	return rec.ID
}

// A saved session goes on in its own folder and mode. What the caller asks for may attach a folder to a session
// without one, follow a folder that moved, or upgrade the mode; anything else is refused.
func TestOpenKeepsTheSavedWorkspace(t *testing.T) {
	root := t.TempDir()
	api, web, gone := filepath.Join(root, "api"), filepath.Join(root, "web"), filepath.Join(root, "gone")
	mkdirs(t, root, "api", "web")
	const none, general, coding = types.WorkspaceModeNone, types.WorkspaceModeGeneral, types.WorkspaceModeCoding

	for _, tc := range []struct {
		name      string
		savedCwd  string
		savedMode types.WorkspaceMode
		ask       OpenOverrides
		wantCwd   string
		wantMode  types.WorkspaceMode
		wantErr   string // part of the message when it is refused
	}{
		{"nothing asked", api, general, OpenOverrides{}, api, general, ""},
		{"nothing asked, no workspace", "", none, OpenOverrides{}, "", none, ""},
		{"its own folder named", api, general, OpenOverrides{Folders: []string{api}}, api, general, ""},
		{"another folder", api, general, OpenOverrides{Folders: []string{web}}, "", "", "Start a new session"},
		{"another folder in its own mode", api, coding, OpenOverrides{Folders: []string{web}, WorkspaceMode: coding}, "", "", "Start a new session"},
		{"upgrade", api, general, OpenOverrides{WorkspaceMode: coding}, api, coding, ""},
		{"downgrade", api, coding, OpenOverrides{WorkspaceMode: general}, "", "", "from coding to general"},
		{"detach", api, coding, OpenOverrides{WorkspaceMode: none}, "", "", "from coding to none"},
		{"attach", "", none, OpenOverrides{Folders: []string{web}}, web, coding, ""},
		{"attach in a mode", "", none, OpenOverrides{Folders: []string{web}, WorkspaceMode: general}, web, general, ""},
		{"attach nothing", "", none, OpenOverrides{WorkspaceMode: general}, "", "", "folder is required"},
		{"folder gone", gone, general, OpenOverrides{}, "", "", "--cwd"},
		{"folder moved", gone, general, OpenOverrides{Folders: []string{web}}, web, general, ""},
		{"folder moved, and another added", gone, general, OpenOverrides{Folders: []string{web, api}}, "", "", "can't go on in several"},
		{"folder moved to nowhere", gone, general, OpenOverrides{Folders: []string{filepath.Join(root, "nowhere")}}, "", "", "does not exist"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			ss := store.NewSessionStore(dir)
			id := saveIn(ss, types.SingleRoot(tc.savedCwd), tc.savedMode)
			file := filepath.Join(dir, id+".jsonl")
			before, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}

			mgr := NewSessionManager(ManagerOptions{
				Registry:       makeServerScriptedRegistry(provider.NewScriptedProvider(nil, "mock")),
				Store:          ss,
				Provider:       "mock",
				DefaultFolders: []string{web}, // where the server was started: no business of a saved session
			})
			ms, err := mgr.Open(context.Background(), id, tc.ask)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("Open: %v, want an error with %q", err, tc.wantErr)
				}
			} else if err != nil {
				t.Fatalf("Open: %v", err)
			} else if s := ms.Session; s.Cwd() != tc.wantCwd || s.WorkspaceMode() != tc.wantMode {
				t.Errorf("works in %q (%s), want %q (%s)", s.Cwd(), s.WorkspaceMode(), tc.wantCwd, tc.wantMode)
			}
			if err := mgr.Dispose(context.Background()); err != nil {
				t.Fatal(err)
			}

			after, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			changed := tc.wantErr == "" && (tc.wantCwd != tc.savedCwd || tc.wantMode != tc.savedMode)
			if !changed {
				if !bytes.Equal(before, after) {
					t.Errorf("the saved session was written to:\n%s", after)
				}
				return
			}
			loaded, err := ss.Load(id)
			if err != nil {
				t.Fatal(err)
			}
			if loaded.Meta.Cwd != tc.wantCwd || loaded.Meta.WorkspaceMode != tc.wantMode {
				t.Errorf("saved as %q (%s), want %q (%s)", loaded.Meta.Cwd, loaded.Meta.WorkspaceMode, tc.wantCwd, tc.wantMode)
			}
		})
	}
}

// A saved session with several folders goes on in all of them, under the names it was saved with, or not at all. So does a
// fork of it: its history is full of paths that start with those names.
func TestSavedSessionKeepsItsSeveralFolders(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mkdirs(t, dir, "api", "web", "other")
	api, web, other := filepath.Join(dir, "api"), filepath.Join(dir, "web"), filepath.Join(dir, "other")
	saved := []types.WorkspaceRoot{{Name: "api", Path: api}, {Name: "site", Path: web}} // not what web would be called now
	ss := store.NewSessionStore(filepath.Join(dir, "sessions"))
	save := func() string { return saveIn(ss, saved, types.WorkspaceModeGeneral) }
	mgr := NewSessionManager(ManagerOptions{
		Registry: makeServerScriptedRegistry(provider.NewScriptedProvider(nil, "mock")),
		Store:    ss,
		Provider: "mock",
	})
	t.Cleanup(func() { _ = mgr.Dispose(ctx) })
	open := func(ask OpenOverrides) (*ManagedSession, error) { return mgr.Open(ctx, save(), ask) }
	fork := func(ask ForkSessionOptions) (*ManagedSession, error) { return mgr.Fork(ctx, save(), ask) }
	keeps := func(what string, mode types.WorkspaceMode, ms *ManagedSession, err error) {
		t.Helper()
		if err != nil {
			t.Errorf("%s: %v", what, err)
			return
		}
		ms.Recording.Flush()
		loaded, err := ss.Load(ms.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got := ms.Session.Roots(); !slices.Equal(got, saved) || ms.Session.WorkspaceMode() != mode {
			t.Errorf("%s: works in %+v (%s), want %+v (%s)", what, got, ms.Session.WorkspaceMode(), saved, mode)
		}
		if got := loaded.Meta.Roots; !slices.Equal(got, saved) || loaded.Meta.WorkspaceMode != mode {
			t.Errorf("%s: saved with %+v (%s), want %+v (%s)", what, got, loaded.Meta.WorkspaceMode, saved, mode)
		}
	}
	refused := func(what, want string, ms *ManagedSession, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, %v; want an error with %q", what, ms, err, want)
		}
	}
	const general, coding = types.WorkspaceModeGeneral, types.WorkspaceModeCoding

	save()
	list, err := mgr.List()
	if err != nil || len(list.Sessions) != 1 || !slices.Equal(list.Sessions[0].Roots, saved) || !slices.Equal(list.Workspaces, []string{api, web}) {
		t.Errorf("listed %+v, %v; want the session and both folders", list, err)
	}

	ms, err := open(OpenOverrides{})
	keeps("open", general, ms, err)
	live := ms.ID
	ms, err = open(OpenOverrides{Folders: []string{web, api}})
	keeps("open, all folders named", general, ms, err)
	ms, err = open(OpenOverrides{WorkspaceMode: coding})
	keeps("open to code", coding, ms, err)
	ms, err = fork(ForkSessionOptions{})
	keeps("fork", general, ms, err)
	ms, err = fork(ForkSessionOptions{WorkspaceMode: coding})
	keeps("fork to code", coding, ms, err)
	ms, err = mgr.Fork(ctx, live, ForkSessionOptions{})
	keeps("fork of a running session", general, ms, err)

	for what, folders := range map[string][]string{"one": {api}, "others": {api, other}, "more": {api, web, other}} {
		ms, err = open(OpenOverrides{Folders: folders})
		refused("open in "+what, "Start a new session", ms, err)
	}
	ms, err = open(OpenOverrides{WorkspaceMode: types.WorkspaceModeNone})
	refused("open in none", "from general to none", ms, err)
	for what, ask := range map[string]ForkSessionOptions{"one": {Cwd: api}, "another": {Cwd: other}, "none": {WorkspaceMode: types.WorkspaceModeNone}} {
		for _, id := range []string{live, save()} {
			ms, err = mgr.Fork(ctx, id, ask)
			refused("fork to "+what, "several folders (api, site)", ms, err)
		}
	}

	if err := os.Rename(web, web+"-away"); err != nil {
		t.Fatal(err)
	}
	for _, ask := range []OpenOverrides{{}, {Folders: []string{web + "-away"}}, {Folders: []string{api, web + "-away"}}} {
		ms, err = open(ask)
		refused("open without site", "site ("+web+") no longer exists", ms, err)
	}
	ms, err = fork(ForkSessionOptions{})
	refused("fork without site", "site: That folder does not exist.", ms, err)
}

// After a session's folder moved, its old checkpoints still roll the conversation back, but leave every file alone.
func TestRollbackAfterTheFolderMovedLeavesFilesAlone(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	api, moved := filepath.Join(root, "api"), filepath.Join(root, "moved")
	if err := os.Mkdir(api, 0o755); err != nil {
		t.Fatal(err)
	}
	manager := func(steps ...provider.ScriptStep) *SessionManager {
		return NewSessionManager(ManagerOptions{
			Registry:       makeServerScriptedRegistry(provider.NewScriptedProvider(steps, "mock")),
			Store:          store.NewSessionStore(filepath.Join(root, "sessions")),
			SnapshotsDir:   filepath.Join(root, "snapshots"),
			Provider:       "mock",
			DefaultFolders: []string{api},
			AutoApprove:    []core.Risk{core.RiskRead, core.RiskWrite},
		})
	}

	mgr := manager(
		provider.ScriptStep{ToolCalls: []provider.ScriptedToolCall{
			{ID: "w1", Name: "write_file", Input: map[string]any{"path": "notes.md", "contents": "written"}},
		}},
		provider.ScriptStep{Text: "done"},
	)
	ms, err := mgr.Create(ctx, CreateSessionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := ms.Session.Send(ctx, "write the notes"); err != nil {
		t.Fatal(err)
	}
	toStart := RollbackSessionOptions{Scope: types.RollbackBoth}
	if p, err := mgr.PreviewRollback(ctx, ms.ID, toStart); err != nil || !p.WorkspaceAvailable || len(p.Files) != 1 {
		t.Fatalf("before the move the file can be rolled back: %+v, %v", p, err)
	}
	if err := mgr.Dispose(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(api, moved); err != nil {
		t.Fatal(err)
	}

	mgr = manager()
	defer func() { _ = mgr.Dispose(ctx) }()
	if ms, err = mgr.Open(ctx, ms.ID, OpenOverrides{Folders: []string{moved}}); err != nil {
		t.Fatal(err)
	}
	p, err := mgr.PreviewRollback(ctx, ms.ID, toStart)
	if err != nil || p.WorkspaceAvailable || len(p.Files) != 0 || !strings.Contains(strings.Join(p.Warnings, " "), "another folder") {
		t.Errorf("preview: %+v, %v; want no files and the reason", p, err)
	}
	if _, err := mgr.Rollback(ctx, ms.ID, toStart); err == nil || !strings.Contains(err.Error(), "another folder") {
		t.Errorf("rollback of both: %v, want it refused", err)
	}
	if n := len(ms.Session.History()); n == 0 {
		t.Error("the refused rollback dropped the conversation")
	}
	if _, err := mgr.Rollback(ctx, ms.ID, RollbackSessionOptions{Scope: types.RollbackConversation}); err != nil {
		t.Errorf("rollback of the conversation: %v", err)
	}
	if n := len(ms.Session.History()); n != 0 {
		t.Errorf("%d messages are left after the conversation was rolled back", n)
	}
	if got, err := os.ReadFile(filepath.Join(moved, "notes.md")); err != nil || string(got) != "written" {
		t.Errorf("notes.md is %q (%v), want it untouched", got, err)
	}
}

// Where a new session and a fork work when no more than some of it is asked for.
func TestWorkspaceOfNewSessionsAndForks(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	mkdirs(t, dir, "api", "web")
	api, web := filepath.Join(dir, "api"), filepath.Join(dir, "web")
	const none, general, coding = types.WorkspaceModeNone, types.WorkspaceModeGeneral, types.WorkspaceModeCoding

	for _, tc := range []struct {
		name        string
		defaults    []string
		defaultMode types.WorkspaceMode
		folders     []string
		mode        types.WorkspaceMode
		wantCwd     string
		wantMode    types.WorkspaceMode
		wantErr     string // part of the message when it is refused
		fork        ForkSessionOptions
		forkCwd     string
		forkMode    types.WorkspaceMode
	}{
		{name: "nothing", wantMode: none, forkMode: none},
		{name: "nothing, general by default", defaultMode: general, wantMode: none, forkMode: none},
		{name: "a mode without a folder", mode: general, wantErr: "folder is required"},
		{name: "an unknown mode", folders: []string{web}, mode: "x", wantErr: "Invalid workspace mode"},
		{name: "none with a folder", folders: []string{web}, mode: none, wantErr: "No workspace folder may be set"},
		{name: "the default folder", defaults: []string{api}, wantCwd: api, wantMode: coding, forkCwd: api, forkMode: coding},
		{name: "the default folder, general by default", defaults: []string{api}, defaultMode: general, wantCwd: api, wantMode: general, forkCwd: api, forkMode: general},
		{name: "none for once", defaults: []string{api}, mode: none, wantMode: none, forkMode: none},
		{name: "a folder", folders: []string{web}, wantCwd: web, wantMode: coding, forkCwd: web, forkMode: coding},
		{
			name: "a folder, general by default", defaultMode: general, folders: []string{web}, wantCwd: web, wantMode: general,
			fork: ForkSessionOptions{Cwd: api}, forkCwd: api, forkMode: general,
		},
		{name: "a fork leaves the folder", folders: []string{web}, wantCwd: web, wantMode: coding, fork: ForkSessionOptions{WorkspaceMode: none}, forkMode: none},
		{name: "a fork gets a folder", wantMode: none, fork: ForkSessionOptions{Cwd: api}, forkCwd: api, forkMode: coding},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mgr := NewSessionManager(ManagerOptions{
				Registry:             makeServerScriptedRegistry(provider.NewScriptedProvider(nil, "mock")),
				Provider:             "mock",
				DefaultFolders:       tc.defaults,
				DefaultWorkspaceMode: tc.defaultMode,
			})
			t.Cleanup(func() { _ = mgr.Dispose(ctx) })
			ms, err := mgr.Create(ctx, CreateSessionOptions{Folders: tc.folders, WorkspaceMode: tc.mode})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("got %v, want an error with %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if s := ms.Session; s.Cwd() != tc.wantCwd || s.WorkspaceMode() != tc.wantMode {
				t.Errorf("works in %q (%s), want %q (%s)", s.Cwd(), s.WorkspaceMode(), tc.wantCwd, tc.wantMode)
			}
			fork, err := mgr.Fork(ctx, ms.ID, tc.fork)
			if err != nil {
				t.Fatal(err)
			}
			if s := fork.Session; s.Cwd() != tc.forkCwd || s.WorkspaceMode() != tc.forkMode {
				t.Errorf("the fork works in %q (%s), want %q (%s)", s.Cwd(), s.WorkspaceMode(), tc.forkCwd, tc.forkMode)
			}
		})
	}
}
