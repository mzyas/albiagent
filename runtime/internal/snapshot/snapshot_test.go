package snapshot

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/provider"
	"github.com/mzyas/albiagent/runtime/internal/tools"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	// A commit starts `git maintenance` in the background, which goes on writing to .git/objects (its lock, at
	// least) after the commit has returned. The tests compare that folder, so nothing else may touch it.
	full := append([]string{"-C", dir, "-c", "maintenance.auto=false"}, args...)
	cmd := exec.CommandContext(context.Background(), "git", full...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func requireGitBinary(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not found")
	}
}

func snapshotDirEntries(t *testing.T, root string) []string {
	t.Helper()
	var list []string
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		list = append(list, filepath.ToSlash(rel))
		return nil
	})
	slices.Sort(list)
	return list
}

func TestGitShadowBackendCaptureDiffRestoreAndZeroGitPollution(t *testing.T) {
	requireGitBinary(t)
	ctx := context.Background()

	repoDir := t.TempDir()
	snapRoot := filepath.Join(t.TempDir(), "snapshots")
	runTestGit(t, repoDir, "init")
	runTestGit(t, repoDir, "config", "user.name", "Albiagent Test")
	runTestGit(t, repoDir, "config", "user.email", "test@example.com")

	if err := os.WriteFile(filepath.Join(repoDir, ".gitignore"), []byte("ignored/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "tracked.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "to_delete.txt"), []byte("keep me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, repoDir, "add", ".")
	runTestGit(t, repoDir, "commit", "-m", "initial")

	if err := os.MkdirAll(filepath.Join(repoDir, "ignored"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "ignored", "keep.txt"), []byte("ignore-data\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	idxBefore, _ := os.ReadFile(filepath.Join(repoDir, ".git", "index"))
	objsBefore := snapshotDirEntries(t, filepath.Join(repoDir, ".git", "objects"))

	mgr := NewManager(ManagerOptions{Dir: snapRoot, SessionID: "s1"})
	snap0, err := mgr.CaptureBeforeTurn(ctx, types.SingleRoot(repoDir), "u1")
	if err != nil {
		t.Fatal(err)
	}
	if snap0.Backend() != types.SnapshotBackendGit || snap0.Folders[0].TreeHash == "" {
		t.Fatalf("unexpected git shadow meta: %+v", snap0)
	}

	// Simulate edits, deletion, new nested file, and external command output.
	if err := os.WriteFile(filepath.Join(repoDir, "tracked.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(repoDir, "to_delete.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repoDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "sub", "added.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "cmd_created.txt"), []byte("from run_command\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	idxAfter, _ := os.ReadFile(filepath.Join(repoDir, ".git", "index"))
	objsAfter := snapshotDirEntries(t, filepath.Join(repoDir, ".git", "objects"))
	if !slices.Equal(idxBefore, idxAfter) {
		t.Fatal("shadow capture mutated user's .git/index")
	}
	if !slices.Equal(objsBefore, objsAfter) {
		t.Fatalf("shadow capture wrote objects into user's .git/objects: before=%v after=%v", objsBefore, objsAfter)
	}

	changes, err := mgr.PreviewRestore(ctx, types.SingleRoot(repoDir), snap0)
	if err != nil {
		t.Fatal(err)
	}
	gotActions := make(map[string]FileChangeAction, len(changes.Files))
	for _, d := range changes.Files {
		gotActions[d.Path] = d.Action
	}
	if gotActions["tracked.txt"] != ActionRestore ||
		gotActions["to_delete.txt"] != ActionRecreate ||
		gotActions["sub/added.txt"] != ActionDelete ||
		gotActions["cmd_created.txt"] != ActionDelete {
		t.Fatalf("unexpected rollback diff preview: %+v", changes.Files)
	}

	res, err := mgr.Restore(ctx, types.SingleRoot(repoDir), snap0)
	if err != nil {
		t.Fatal(err)
	}
	if res.UndoSnapshotID == "" {
		t.Fatal("expected pre_rollback UndoSnapshotID")
	}

	if got, _ := os.ReadFile(filepath.Join(repoDir, "tracked.txt")); string(got) != "v1\n" {
		t.Fatalf("expected tracked.txt restored to v1, got %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(repoDir, "to_delete.txt")); string(got) != "keep me\n" {
		t.Fatalf("expected to_delete.txt recreated, got %q", got)
	}
	if _, err := os.Stat(filepath.Join(repoDir, "sub")); !os.IsNotExist(err) {
		t.Fatalf("expected sub/ empty dir pruned after deleting sub/added.txt")
	}
	if _, err := os.Stat(filepath.Join(repoDir, "cmd_created.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected cmd_created.txt removed")
	}
	if got, _ := os.ReadFile(filepath.Join(repoDir, "ignored", "keep.txt")); string(got) != "ignore-data\n" {
		t.Fatalf("expected gitignored file untouched, got %q", got)
	}

	// Undo the rollback itself using pre_rollback snapshot.
	undoSnap, ok := mgr.LookupByID(res.UndoSnapshotID)
	if !ok {
		t.Fatalf("missing undo snapshot %q", res.UndoSnapshotID)
	}
	if _, err := mgr.Restore(ctx, types.SingleRoot(repoDir), undoSnap); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(repoDir, "tracked.txt")); string(got) != "v2\n" {
		t.Fatalf("expected undo-rollback to restore v2, got %q", got)
	}
	if _, err := os.Stat(filepath.Join(repoDir, "cmd_created.txt")); err != nil {
		t.Fatalf("expected undo-rollback to bring back cmd_created.txt: %v", err)
	}
}

func TestGitShadowSubdirIsolationAndLargeFileWarning(t *testing.T) {
	requireGitBinary(t)
	ctx := context.Background()

	repoDir := t.TempDir()
	workDir := filepath.Join(repoDir, "work")
	siblingDir := filepath.Join(repoDir, "sibling")
	_ = os.MkdirAll(workDir, 0o755)
	_ = os.MkdirAll(siblingDir, 0o755)

	runTestGit(t, repoDir, "init")
	runTestGit(t, repoDir, "config", "user.name", "Test")
	runTestGit(t, repoDir, "config", "user.email", "test@example.com")
	_ = os.WriteFile(filepath.Join(workDir, "app.txt"), []byte("app-v1\n"), 0o644)
	_ = os.WriteFile(filepath.Join(siblingDir, "other.txt"), []byte("sibling-v1\n"), 0o644)
	runTestGit(t, repoDir, "add", ".")
	runTestGit(t, repoDir, "commit", "-m", "init")

	mgr := NewManager(ManagerOptions{
		Dir:          filepath.Join(t.TempDir(), "snaps"),
		SessionID:    "sub1",
		MaxFileBytes: 64,
	})

	// Create a huge untracked file exceeding 64 bytes -> skipped with warning.
	_ = os.WriteFile(filepath.Join(workDir, "huge.bin"), []byte(strings.Repeat("x", 128)), 0o644)
	snap0, err := mgr.CaptureBeforeTurn(ctx, types.SingleRoot(workDir), "u1")
	if err != nil {
		t.Fatal(err)
	}
	if len(snap0.Warnings()) == 0 || !strings.Contains(snap0.Warnings()[0], "huge.bin") {
		t.Fatalf("expected large untracked file warning, got %+v", snap0.Warnings())
	}

	_ = os.WriteFile(filepath.Join(workDir, "app.txt"), []byte("app-v2\n"), 0o644)
	_ = os.WriteFile(filepath.Join(siblingDir, "other.txt"), []byte("sibling-modified-externally\n"), 0o644)

	if _, err := mgr.Restore(ctx, types.SingleRoot(workDir), snap0); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(workDir, "app.txt")); string(got) != "app-v1\n" {
		t.Fatalf("expected work/app.txt restored, got %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(siblingDir, "other.txt")); string(got) != "sibling-modified-externally\n" {
		t.Fatalf("subdir restore must never touch sibling dir, got %q", got)
	}
}

func TestFileBackupBackendAndSnapshotPluginNonGit(t *testing.T) {
	ctx := context.Background()
	wsDir := t.TempDir()
	snapDir := filepath.Join(t.TempDir(), "snaps")
	_ = os.WriteFile(filepath.Join(wsDir, "existing.txt"), []byte("original line\n"), 0o644)

	mgr := NewManager(ManagerOptions{Dir: snapDir, SessionID: "nongit-1"})
	sp := provider.NewScriptedProvider([]provider.ScriptStep{
		{ToolCalls: []provider.ScriptedToolCall{
			{ID: "w1", Name: "write_file", Input: map[string]any{"path": "notes.md", "contents": "# Note\n"}},
			{ID: "e1", Name: "edit_file", Input: map[string]any{"path": "existing.txt", "old_string": "original", "new_string": "updated"}},
		}},
		{Text: "Turn 1 done."},
		{ToolCalls: []provider.ScriptedToolCall{
			{ID: "cmd1", Name: "run_command", Input: map[string]any{"command": "echo hello"}},
		}},
		{Text: "Turn 2 done."},
	})

	sess, err := core.NewSession(core.SessionOptions{
		SessionID:   "nongit-1",
		Providers:   provider.NewRegistry().Register("scripted", func() types.Provider { return sp }),
		Provider:    "scripted",
		Roots:       types.SingleRoot(wsDir),
		Packs:       []*core.CapabilityPack{tools.CreateCodingPack(tools.CodingOptions{Roots: types.SingleRoot(wsDir)})},
		Plugins:     []core.Plugin{NewPlugin(mgr)},
		AutoApprove: []core.Risk{core.RiskRead, core.RiskWrite, core.RiskExec},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Dispose(ctx) }()

	if err := sess.Send(ctx, "edit workspace"); err != nil {
		t.Fatal(err)
	}
	if err := sess.Send(ctx, "run command"); err != nil {
		t.Fatal(err)
	}

	cps := sess.Checkpoints()
	u1ID := cps[0].ID
	var u2ID, a2ID string
	for _, c := range cps {
		if c.Preview == "run command" {
			u2ID = c.ID
		}
		if c.Preview == "Turn 2 done." {
			a2ID = c.ID
		}
	}

	byNode := mgr.SnapshotsByNode()
	if s2, ok := byNode[a2ID]; !ok || s2.Backend() != types.SnapshotBackendFile || !s2.Partial() {
		t.Fatalf("expected partial FileBackup snapshot on Turn 2 (%s), got %+v", a2ID, s2)
	}

	branchIDs := make([]string, 0, len(cps))
	for _, c := range cps {
		branchIDs = append(branchIDs, c.ID)
	}
	snapBeforeU1, ok := mgr.LookupForRollback(branchIDs, u1ID, types.RollbackBefore)
	if !ok {
		t.Fatalf("missing before_turn snapshot for %s (u2=%s)", u1ID, u2ID)
	}
	changes, err := mgr.PreviewRestore(ctx, types.SingleRoot(wsDir), snapBeforeU1)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes.Files) != 2 || len(changes.Warnings) == 0 {
		t.Fatalf("expected 2 file changes + run_command warning, got %+v", changes)
	}

	res, err := mgr.Restore(ctx, types.SingleRoot(wsDir), snapBeforeU1)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(wsDir, "existing.txt")); string(got) != "original line\n" {
		t.Fatalf("expected existing.txt reverted, got %q", got)
	}
	if _, err := os.Stat(filepath.Join(wsDir, "notes.md")); !os.IsNotExist(err) {
		t.Fatalf("expected notes.md removed on rollback")
	}

	// Undo rollback restores notes.md and updated existing.txt cleanly.
	undoSnap, ok := mgr.LookupByID(res.UndoSnapshotID)
	if !ok {
		t.Fatalf("missing undo snapshot")
	}
	if _, err := mgr.Restore(ctx, types.SingleRoot(wsDir), undoSnap); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(wsDir, "existing.txt")); string(got) != "updated line\n" {
		t.Fatalf("expected undo-rollback to restore updated existing.txt, got %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(wsDir, "notes.md")); string(got) != "# Note\n" {
		t.Fatalf("expected undo-rollback to recreate notes.md, got %q", got)
	}
}

func TestFileBackupMarkExecUntrackedRuneSafe(t *testing.T) {
	ctx := context.Background()
	wsDir := t.TempDir()
	mgr := NewManager(ManagerOptions{Dir: filepath.Join(t.TempDir(), "snaps"), SessionID: "utf8-1"})

	snap, err := mgr.CaptureBeforeTurn(ctx, types.SingleRoot(wsDir), "u1")
	if err != nil {
		t.Fatal(err)
	}
	cjkCmd := strings.Repeat("中文命令", 20)
	if err := mgr.MarkExecUntracked(ctx, types.SingleRoot(wsDir), cjkCmd); err != nil {
		t.Fatal(err)
	}
	changes, err := mgr.PreviewRestore(ctx, types.SingleRoot(wsDir), snap)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes.Warnings) == 0 {
		t.Fatal("expected run_command warning")
	}
	for _, w := range changes.Warnings {
		if !utf8.ValidString(w) {
			t.Fatalf("warning contains invalid UTF-8: %q", w)
		}
		if !strings.Contains(w, "…") {
			t.Fatalf("expected truncated ellipsis in warning, got %q", w)
		}
	}
}

// A session's folder can change between runs (it moved, say). A snapshot holds the files of the folder it was taken
// in, so restoring it anywhere else would overwrite and delete files that have nothing to do with it.
func TestSnapshotIsNotRestoredIntoAnotherFolder(t *testing.T) {
	requireGitBinary(t)
	ctx := context.Background()
	for _, kind := range []types.SnapshotBackendKind{types.SnapshotBackendGit, types.SnapshotBackendFile} {
		t.Run(string(kind), func(t *testing.T) {
			api, web := t.TempDir(), t.TempDir()
			for dir, text := range map[string]string{api: "api", web: "web"} {
				if kind == types.SnapshotBackendGit {
					runTestGit(t, dir, "init")
				}
				if err := os.WriteFile(filepath.Join(dir, "main.txt"), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(web, "only-web.txt"), []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}

			mgr := NewManager(ManagerOptions{Dir: t.TempDir(), SessionID: "s1"})
			snap, err := mgr.CaptureBeforeTurn(ctx, types.SingleRoot(api), "n1")
			if err != nil || snap.Backend() != kind {
				t.Fatalf("capture: backend %q, %v", snap.Backend(), err)
			}

			if changes, err := mgr.PreviewRestore(ctx, types.SingleRoot(web), snap); err == nil || !strings.Contains(err.Error(), "another folder") {
				t.Errorf("PreviewRestore: %+v, %v; want it refused", changes, err)
			}
			if res, err := mgr.Restore(ctx, types.SingleRoot(web), snap); err == nil || !strings.Contains(err.Error(), "another folder") {
				t.Errorf("Restore: %+v, %v; want it refused", res, err)
			}
			for name, want := range map[string]string{"main.txt": "web", "only-web.txt": "keep"} {
				if got, err := os.ReadFile(filepath.Join(web, name)); err != nil || string(got) != want {
					t.Errorf("%s is %q (%v), want %q", name, got, err, want)
				}
			}

			if _, err := mgr.Restore(ctx, types.SingleRoot(api), snap); err != nil {
				t.Errorf("Restore in its own folder: %v", err)
			}
		})
	}
}
