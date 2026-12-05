package tools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// linkDir makes link lead to the directory target. On Windows it makes a junction, which needs no
// privilege and which filepath.EvalSymlinks does not follow.
func linkDir(t *testing.T, target, link string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Fatalf("mklink /J: %v\n%s", err, out)
		}
		return
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// linkFile makes link lead to target, or skips the test where file links need a privilege.
func linkFile(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks are not available here: %v", err)
	}
}

const outsideSecret = "TOPSECRET needle\n"

// linkedWorkspace returns a workspace and a directory next to it that holds a file no tool may touch.
func linkedWorkspace(t *testing.T) (cwd, outside string) {
	t.Helper()
	cwd = makeTempWorkspace(t, map[string]string{"src/a.txt": "inside needle\n"})
	outside = makeTempWorkspace(t, map[string]string{"secret.txt": outsideSecret})
	return cwd, outside
}

// refused runs a coding tool that must fail without showing anything from outside the workspace.
func refused(t *testing.T, cwd, name string, input map[string]any) {
	t.Helper()
	out, err := callCodingTool(t, context.Background(), CreateCodingTools(CodingOptions{}), name, input, cwd)
	if err == nil || !strings.Contains(err.Error(), "escapes the workspace") {
		t.Errorf("%s %v: want a workspace escape error, got output %q, err %v", name, input, out.Text, err)
	}
}

func untouched(t *testing.T, outside string) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(outside, "secret.txt"))
	if err != nil || string(got) != outsideSecret {
		t.Errorf("the outside file changed: %q, %v", got, err)
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 1 {
		t.Errorf("something was created outside the workspace: %v, %v", entries, err)
	}
}

func TestToolsDoNotFollowADirectoryLinkOutOfTheWorkspace(t *testing.T) {
	cwd, outside := linkedWorkspace(t)
	linkDir(t, outside, filepath.Join(cwd, "out"))

	refused(t, cwd, "read_file", map[string]any{"path": "out/secret.txt"})
	refused(t, cwd, "list_dir", map[string]any{"path": "out"})
	refused(t, cwd, "grep", map[string]any{"pattern": "needle", "path": "out"})
	refused(t, cwd, "grep", map[string]any{"pattern": "needle", "path": "out/secret.txt"})
	refused(t, cwd, "write_file", map[string]any{"path": "out/new.txt", "contents": "x"})
	refused(t, cwd, "write_file", map[string]any{"path": "out/deeper/new.txt", "contents": "x"})
	refused(t, cwd, "edit_file", map[string]any{"path": "out/secret.txt", "old_string": "TOPSECRET", "new_string": "x"})
	untouched(t, outside)
}

func TestToolsDoNotFollowAFileLinkOutOfTheWorkspace(t *testing.T) {
	cwd, outside := linkedWorkspace(t)
	linkFile(t, filepath.Join(outside, "secret.txt"), filepath.Join(cwd, "key.txt"))
	relative, err := filepath.Rel(cwd, filepath.Join(outside, "secret.txt"))
	if err != nil {
		t.Fatal(err)
	}
	linkFile(t, relative, filepath.Join(cwd, "relative.txt"))
	// A link to a file that does not exist yet: writing through it would create the file outside.
	linkFile(t, filepath.Join(outside, "not-yet.txt"), filepath.Join(cwd, "dangling.txt"))

	for _, name := range []string{"key.txt", "relative.txt", "dangling.txt"} {
		refused(t, cwd, "read_file", map[string]any{"path": name})
		refused(t, cwd, "write_file", map[string]any{"path": name, "contents": "x"})
	}
	refused(t, cwd, "grep", map[string]any{"pattern": "needle", "path": "key.txt"})
	refused(t, cwd, "edit_file", map[string]any{"path": "key.txt", "old_string": "TOPSECRET", "new_string": "x"})
	untouched(t, outside)
}

func TestToolsFollowLinksThatStayInsideTheWorkspace(t *testing.T) {
	ctx := context.Background()
	tools := CreateCodingTools(CodingOptions{})
	cwd, _ := linkedWorkspace(t)
	linkDir(t, filepath.Join(cwd, "src"), filepath.Join(cwd, "alias"))
	// The workspace itself may be reached through a link, as /tmp is on macOS.
	viaLink := filepath.Join(makeTempWorkspace(t, nil), "ws")
	linkDir(t, cwd, viaLink)

	for _, root := range []string{cwd, viaLink} {
		out, err := callCodingTool(t, ctx, tools, "read_file", map[string]any{"path": "alias/a.txt"}, root)
		if err != nil || out.Text != "inside needle\n" {
			t.Fatalf("read_file through an inner link in %s: %q, %v", root, out.Text, err)
		}
		out, err = callCodingTool(t, ctx, tools, "grep", map[string]any{"pattern": "inside"}, root)
		if err != nil || !strings.Contains(out.Text, "src/a.txt:1: inside needle") {
			t.Fatalf("grep in %s: %q, %v", root, out.Text, err)
		}
		if _, err := callCodingTool(t, ctx, tools, "write_file", map[string]any{"path": "alias/new/b.txt", "contents": "b"}, root); err != nil {
			t.Fatalf("write_file through an inner link in %s: %v", root, err)
		}
	}
}
