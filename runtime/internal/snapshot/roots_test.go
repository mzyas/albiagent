package snapshot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/tools"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

const (
	gitKind  = types.SnapshotBackendGit
	fileKind = types.SnapshotBackendFile
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// makeRoots makes a folder of each kind, called api, web and docs. Each has files of the same names, which say whose
// they are.
func makeRoots(t *testing.T, kinds ...types.SnapshotBackendKind) []types.WorkspaceRoot {
	t.Helper()
	base := t.TempDir()
	var paths []string
	for i, kind := range kinds {
		name := []string{"api", "web", "docs"}[i]
		dir := filepath.Join(base, name)
		write(t, filepath.Join(dir, "main.txt"), name+" one")
		write(t, filepath.Join(dir, "zoo.txt"), name+" one")
		if kind == gitKind {
			requireGitBinary(t)
			runTestGit(t, dir, "init")
		}
		paths = append(paths, dir)
	}
	return types.NameRoots(paths)
}

// contents is every file of the folders, by the path the tools give it.
func contents(t *testing.T, roots []types.WorkspaceRoot) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, r := range roots {
		err := filepath.WalkDir(r.Path, func(p string, d os.DirEntry, err error) error {
			switch {
			case err != nil:
				return err
			case d.IsDir() && d.Name() == ".git":
				return filepath.SkipDir
			case d.IsDir():
				return nil
			}
			rel, _ := filepath.Rel(r.Path, p)
			raw, err := os.ReadFile(p)
			out[r.Name+"/"+filepath.ToSlash(rel)] = string(raw)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func wantContents(t *testing.T, when string, roots []types.WorkspaceRoot, want map[string]string) {
	t.Helper()
	if got := contents(t, roots); !maps.Equal(got, want) {
		t.Errorf("%s: the files are %q, want %q", when, got, want)
	}
}

// runTurn has a session that works in roots make the calls in one turn, and returns the id of the user's message.
func runTurn(t *testing.T, mgr *Manager, roots []types.WorkspaceRoot, calls ...provider.ScriptedToolCall) string {
	t.Helper()
	ctx := context.Background()
	sp := provider.NewScriptedProvider([]provider.ScriptStep{{ToolCalls: calls}, {Text: "done"}})
	sess, err := core.NewSession(core.SessionOptions{
		Providers:   provider.NewRegistry().Register("scripted", func() types.Provider { return sp }),
		Provider:    "scripted",
		Roots:       roots,
		Packs:       tools.WorkspacePacks(types.WorkspaceModeCoding, tools.CodingOptions{Roots: roots}),
		Plugins:     []core.Plugin{NewPlugin(mgr)},
		AutoApprove: []core.Risk{core.RiskRead, core.RiskWrite, core.RiskExec},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Dispose(ctx) }()
	if err := sess.Send(ctx, "go"); err != nil {
		t.Fatal(err)
	}
	return sess.Checkpoints()[0].ID
}

func writeCall(path, text string) provider.ScriptedToolCall {
	return provider.ScriptedToolCall{Name: "write_file", Input: map[string]any{"path": path, "contents": text}}
}

func beforeTurn(t *testing.T, mgr *Manager, nodeID string) SnapshotMeta {
	t.Helper()
	snap, ok := mgr.LookupForRollback([]string{nodeID}, nodeID, types.RollbackBefore)
	if !ok || snap.Phase != "before_turn" {
		t.Fatalf("no snapshot from before the turn: %+v", snap)
	}
	return snap
}

func TestEachFolderGetsItsOwnFilesBack(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		kinds   []types.SnapshotBackendKind
		oneRepo bool
	}{
		{name: "files", kinds: []types.SnapshotBackendKind{fileKind, fileKind}},
		{name: "git", kinds: []types.SnapshotBackendKind{gitKind, gitKind}},
		{name: "git and files", kinds: []types.SnapshotBackendKind{gitKind, fileKind}},
		{name: "files and git", kinds: []types.SnapshotBackendKind{fileKind, gitKind}},
		{name: "parts of a git repo", kinds: []types.SnapshotBackendKind{fileKind, fileKind}, oneRepo: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			roots := makeRoots(t, tc.kinds...)
			if tc.oneRepo {
				requireGitBinary(t)
				runTestGit(t, filepath.Dir(roots[0].Path), "init")
			}
			opts := ManagerOptions{Dir: t.TempDir(), SessionID: "s"}
			before := contents(t, roots)
			node := runTurn(t, NewManager(opts), roots,
				writeCall("api/main.txt", "api two"),
				writeCall(filepath.Join(roots[1].Path, "main.txt"), "web two"),
				writeCall("web/src/new.txt", "web new"),
			)
			after := map[string]string{
				"api/main.txt": "api two", "api/zoo.txt": "api one",
				"web/main.txt": "web two", "web/zoo.txt": "web one", "web/src/new.txt": "web new",
			}
			wantContents(t, "after the turn", roots, after)

			// Each step is done by a new manager, as after a restart.
			snap := beforeTurn(t, NewManager(opts), node)
			changes, err := NewManager(opts).PreviewRestore(ctx, roots, snap)
			want := []FileDiffEntry{
				{Path: "api/main.txt", Action: ActionRestore},
				{Path: "web/main.txt", Action: ActionRestore}, {Path: "web/src/new.txt", Action: ActionDelete},
			}
			if err != nil || changes.Partial || len(changes.Warnings) != 0 || !slices.Equal(changes.Files, want) {
				t.Errorf("preview: %+v, %v; want %+v", changes, err, want)
			}
			wantContents(t, "after the preview", roots, after)

			res, err := NewManager(opts).Restore(ctx, roots, snap)
			if err != nil || !slices.Equal(res.RestoredFiles, want) {
				t.Fatalf("restore: %+v, %v; want %+v", res, err, want)
			}
			wantContents(t, "after the restore", roots, before)

			undo, ok := NewManager(opts).LookupByID(res.UndoSnapshotID)
			if !ok || undo.Phase != "pre_rollback" {
				t.Fatalf("undo snapshot: %+v", undo)
			}
			if _, err := NewManager(opts).Restore(ctx, roots, undo); err != nil {
				t.Fatal(err)
			}
			wantContents(t, "after the undo", roots, after)
		})
	}
}

// A command can write anywhere, whichever folder it runs in.
func TestCommandLeavesEveryFileBackupPartial(t *testing.T) {
	ctx := context.Background()
	roots := makeRoots(t, gitKind, fileKind, fileKind)
	mgr := NewManager(ManagerOptions{Dir: t.TempDir(), SessionID: "s"})
	node := runTurn(t, mgr, roots,
		provider.ScriptedToolCall{Name: "run_command", Input: map[string]any{"command": "echo hi", "cwd": "api"}})

	snap := beforeTurn(t, mgr, node)
	if snap.Backend() != fileKind || snap.Partial() || len(snap.Warnings()) != 0 {
		t.Errorf("before the turn: %s, partial %t, %q", snap.Backend(), snap.Partial(), snap.Warnings())
	}
	changes, err := mgr.PreviewRestore(ctx, roots, snap)
	if err != nil || !changes.Partial {
		t.Errorf("preview: %+v, %v; want it partial", changes, err)
	}
	after := mgr.snapshots[len(mgr.snapshots)-1]
	if after.Phase != "after_turn" || after.Backend() != fileKind || !after.Partial() {
		t.Errorf("after the turn: %+v", after)
	}
	for what, warnings := range map[string][]string{"preview": changes.Warnings, "snapshot": after.Warnings()} {
		if len(warnings) != 2 || !strings.HasPrefix(warnings[0], "web: Non-Git workspace") || !strings.HasPrefix(warnings[1], "docs: Non-Git workspace") {
			t.Errorf("%s: %q; want one about web and one about docs", what, warnings)
		}
	}
}

func TestSnapshotNamesNoFolderWhenThereIsOne(t *testing.T) {
	ctx := context.Background()
	roots := makeRoots(t, fileKind)
	mgr := NewManager(ManagerOptions{Dir: t.TempDir(), SessionID: "s"})
	node := runTurn(t, mgr, roots, writeCall("main.txt", "two"),
		provider.ScriptedToolCall{Name: "run_command", Input: map[string]any{"command": "echo hi"}})
	changes, err := mgr.PreviewRestore(ctx, roots, beforeTurn(t, mgr, node))
	if err != nil || len(changes.Files) != 1 || changes.Files[0].Path != "main.txt" || len(changes.Warnings) != 1 || !strings.HasPrefix(changes.Warnings[0], "Non-Git workspace") {
		t.Errorf("%+v, %v", changes, err)
	}
}

// If the files of one folder can't be restored, no folder keeps any that were.
func TestFailedRestorePutsEveryFolderBack(t *testing.T) {
	ctx := context.Background()
	for name, kinds := range map[string][]types.SnapshotBackendKind{
		"one folder":            {fileKind},
		"files, then files":     {fileKind, fileKind},
		"git, then files":       {gitKind, fileKind},
		"files, git, and files": {fileKind, gitKind, fileKind},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			roots := makeRoots(t, kinds...)
			opts := ManagerOptions{Dir: t.TempDir(), SessionID: "s"}
			var calls []provider.ScriptedToolCall
			for _, r := range roots {
				calls = append(calls, writeCall(filepath.Join(r.Path, "main.txt"), "two"),
					writeCall(filepath.Join(r.Path, "sub", "new.txt"), "new"), writeCall(filepath.Join(r.Path, "zoo.txt"), r.Name+" three"))
			}
			// The last file of the last folder is the one whose old text is lost.
			last := roots[len(roots)-1]
			write(t, filepath.Join(last.Path, "zoo.txt"), "only here")
			node := runTurn(t, NewManager(opts), roots, calls...)
			after := contents(t, roots)
			mgr := NewManager(opts)
			lost := sha256.Sum256([]byte("only here"))
			files := mgr.resolveBackend(ctx, len(roots)-1, last.Path).(*fileBackupBackend)
			if err := os.Remove(files.blobPath(hex.EncodeToString(lost[:]))); err != nil {
				t.Fatal(err)
			}

			_, err := mgr.Restore(ctx, roots, beforeTurn(t, mgr, node))
			if err == nil || !strings.Contains(err.Error(), "zoo.txt") || !strings.Contains(err.Error(), "put back as they were") {
				t.Errorf("got %v; want an error that says which file failed and that nothing changed", err)
			}
			wantContents(t, "after the failure", roots, after)
		})
	}
}

// stubBackend stands for a folder where things go wrong.
type stubBackend struct {
	capture func() error
	restore func() error
}

func (stubBackend) Kind() types.SnapshotBackendKind { return fileKind }

func (b stubBackend) Capture(context.Context, *FolderState) (FolderState, error) {
	if b.capture == nil {
		return FolderState{}, nil
	}
	return FolderState{}, b.capture()
}

func (stubBackend) Diff(context.Context, FolderState) (Changes, error) { return Changes{}, nil }

func (b stubBackend) Restore(context.Context, FolderState, FolderState) (Changes, error) {
	return Changes{}, b.restore()
}

// Whoever asked for the rollback may be gone, which is no reason to leave the files half restored.
func TestFailedRestoreIsPutBackAfterItWasCancelled(t *testing.T) {
	for _, kind := range []types.SnapshotBackendKind{gitKind, fileKind} {
		t.Run(string(kind), func(t *testing.T) {
			roots := makeRoots(t, kind, fileKind)
			mgr := NewManager(ManagerOptions{Dir: t.TempDir(), SessionID: "s"})
			node := runTurn(t, mgr, roots, writeCall("api/main.txt", "api two"))
			after := contents(t, roots)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			mgr.backends[1] = stubBackend{restore: func() error {
				if ctx.Err() != nil {
					return nil
				}
				if got := contents(t, roots)["api/main.txt"]; got != "api one" {
					t.Errorf("api was not restored first: %q", got)
				}
				cancel()
				return ctx.Err()
			}}
			if _, err := mgr.Restore(ctx, roots, beforeTurn(t, mgr, node)); !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "put back as they were") {
				t.Errorf("got %v", err)
			}
			wantContents(t, "after the failure", roots, after)
		})
	}
}

func TestFailedRestoreNamesTheFoldersItCouldNotPutBack(t *testing.T) {
	ctx := context.Background()
	broken := errors.New("the disk is full")
	for _, tc := range []struct {
		name string
		fail []string // for each folder, how its first restore goes, then putting it back: x for a failure
		want string
	}{
		{"the one that failed", []string{"..", "xx", ".."}, "those in web could not be put back"},
		{"one that went well at first", []string{".x", "x.", ".."}, "those in api could not be put back"},
		{"both", []string{".x", "xx", ".."}, "those in api, web could not be put back"},
		{"the only one", []string{"xx"}, "they could not be put back"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kinds := slices.Repeat([]types.SnapshotBackendKind{fileKind}, len(tc.fail))
			roots := makeRoots(t, kinds...)
			opts := ManagerOptions{Dir: t.TempDir(), SessionID: "s"}
			mgr := NewManager(opts)
			snap, err := mgr.CaptureBeforeTurn(ctx, roots, "n")
			if err != nil {
				t.Fatal(err)
			}
			calls := make([]int, len(roots))
			for i := range roots {
				mgr.backends[i] = stubBackend{restore: func() error {
					reloaded := NewManager(opts)
					reloaded.ensureLoadedLocked()
					if n := len(reloaded.snapshots); reloaded.snapshots[n-1].Phase != "pre_rollback" {
						t.Error("files change before the undo snapshot is saved")
					}
					if calls[i]++; tc.fail[i][calls[i]-1] == 'x' {
						return broken
					}
					return nil
				}}
			}
			if _, err := mgr.Restore(ctx, roots, snap); !errors.Is(err, broken) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v; want %q", err, tc.want)
			}
		})
	}
}

func TestSnapshotFitsOnlyTheSameFolders(t *testing.T) {
	ctx := context.Background()
	roots := makeRoots(t, fileKind, fileKind)
	other := makeRoots(t, fileKind, fileKind)
	mgr := NewManager(ManagerOptions{Dir: t.TempDir(), SessionID: "s"})
	snap := beforeTurn(t, mgr, runTurn(t, mgr, roots, writeCall("api/main.txt", "api two"), writeCall("web/main.txt", "web two")))
	after, untouched := contents(t, roots), contents(t, other)

	refused := func(what string, roots []types.WorkspaceRoot, mgr *Manager, want string) {
		t.Helper()
		if changes, err := mgr.PreviewRestore(ctx, roots, snap); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: preview %+v, %v; want %q", what, changes, err, want)
		}
		if _, err := mgr.Restore(ctx, roots, snap); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: restore %v; want %q", what, err, want)
		}
	}
	refused("another second folder", []types.WorkspaceRoot{roots[0], other[1]}, mgr, roots[1].Path)
	refused("only the first folder", roots[:1], mgr, roots[1].Path)
	refused("one more folder in front", append([]types.WorkspaceRoot{other[0]}, roots...), mgr, roots[1].Path)
	refused("the other way round", []types.WorkspaceRoot{roots[1], roots[0]}, mgr, roots[0].Path)
	refused("no folder", nil, mgr, "not attached")

	requireGitBinary(t)
	runTestGit(t, roots[1].Path, "init")
	refused("the second is a git repository now", roots, NewManager(ManagerOptions{Dir: mgr.dir, SessionID: "s"}), "web: Snapshot backend mismatch")

	wantContents(t, "its folders", roots, after)
	wantContents(t, "other folders", other, untouched)
}

// A session may be given more folders after a snapshot. It still restores those it was taken in, and only those.
func TestSnapshotFromBeforeAFolderWasAdded(t *testing.T) {
	ctx := context.Background()
	for _, kinds := range [][]types.SnapshotBackendKind{{fileKind, fileKind}, {gitKind, gitKind}, {gitKind, fileKind}, {fileKind, gitKind}} {
		t.Run(string(kinds[0]+", then "+kinds[1]), func(t *testing.T) {
			t.Parallel()
			roots := makeRoots(t, kinds...)
			opts := ManagerOptions{Dir: t.TempDir(), SessionID: "s"}
			node := runTurn(t, NewManager(opts), roots[:1], writeCall("main.txt", "api two"))
			runTurn(t, NewManager(opts), roots, writeCall("api/new.txt", "api new"), writeCall("web/main.txt", "web two"))
			after := contents(t, roots)

			warned := func(what string, warnings []string) {
				t.Helper()
				if len(warnings) != 1 || !strings.HasSuffix(warnings[0], "stay as they are: web.") {
					t.Errorf("%s: warnings %q; want one about web", what, warnings)
				}
			}
			snap := beforeTurn(t, NewManager(opts), node)
			want := []FileDiffEntry{{Path: "api/main.txt", Action: ActionRestore}, {Path: "api/new.txt", Action: ActionDelete}}
			changes, err := NewManager(opts).PreviewRestore(ctx, roots, snap)
			if err != nil || !changes.Partial || !slices.Equal(changes.Files, want) {
				t.Errorf("preview: %+v, %v; want %+v", changes, err, want)
			}
			warned("preview", changes.Warnings)
			wantContents(t, "after the preview", roots, after)

			res, err := NewManager(opts).Restore(ctx, roots, snap)
			if err != nil || !slices.Equal(res.RestoredFiles, want) {
				t.Fatalf("restore: %+v, %v; want %+v", res, err, want)
			}
			warned("restore", res.Warnings)
			wantContents(t, "after the restore", roots, map[string]string{
				"api/main.txt": "api one", "api/zoo.txt": "api one", "web/main.txt": "web two", "web/zoo.txt": "web one",
			})

			undo, _ := NewManager(opts).LookupByID(res.UndoSnapshotID)
			if _, err := NewManager(opts).Restore(ctx, roots, undo); err != nil {
				t.Fatal(err)
			}
			wantContents(t, "after the undo", roots, after)
		})
	}
}

// The records of what the tools changed may be lost. A rollback must not take that for "nothing changed".
func TestFileBackupWithoutItsRecordsIsRefused(t *testing.T) {
	ctx := context.Background()
	roots := makeRoots(t, fileKind, fileKind)
	opts := ManagerOptions{Dir: t.TempDir(), SessionID: "s"}
	runTurn(t, NewManager(opts), roots, writeCall("api/main.txt", "api two"), writeCall("web/main.txt", "web two"))
	snap, err := NewManager(opts).CaptureBeforeTurn(ctx, roots, "n2")
	if err != nil {
		t.Fatal(err)
	}
	runTurn(t, NewManager(opts), roots, writeCall("api/main.txt", "api three"), writeCall("web/main.txt", "web three"))
	after := contents(t, roots)
	records, err := filepath.Glob(filepath.Join(opts.Dir, "s", "1", "file", "ops.json"))
	if err != nil || len(records) != 1 {
		t.Fatalf("%q, %v", records, err)
	}
	write(t, records[0], "not json")

	if changes, err := NewManager(opts).PreviewRestore(ctx, roots, snap); err == nil || !strings.Contains(err.Error(), "web: ") {
		t.Errorf("preview: %+v, %v", changes, err)
	}
	if _, err := NewManager(opts).Restore(ctx, roots, snap); err == nil {
		t.Error("restored without the records")
	}
	wantContents(t, "after the refusal", roots, after)
}

// Files are only rolled back in all folders together, so a snapshot of some is none.
func TestSnapshotIsOfEveryFolderOrNone(t *testing.T) {
	ctx := context.Background()
	roots := makeRoots(t, fileKind, fileKind)
	mgr := NewManager(ManagerOptions{Dir: t.TempDir(), SessionID: "s"})
	broken := errors.New("unreadable")
	mgr.backends[1] = stubBackend{capture: func() error { return broken }}
	if snap, err := mgr.CaptureBeforeTurn(ctx, roots, "n"); !errors.Is(err, broken) || !strings.Contains(err.Error(), "web: ") {
		t.Errorf("got %+v, %v", snap, err)
	}
	if snap, ok := mgr.LookupForRollback([]string{"n"}, "n", types.RollbackBefore); ok {
		t.Errorf("found %+v", snap)
	}
}

// A file that is too large to save can be replaced by a restore, but not brought back.
func TestRestoreSaysWhatItCouldNotSave(t *testing.T) {
	ctx := context.Background()
	roots := makeRoots(t, fileKind, fileKind)
	mgr := NewManager(ManagerOptions{Dir: t.TempDir(), SessionID: "s", MaxFileBytes: 64})
	snap := beforeTurn(t, mgr, runTurn(t, mgr, roots, writeCall("api/main.txt", "api two")))
	large := strings.Repeat("x", 65)

	write(t, filepath.Join(roots[0].Path, "main.txt"), large)
	res, err := mgr.Restore(ctx, roots, snap)
	if err != nil || len(res.Warnings) != 1 || !strings.HasPrefix(res.Warnings[0], "api: Skipped large file") {
		t.Errorf("got %+v, %v; want a warning about the large file", res, err)
	}

	write(t, filepath.Join(roots[0].Path, "main.txt"), large)
	mgr.backends[1] = stubBackend{restore: func() error { return errors.New("no luck") }}
	if _, err := mgr.Restore(ctx, roots, snap); err == nil || !strings.Contains(err.Error(), "those in api, web could not be put back") {
		t.Errorf("got %v; the large file in api is lost", err)
	}
}

// git leaves large new files alone, which doesn't make a restore of git folders partial. Nor does it with others beside
// them.
func TestLargeFileInAGitFolderIsNotPartial(t *testing.T) {
	ctx := context.Background()
	roots := makeRoots(t, gitKind, fileKind)
	write(t, filepath.Join(roots[0].Path, "large.txt"), strings.Repeat("x", 65))
	mgr := NewManager(ManagerOptions{Dir: t.TempDir(), SessionID: "s", MaxFileBytes: 64})
	snap, err := mgr.CaptureBeforeTurn(ctx, roots, "n")
	if err != nil {
		t.Fatal(err)
	}
	changes, err := mgr.PreviewRestore(ctx, roots, snap)
	if err != nil || changes.Partial || len(changes.Warnings) != 1 || !strings.HasPrefix(changes.Warnings[0], "api: Skipped large untracked file") {
		t.Errorf("got %+v, %v; want one warning about api, and all of it", changes, err)
	}
}

func TestSnapshotWithoutFoldersIsRefused(t *testing.T) {
	roots := makeRoots(t, fileKind)
	mgr := NewManager(ManagerOptions{Dir: t.TempDir(), SessionID: "s"})
	if _, err := mgr.PreviewRestore(context.Background(), roots, SnapshotMeta{ID: "damaged"}); err == nil {
		t.Error("previewed a snapshot of nothing")
	}
}

// A file the tools reached through a link was never saved, which is not the same as being new.
func TestRollbackKeepsLinksTheToolsWroteThrough(t *testing.T) {
	ctx := context.Background()
	roots := makeRoots(t, fileKind)
	link := filepath.Join(roots[0].Path, "link.txt")
	if err := os.Symlink(filepath.Join(roots[0].Path, "zoo.txt"), link); err != nil {
		t.Skip("no right to make links here")
	}
	mgr := NewManager(ManagerOptions{Dir: t.TempDir(), SessionID: "s"})
	snap := beforeTurn(t, mgr, runTurn(t, mgr, roots, writeCall("link.txt", "two")))
	res, err := mgr.Restore(ctx, roots, snap)
	if err != nil || len(res.RestoredFiles) != 0 || len(res.Warnings) == 0 {
		t.Errorf("got %+v, %v; want a warning and no changes", res, err)
	}
	if _, err := os.Lstat(link); err != nil {
		t.Errorf("the link is gone: %v", err)
	}
}

// Snapshots saved before a session could have several folders don't say which one they are of.
func TestSnapshotsOfAnOlderVersionAreIgnored(t *testing.T) {
	ctx := context.Background()
	roots := makeRoots(t, fileKind)
	opts := ManagerOptions{Dir: t.TempDir(), SessionID: "s"}
	manifest := filepath.Join(opts.Dir, "s", "manifest.json")
	write(t, manifest, `{"v":1,"snapshots":[{"id":"old","nodeId":"n","phase":"before_turn","at":1,"cwd":"/w","backend":"file"}]}`)

	if snap, ok := NewManager(opts).LookupForRollback([]string{"n"}, "n", types.RollbackBefore); ok {
		t.Errorf("found %+v", snap)
	}
	if _, err := NewManager(opts).CaptureBeforeTurn(ctx, roots, "n2"); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(manifest); err != nil || !strings.Contains(string(raw), `"v": 2`) || strings.Contains(string(raw), `"old"`) {
		t.Errorf("saved %s, %v", raw, err)
	}
	beforeTurn(t, NewManager(opts), "n2")
}

// Without a snapshot from before the turn there is no telling which commands were part of it, so all are reported.
func TestCommandsAreReportedWithoutAnEarlierSnapshot(t *testing.T) {
	ctx := context.Background()
	roots := makeRoots(t, fileKind, fileKind)
	mgr := NewManager(ManagerOptions{Dir: t.TempDir(), SessionID: "s"})
	if err := mgr.MarkExecUntracked(ctx, roots, "echo hi"); err != nil {
		t.Fatal(err)
	}
	snap, err := mgr.CaptureAfterTurn(ctx, roots, "n")
	if err != nil || !snap.Partial() || len(snap.Warnings()) != 2 {
		t.Errorf("got %+v, %v; want a warning for each folder", snap, err)
	}
}

// The folder may have become a repository after its backup began. Rolling back git's own files would break it.
func TestFileBackupLeavesGitDataAlone(t *testing.T) {
	ctx := context.Background()
	roots := makeRoots(t, fileKind, fileKind)
	mgr := NewManager(ManagerOptions{Dir: t.TempDir(), SessionID: "s"})
	snap := beforeTurn(t, mgr, runTurn(t, mgr, roots, writeCall("web/.git/config", "new"), writeCall("web/.gitignore", "new")))
	changes, err := mgr.PreviewRestore(ctx, roots, snap)
	if want := []FileDiffEntry{{Path: "web/.gitignore", Action: ActionDelete}}; err != nil || !slices.Equal(changes.Files, want) {
		t.Errorf("got %+v, %v; want %+v", changes, err, want)
	}
}
