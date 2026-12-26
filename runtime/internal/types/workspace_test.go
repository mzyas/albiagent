package types

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestNameRootsGivesEachFolderANameOfItsOwn(t *testing.T) {
	for _, tc := range []struct{ paths, names []string }{
		{[]string{"/w/api", "/w/web"}, []string{"api", "web"}},
		{[]string{"/a/api", "/b/API", "/c/api"}, []string{"api", "API-2", "api-3"}},
		{[]string{"/a/api", "/b/api", "/c/api-2"}, []string{"api", "api-2", "api-2-2"}},
		{[]string{"/a/api", "/c/api-2", "/b/api"}, []string{"api", "api-2", "api-3"}},
		{[]string{"/w/a\nb\x7f", "/w/项目"}, []string{"a_b_", "项目"}},
	} {
		roots := NameRoots(tc.paths)
		var names, paths []string
		for _, r := range roots {
			names, paths = append(names, r.Name), append(paths, r.Path)
		}
		if !slices.Equal(names, tc.names) || !slices.Equal(paths, tc.paths) {
			t.Errorf("%q: got %+v, want the names %q", tc.paths, roots, tc.names)
		}
		if err := CheckRoots(roots); err != nil {
			t.Errorf("%q: %v", tc.paths, err)
		}
	}
	if got := SingleRoot("/w/api"); !slices.Equal(got, []WorkspaceRoot{{Name: "api", Path: "/w/api"}}) {
		t.Errorf("one folder: %+v", got)
	}
	if got := SingleRoot(" "); got != nil {
		t.Errorf("no folder: %+v", got)
	}
}

func TestAddRootsKeepsNamesThatPathsHave(t *testing.T) {
	reserved := []string{"API", "src", "web"}
	one := AddRoots(SingleRoot("/w/api"), []string{"/w/web", "/v/docs"}, reserved)
	want := []WorkspaceRoot{{"api-2", "/w/api"}, {"web-2", "/w/web"}, {"docs", "/v/docs"}}
	if !slices.Equal(one, want) {
		t.Errorf("after one folder: %+v, want %+v", one, want)
	}
	// Paths have the names of several folders in front, so those stay, reserved or not.
	two := NameRoots([]string{"/w/api", "/w/web"})
	more := AddRoots(two, []string{"/v/web"}, reserved)
	if want = append(slices.Clone(two), WorkspaceRoot{"web-2", "/v/web"}); !slices.Equal(more, want) {
		t.Errorf("after two folders: %+v, want %+v", more, want)
	}
	for _, tc := range []struct {
		roots, more []WorkspaceRoot
		want        bool
	}{
		{two, more, true}, {two, two, false}, {more, two, false}, {nil, two, false},
		{two, []WorkspaceRoot{two[1], two[0], more[2]}, false},
		{SingleRoot("/w/api"), one, true}, // under another name
	} {
		if got := AddsRoots(tc.roots, tc.more); got != tc.want {
			t.Errorf("%+v to %+v: %v, want %v", tc.roots, tc.more, got, tc.want)
		}
	}
}

// A name is the first part of a path the model writes, so it must be one part and mean one folder.
func TestCheckRootsRefusesNamesThatAreNotOneFolder(t *testing.T) {
	ok := WorkspaceRoot{Name: "api", Path: "/w/api"}
	for what, bad := range map[string]WorkspaceRoot{
		"no name":         {Path: "/w/web"},
		"no path":         {Name: "web"},
		"same name":       {Name: "API", Path: "/w/web"},
		"same path":       {Name: "web", Path: "/w/api"},
		"slash":           {Name: "a/b", Path: "/w/web"},
		"backslash":       {Name: `a\b`, Path: "/w/web"},
		"dot":             {Name: ".", Path: "/w/web"},
		"dots":            {Name: "..", Path: "/w/web"},
		"a line break":    {Name: "a\nb", Path: "/w/web"},
		"a C1 control":    {Name: "a\u0085b", Path: "/w/web"},
		"a blank in it":   {Name: " ", Path: "/w/web"},
		"not quite UTF-8": {Name: "a\xff", Path: "/w/web"},
	} {
		if err := CheckRoots([]WorkspaceRoot{ok, bad}); err == nil || strings.Contains(err.Error(), "/w/") {
			t.Errorf("%s: got %v, want an error without the path", what, err)
		}
	}
}

func TestSameFolders(t *testing.T) {
	dir := t.TempDir()
	api, web, docs := filepath.Join(dir, "api"), filepath.Join(dir, "web"), filepath.Join(dir, "docs")
	for _, tc := range []struct {
		roots, paths []string
		want         bool
	}{
		{nil, nil, true},
		{nil, []string{api}, false},
		{[]string{api}, nil, false},
		{[]string{api}, []string{api}, true},
		{[]string{api}, []string{filepath.Join(dir, "web", "..") + string(filepath.Separator) + "api"}, true},
		{[]string{api}, []string{web}, false},
		{[]string{api}, []string{api, web}, false},
		{[]string{api, web}, []string{web, api}, true},
		{[]string{api, web}, []string{api}, false},
		{[]string{api, web}, []string{api, api}, false},
		{[]string{api, web}, []string{api, docs}, false},
	} {
		if got := SameFolders(NameRoots(tc.roots), tc.paths); got != tc.want {
			t.Errorf("roots %q, paths %q: %v, want %v", tc.roots, tc.paths, got, tc.want)
		}
	}
}

func TestListRoots(t *testing.T) {
	x, y := filepath.Join("x", "app"), filepath.Join("y", "app")
	for want, roots := range map[string][]WorkspaceRoot{
		"":                        nil,
		x:                         SingleRoot(x),
		x + ", " + y + " (app-2)": NameRoots([]string{x, y}),
	} {
		if got := ListRoots(roots); got != want {
			t.Errorf("%+v: %q, want %q", roots, got, want)
		}
	}
}
