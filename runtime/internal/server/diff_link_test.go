package server

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// linkDir makes link lead to the directory target: a junction on Windows, which needs no privilege
// and which git reads right through, an ordinary symlink elsewhere.
func linkDir(t *testing.T, target, link string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		cmd := exec.Command("cmd", "/c", "mklink", "/J", link, target)
		hideCmdWindow(cmd)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("mklink /J: %v\n%s", err, out)
		}
		return
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func TestDiffAndPreviewDoNotReadThroughADirectoryLinkThatLeadsOut(t *testing.T) {
	dir := initTestRepo(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("TOPSECRET\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	linkDir(t, outside, filepath.Join(dir, "out"))
	workspace := workspaceIn(dir)
	ctx := context.Background()

	refused := func(what, shown string, err error) {
		t.Helper()
		var we *WorkspaceError
		if !errors.As(err, &we) || we.Code != WorkspaceErrInvalid || strings.Contains(shown, "TOPSECRET") {
			t.Errorf("%s: want it refused as outside the workspace, got %q, %v", what, shown, err)
		}
	}
	diff, err := workspace.Diff(ctx, "out/secret.txt", "")
	refused("diff", diff.Diff, err)
	diff, err = workspace.Diff(ctx, "a.txt", "out/secret.txt")
	refused("diff from", diff.Diff, err)
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	diffs := workspace.Diffs(ctx, []ChangedFile{{Path: "out/secret.txt"}, {Path: "a.txt", From: "out/secret.txt"}, {Path: "../a.txt"}, {Path: "gone.txt"}})
	if len(diffs) != 0 {
		t.Errorf("diffs of files outside: %+v", diffs)
	}
	preview, err := workspace.Preview(ctx, "out/secret.txt")
	refused("preview", preview.Content, err)
}
