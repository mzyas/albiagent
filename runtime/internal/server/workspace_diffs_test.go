package server

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeIn(t *testing.T, dir, name, text string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// sameAsDiff checks that Changes lists the files in want, and that Diffs has what Diff says about each.
func sameAsDiff(t *testing.T, ws *Workspace, want ...string) {
	t.Helper()
	changes, err := ws.Changes(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var files []ChangedFile
	for _, folder := range changes.Folders {
		files = append(files, folder.Files...)
	}
	diffs := ws.Diffs(t.Context(), files)
	if got := slices.Sorted(maps.Keys(diffs)); !slices.Equal(got, want) {
		t.Errorf("diffs of %q, want %q", got, want)
	}
	for _, file := range files {
		got := diffs[file.Path]
		one, err := ws.Diff(t.Context(), file.Path, file.From)
		if err != nil {
			t.Fatal(err)
		}
		if got != one || got.Diff == "" {
			t.Errorf("%s: Diffs has\n%+v\nDiff has\n%+v", file.Path, got, one)
		}
	}
}

func TestDiffsAreThoseOfEachFile(t *testing.T) {
	requireGit(t)
	dir := initTestRepo(t)
	for _, name := range []string{"with space.txt", "\u6587\u4ef6.txt", "pkg/in.txt", "pkg/deep/er.txt", "both.txt", "bin.dat"} {
		writeIn(t, dir, name, "x\n")
	}
	runTestGit(t, dir, "add", ".")
	runTestGit(t, dir, "commit", "-q", "-m", "more")

	// One of the lines looks like the start of another file's diff.
	writeIn(t, dir, "a.txt", "one\ndiff --git a/both.txt b/both.txt\nthree")
	for _, name := range []string{"with space.txt", "\u6587\u4ef6.txt", "pkg/in.txt", "pkg/deep/er.txt", "both.txt"} {
		writeIn(t, dir, name, "y\n")
	}
	writeIn(t, dir, "bin.dat", "x\x00y")
	writeIn(t, dir, "added.txt", "new\n")
	runTestGit(t, dir, "add", "both.txt", "added.txt")
	writeIn(t, dir, "both.txt", "y\nz\n")
	writeIn(t, dir, "untracked.txt", "nobody knows it\n")
	if err := os.Remove(filepath.Join(dir, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, dir, "mv", "old-name.txt", "new-name.txt")

	all := []string{"a.txt", "added.txt", "bin.dat", "both.txt", "gone.txt", "new-name.txt", "pkg/deep/er.txt", "pkg/in.txt", "untracked.txt", "with space.txt", "\u6587\u4ef6.txt"}
	sameAsDiff(t, workspaceIn(dir), all...)
	sameAsDiff(t, workspaceIn(filepath.Join(dir, "pkg")), "deep/er.txt", "in.txt")

	// The user's own settings change how a diff names its files.
	runTestGit(t, dir, "config", "diff.noprefix", "true")
	sameAsDiff(t, workspaceIn(dir), all...)
}

func TestDiffsStartsGitOnceForAllTrackedFiles(t *testing.T) {
	requireGit(t)
	dir := initTestRepo(t)
	runTestGit(t, dir, "config", "diff.noprefix", "true")
	runTestGit(t, dir, "mv", "old-name.txt", "with space.txt")
	writeIn(t, dir, "a.txt", "changed\n")
	writeIn(t, dir, "gone.txt", "changed\n")
	trace := filepath.Join(t.TempDir(), "trace")
	t.Setenv("GIT_TRACE", trace)
	diffs := workspaceIn(dir).Diffs(t.Context(), []ChangedFile{{Path: "a.txt"}, {Path: "gone.txt"}, {Path: "with space.txt", From: "old-name.txt"}})
	if len(diffs) != 3 {
		t.Errorf("%+v", diffs)
	}
	log, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(log), "built-in: git "); n != 2 { // one looks up the repository
		t.Errorf("%d git processes, want 2:\n%s", n, log)
	}
}

func TestDiffsOfSeveralFolders(t *testing.T) {
	requireGit(t)
	parent := isolatedGitTempDir(t)
	var dirs []string
	for _, name := range []string{"one", "two"} {
		dir := filepath.Join(parent, name)
		writeIn(t, dir, "same.txt", "x\n")
		runTestGit(t, dir, "init", "-q")
		runTestGit(t, dir, "add", ".")
		runTestGit(t, dir, "commit", "-q", "-m", "first")
		writeIn(t, dir, "same.txt", name+"\n")
		dirs = append(dirs, dir)
	}
	roots, err := CheckWorkspaces(append(dirs, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	sameAsDiff(t, new(Workspaces).Of(roots), "one/same.txt", "two/same.txt")
}

func TestDiffsBeforeTheFirstCommit(t *testing.T) {
	requireGit(t)
	dir := isolatedGitTempDir(t)
	runTestGit(t, dir, "init", "-q")
	writeIn(t, dir, "staged.txt", "hello\n")
	runTestGit(t, dir, "add", ".")
	writeIn(t, dir, "untracked.txt", "world\n")
	sameAsDiff(t, workspaceIn(dir), "staged.txt", "untracked.txt")
}

func TestDiffsDuringAMerge(t *testing.T) {
	requireGit(t)
	dir := initTestRepo(t)
	runTestGit(t, dir, "checkout", "-q", "-b", "side")
	writeIn(t, dir, "old-name.txt", "theirs\n")
	runTestGit(t, dir, "commit", "-q", "-am", "side")
	runTestGit(t, dir, "checkout", "-q", "-")
	writeIn(t, dir, "old-name.txt", "ours\n")
	runTestGit(t, dir, "commit", "-q", "-am", "main")
	if testGitCommand(dir, "merge", "side").Run() == nil {
		t.Fatal("no conflict")
	}
	writeIn(t, dir, "a.txt", "before the conflict\n")

	diffs := workspaceIn(dir).Diffs(t.Context(), []ChangedFile{{Path: "a.txt"}, {Path: "old-name.txt"}})
	if text := diffs["a.txt"].Diff; !strings.HasSuffix(text, "+before the conflict\n") {
		t.Errorf("a.txt: %q", text)
	}
	if text := diffs["old-name.txt"].Diff; !strings.Contains(text, "+<<<<<<<") || strings.Contains(text, "Unmerged") {
		t.Errorf("old-name.txt: %q", text)
	}
}

func TestSplitDiff(t *testing.T) {
	one, two := "diff --git a/x b/x\n+diff --git a/y b/y\n", "diff --git a/y b/y\n-gone\n"
	if got := splitDiff(one+two, false); len(got) != 2 || got[0] != one || got[1] != two {
		t.Errorf("%q", got)
	}
	if got := splitDiff(one+two[:len(two)-3], true); len(got) != 1 || got[0] != one {
		t.Errorf("cut off: %q", got)
	}
}
