package server

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/store"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

// A saved session goes on in its own folder and mode. What the caller asks for may attach a folder to a session
// without one, follow a folder that moved, or upgrade the mode; anything else is refused.
func TestOpenKeepsTheSavedWorkspace(t *testing.T) {
	root := t.TempDir()
	api, web, gone := filepath.Join(root, "api"), filepath.Join(root, "web"), filepath.Join(root, "gone")
	for _, dir := range []string{api, web} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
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
		{"its own folder named", api, general, OpenOverrides{Cwd: api}, api, general, ""},
		{"another folder", api, general, OpenOverrides{Cwd: web}, "", "", "Start a new session"},
		{"another folder in its own mode", api, coding, OpenOverrides{Cwd: web, WorkspaceMode: coding}, "", "", "Start a new session"},
		{"upgrade", api, general, OpenOverrides{WorkspaceMode: coding}, api, coding, ""},
		{"downgrade", api, coding, OpenOverrides{WorkspaceMode: general}, "", "", "from coding to general"},
		{"detach", api, coding, OpenOverrides{WorkspaceMode: none}, "", "", "from coding to none"},
		{"attach", "", none, OpenOverrides{Cwd: web}, web, coding, ""},
		{"attach in a mode", "", none, OpenOverrides{Cwd: web, WorkspaceMode: general}, web, general, ""},
		{"attach nothing", "", none, OpenOverrides{WorkspaceMode: general}, "", "", "folder is required"},
		{"folder gone", gone, general, OpenOverrides{}, "", "", "--cwd"},
		{"folder moved", gone, general, OpenOverrides{Cwd: web}, web, general, ""},
		{"folder moved to nowhere", gone, general, OpenOverrides{Cwd: filepath.Join(root, "nowhere")}, "", "", "does not exist"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			ss := store.NewSessionStore(dir)
			rec := ss.Record("mock", "m", types.SingleRoot(tc.savedCwd), store.RecordingOptions{WorkspaceMode: tc.savedMode})
			rec.RecordEvent(types.HistoryEvent{Type: types.HistoryEventMessage, Node: &types.HistoryNode{
				ID: "u1", At: 1,
				Message: types.Message{ID: "u1", Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}},
			}})
			rec.Stop()
			file := filepath.Join(dir, rec.ID+".jsonl")
			before, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}

			mgr := NewSessionManager(ManagerOptions{
				Registry: makeServerScriptedRegistry(provider.NewScriptedProvider(nil, "mock")),
				Store:    ss,
				Provider: "mock",
				Cwd:      web, // where the server was started: no business of a saved session
			})
			ms, err := mgr.Open(context.Background(), rec.ID, tc.ask)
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
			loaded, err := ss.Load(rec.ID)
			if err != nil {
				t.Fatal(err)
			}
			if loaded.Meta.Cwd != tc.wantCwd || loaded.Meta.WorkspaceMode != tc.wantMode {
				t.Errorf("saved as %q (%s), want %q (%s)", loaded.Meta.Cwd, loaded.Meta.WorkspaceMode, tc.wantCwd, tc.wantMode)
			}
		})
	}
}

// Snapshots know one folder, so until they know several no session may work in more: it could restore a file of one over
// a file of another.
func TestSavedSessionWithSeveralFoldersIsNotOpened(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	var paths []string
	for _, name := range []string{"api", "web"} {
		path := filepath.Join(dir, name)
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	ss := store.NewSessionStore(filepath.Join(dir, "sessions"))
	rec := ss.Record("mock", "m", types.NameRoots(paths), store.RecordingOptions{WorkspaceMode: types.WorkspaceModeCoding})
	rec.RecordEvent(types.HistoryEvent{Type: types.HistoryEventMessage, Node: &types.HistoryNode{
		ID: "u1", At: 1,
		Message: types.Message{ID: "u1", Role: "user", Content: []types.ContentPart{{Type: "text", Text: "hi"}}},
	}})
	rec.Stop()
	mgr := NewSessionManager(ManagerOptions{
		Registry: makeServerScriptedRegistry(provider.NewScriptedProvider(nil, "mock")),
		Store:    ss,
		Provider: "mock",
	})
	t.Cleanup(func() { _ = mgr.Dispose(ctx) })

	for what, try := range map[string]func() (*ManagedSession, error){
		"open":        func() (*ManagedSession, error) { return mgr.Open(ctx, rec.ID, OpenOverrides{}) },
		"open in one": func() (*ManagedSession, error) { return mgr.Open(ctx, rec.ID, OpenOverrides{Cwd: paths[0]}) },
		"fork":        func() (*ManagedSession, error) { return mgr.Fork(ctx, rec.ID, ForkSessionOptions{}) },
		"fork to one": func() (*ManagedSession, error) { return mgr.Fork(ctx, rec.ID, ForkSessionOptions{Cwd: paths[0]}) },
		"fork to nothing": func() (*ManagedSession, error) {
			return mgr.Fork(ctx, rec.ID, ForkSessionOptions{WorkspaceMode: types.WorkspaceModeNone})
		},
	} {
		if ms, err := try(); err == nil || !strings.Contains(err.Error(), "several folders (api, web)") {
			t.Errorf("%s: %v, %v; want a refusal that names the folders", what, ms, err)
		}
	}
	if list, err := ss.List(store.ListFilter{}); err != nil || len(list) != 1 {
		t.Errorf("%d saved sessions, %v", len(list), err)
	}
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
			Registry:     makeServerScriptedRegistry(provider.NewScriptedProvider(steps, "mock")),
			Store:        store.NewSessionStore(filepath.Join(root, "sessions")),
			SnapshotsDir: filepath.Join(root, "snapshots"),
			Provider:     "mock",
			Cwd:          api,
			AutoApprove:  []core.Risk{core.RiskRead, core.RiskWrite},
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
	if ms, err = mgr.Open(ctx, ms.ID, OpenOverrides{Cwd: moved}); err != nil {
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
