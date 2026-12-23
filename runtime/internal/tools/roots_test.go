package tools

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

// twoRoots is a workspace of the folders api and web, which hold files of the same name.
func twoRoots(t *testing.T) []types.WorkspaceRoot {
	t.Helper()
	dir := makeTempWorkspace(t, map[string]string{
		"api/README.md": "about api\n", "api/src/main.go": "package main // needle\n",
		"web/README.md": "about web\n", "web/src/main.ts": "// needle\n",
		"other/secret.txt": outsideSecret,
	})
	return types.NameRoots([]string{filepath.Join(dir, "api"), filepath.Join(dir, "web")})
}

func TestResolveWorkspacePathWithSeveralFolders(t *testing.T) {
	roots := twoRoots(t)
	api, web := roots[0], roots[1]
	outside := filepath.Join(filepath.Dir(api.Path), "other", "secret.txt")
	for _, tc := range []struct {
		path string
		root types.WorkspaceRoot
		rel  string
	}{
		{"api", api, "."},
		{"api/", api, "."},
		{"web/README.md", web, "README.md"},
		{"./web/src/./main.ts", web, "src/main.ts"},
		{".//web//src//main.ts", web, "src/main.ts"},
		{"API/src/new.go", api, "src/new.go"},
		{"api/src/../README.md", api, "README.md"},
		{"api/web/README.md", api, "web/README.md"},
		{filepath.Join(web.Path, "src", "main.ts"), web, "src/main.ts"},
		{web.Path, web, "."},
	} {
		got, err := ResolveWorkspacePath(roots, tc.path)
		want := WorkspacePath{Root: tc.root, Rel: tc.rel, Abs: filepath.Join(tc.root.Path, filepath.FromSlash(tc.rel))}
		if err != nil || got != want {
			t.Errorf("%q: got %+v, %v; want %+v", tc.path, got, err, want)
		}
	}
	for path, want := range map[string]string{
		"src/main.go":          "(api, web)",
		"README.md":            "(api, web)",
		"apix/README.md":       "(api, web)",
		"":                     "(api, web)",
		".":                    "(api, web)",
		"..":                   "(api, web)",
		"../web/README.md":     "(api, web)",
		"api/../web/README.md": "escapes the workspace",
		"api/..":               "escapes the workspace",
		outside:                "escapes the workspace",
		filepath.Dir(api.Path): "escapes the workspace",
		web.Path + "-old/x":    "escapes the workspace",
	} {
		if got, err := ResolveWorkspacePath(roots, path); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %+v, %v; want an error with %q", path, got, err, want)
		}
	}
	if runtime.GOOS == "windows" {
		if got, err := ResolveWorkspacePath(roots, `web\src\main.ts`); err != nil || got.Rel != "src/main.ts" || got.Root != web {
			t.Errorf("backslashes: %+v, %v", got, err)
		}
	}
	if _, err := ResolveWorkspacePath(nil, "x"); err == nil {
		t.Error("a path resolved without a workspace")
	}
}

// With one folder, paths are what they were before there could be several: relative to it, without its name.
func TestResolveWorkspacePathWithOneFolderIsResolveInside(t *testing.T) {
	root := twoRoots(t)[0]
	for _, path := range []string{
		"", ".", "README.md", "./src//main.go", "src/../README.md", "api/README.md", "missing/x", "..", "../web/README.md", "/", root.Path,
		filepath.Join(root.Path, "src"), root.Path + "-old", `src\main.go`, "c:x",
	} {
		abs, wantErr := ResolveInside(root.Path, path)
		got, err := ResolveWorkspacePath([]types.WorkspaceRoot{root}, path)
		if got.Abs != abs || (err == nil) != (wantErr == nil) || (err != nil && err.Error() != wantErr.Error()) {
			t.Errorf("%q: got %q, %v; want %q, %v", path, got.Abs, err, abs, wantErr)
		}
	}
}

func TestResolveWorkspacePathDoesNotFollowALinkIntoAnotherFolder(t *testing.T) {
	roots := twoRoots(t)
	api, web := roots[0], roots[1]
	linkDir(t, web.Path, filepath.Join(api.Path, "web-link"))
	for _, path := range []string{"api/web-link/README.md", filepath.Join(api.Path, "web-link", "README.md")} {
		if got, err := ResolveWorkspacePath(roots, path); err == nil || !strings.Contains(err.Error(), "through a link") {
			t.Errorf("%q: got %+v, %v; want it refused", path, got, err)
		}
	}

	// A folder of the workspace may be reached through a link itself, even one inside another of its folders.
	linked := types.NameRoots([]string{api.Path, filepath.Join(api.Path, "web-link")})
	for _, path := range []string{"web-link/README.md", filepath.Join(api.Path, "web-link", "README.md")} {
		if got, err := ResolveWorkspacePath(linked, path); err != nil || got.Root != linked[1] || got.Rel != "README.md" {
			t.Errorf("%q: got %+v, %v; want README.md in %+v", path, got, err, linked[1])
		}
	}
}

func TestNewWorkspaceRootsRefusesFoldersThatOverlap(t *testing.T) {
	roots := twoRoots(t)
	api, web := roots[0].Path, roots[1].Path
	link := filepath.Join(filepath.Dir(api), "link")
	linkDir(t, filepath.Join(api, "src"), link)

	got, err := NewWorkspaceRoots([]string{api, web})
	if err != nil || !slices.Equal(got, roots) {
		t.Errorf("got %+v, %v; want %+v", got, err, roots)
	}
	overlaps := map[string][]string{
		"twice":          {api, web, api},
		"inside":         {api, web, filepath.Join(api, "src")},
		"around":         {filepath.Join(web, "src"), api, web},
		"through a link": {api, link},
		"none":           {},
		"missing":        {api, filepath.Join(web, "missing")},
	}
	if runtime.GOOS == "windows" {
		overlaps["another case"] = []string{api, strings.ToUpper(api)}
	}
	for what, dirs := range overlaps {
		if got, err := NewWorkspaceRoots(dirs); err == nil || strings.Contains(err.Error(), filepath.Dir(api)) {
			t.Errorf("%s: got %+v, %v; want an error that does not quote a path", what, got, err)
		}
	}

	parent := t.TempDir()
	var many []string
	for i := range MaxWorkspaceRoots + 1 {
		dir := filepath.Join(parent, string(rune('a'+i)))
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		many = append(many, dir)
	}
	if _, err := NewWorkspaceRoots(many); err == nil {
		t.Errorf("%d folders are accepted", len(many))
	}
	if _, err := NewWorkspaceRoots(many[1:]); err != nil {
		t.Errorf("%d folders: %v", len(many)-1, err)
	}
}
