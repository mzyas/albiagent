package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/core"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

// callIn runs a tool made for roots, and returns its output or, if it failed, its error.
func callIn(t *testing.T, roots []types.WorkspaceRoot, name string, input map[string]any) string {
	t.Helper()
	tool := findCodingTool(t, CreateCodingTools(CodingOptions{Roots: roots}), name)
	valid, err := core.ValidateToolInputMap(tool.InputSchema, input)
	if err != nil {
		return "invalid: " + err.Error()
	}
	out, err := tool.Run(context.Background(), valid, core.ToolContext{})
	if err != nil {
		return "error: " + err.Error()
	}
	return out.Text
}

func TestToolsShowPathsWithTheFolderTheyAreIn(t *testing.T) {
	roots := twoRoots(t)
	api, web := roots[0], roots[1]
	for _, tc := range []struct {
		tool  string
		input map[string]any
		want  string
	}{
		{"read_file", map[string]any{"path": "api/README.md"}, "about api\n"},
		{"read_file", map[string]any{"path": "web/README.md"}, "about web\n"},
		{"read_file", map[string]any{"path": "API/src"}, "error: api/src is not a regular file."},
		{"write_file", map[string]any{"path": "WEB/new/x.txt", "contents": "x"}, "wrote 1 chars to web/new/x.txt"},
		{"edit_file", map[string]any{"path": filepath.Join(api.Path, "src", "main.go"), "old_string": "main", "new_string": "app"}, "Edited api/src/main.go: replaced 1 occurrence at line 1."},
		{"list_dir", map[string]any{}, "api/\nweb/"},
		{"list_dir", map[string]any{"path": "./"}, "api/\nweb/"},
		{"list_dir", map[string]any{"path": "web"}, "README.md\nnew/\nsrc/"},
		{"list_dir", map[string]any{"path": "web/new"}, "x.txt"},
	} {
		if got := callIn(t, roots, tc.tool, tc.input); got != tc.want {
			t.Errorf("%s %v: got %q, want %q", tc.tool, tc.input, got, tc.want)
		}
	}
	if got, err := os.ReadFile(filepath.Join(web.Path, "new", "x.txt")); err != nil || string(got) != "x" {
		t.Errorf("web/new/x.txt holds %q, %v", got, err)
	}
	for _, name := range []string{"read_file", "write_file", "edit_file", "list_dir", "grep"} {
		input := map[string]any{"path": "src/main.go"}
		switch name {
		case "write_file":
			input["contents"] = "x"
		case "edit_file":
			input["old_string"], input["new_string"] = "a", "b"
		case "grep":
			input["pattern"] = "a"
		}
		if got := callIn(t, roots, name, input); !strings.Contains(got, "(api, web)") {
			t.Errorf("%s without a folder: %q", name, got)
		}
	}
}

func TestGrepSearchesAllFolders(t *testing.T) {
	roots := twoRoots(t)
	const inAPI, inWeb = "api/src/main.go:1: package main // needle", "web/src/main.ts:1: // needle"
	for _, tc := range []struct {
		input map[string]any
		want  string
	}{
		{map[string]any{}, inAPI + "\n" + inWeb + "\n\n2 matches in 2 files."},
		{map[string]any{"path": "web"}, inWeb + "\n\n1 matches in 1 files."},
		{map[string]any{"path": "api/src/main.go"}, inAPI + "\n\n1 matches in 1 files."},
		// The include is about the paths below the one searched, as it is in a single folder.
		{map[string]any{"include": "web/**"}, inWeb + "\n\n1 matches in 1 files."},
		{map[string]any{"include": "*.go"}, inAPI + "\n\n1 matches in 1 files."},
		{map[string]any{"include": "src/*"}, "No matches in 0 files."},
		{map[string]any{"path": "web", "include": "src/*"}, inWeb + "\n\n1 matches in 1 files."},
		{map[string]any{"path": "web/nope"}, "error: path not found: web/nope"},
	} {
		tc.input["pattern"] = "needle"
		if got := callIn(t, roots, "grep", tc.input); got != tc.want {
			t.Errorf("%v: got %q, want %q", tc.input, got, tc.want)
		}
	}

	for _, r := range roots {
		if err := os.WriteFile(filepath.Join(r.Path, "many.txt"), []byte(strings.Repeat("many\n", 60)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := callIn(t, roots, "grep", map[string]any{"pattern": "many"})
	if !strings.Contains(got, "100 matches in 2 files. Stopped at the limit") || strings.Count(got, "web/many.txt") != 40 {
		t.Errorf("the folders do not share one limit: %q", got[max(0, len(got)-200):])
	}

	if err := os.RemoveAll(roots[1].Path); err != nil {
		t.Fatal(err)
	}
	if got := callIn(t, roots, "grep", map[string]any{"pattern": "needle"}); got != "error: path not found: web" {
		t.Errorf("a folder is gone: %q", got)
	}
}

func TestRunCommandNeedsAFolder(t *testing.T) {
	roots := twoRoots(t)
	const listing = "echo here && dir" // both shells have it
	for cwd, want := range map[string]string{
		"web":           "README.md",
		"api/src":       "main.go",
		"api/README.md": "error: api/README.md is not a folder.",
		"api/nope":      "error: api/nope is not a folder.",
		"src":           "(api, web)",
		".":             "(api, web)",
		"api/../web":    "escapes the workspace",
	} {
		if got := callIn(t, roots, "run_command", map[string]any{"command": listing, "cwd": cwd}); !strings.Contains(got, want) {
			t.Errorf("in %s: got %q, want %q", cwd, got, want)
		}
	}
	if got := callIn(t, roots, "run_command", map[string]any{"command": listing}); !strings.HasPrefix(got, "invalid: ") {
		t.Errorf("without a folder: %q", got)
	}

	// One folder leaves nothing to choose.
	if got := callIn(t, roots[:1], "run_command", map[string]any{"command": listing, "cwd": "src"}); !strings.HasPrefix(got, "invalid: ") {
		t.Errorf("a folder to choose with only one: %q", got)
	}
	if got := callIn(t, roots[:1], "run_command", map[string]any{"command": listing}); !strings.Contains(got, "README.md") {
		t.Errorf("in the only folder: %q", got)
	}
}

func TestPacksDescribeEveryFolder(t *testing.T) {
	roots := twoRoots(t)
	describe := func(opts CodingOptions) string {
		var b strings.Builder
		for _, pack := range []*core.CapabilityPack{CreateWorkspacePack(opts), CreateExecPack(opts), CreateCodingPack(opts)} {
			fmt.Fprintln(&b, pack.ID, pack.Prompt)
			for _, tool := range pack.Tools {
				fmt.Fprintln(&b, tool.Name, tool.Description, tool.InputSchema)
			}
		}
		return b.String()
	}
	several := describe(CodingOptions{Roots: roots})
	for _, want := range []string{"- api: " + roots[0].Path, "- web: " + roots[1].Path, "`api/README.md`"} {
		if !strings.Contains(several, want) {
			t.Errorf("the packs do not say %q:\n%s", want, several)
		}
	}
	if strings.Contains(several, "relative to the workspace root") || strings.Contains(several, "this directory") {
		t.Errorf("the packs speak of one folder:\n%s", several)
	}
	if one := describe(CodingOptions{Roots: roots[:1]}); strings.Contains(one, "api/") || strings.Contains(one, "- api") {
		t.Errorf("one folder is described by its name:\n%s", one)
	}
}
