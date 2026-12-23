package server

import (
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

func TestCheckWorkspacesRefusesFoldersThatOverlap(t *testing.T) {
	dir := t.TempDir()
	mkdirs(t, dir, "api/src", "web/src")
	api, web, link := filepath.Join(dir, "api"), filepath.Join(dir, "web"), filepath.Join(dir, "link")
	linkDir(t, filepath.Join(api, "src"), link)

	want := []types.WorkspaceRoot{{Name: "api", Path: api}, {Name: "web", Path: web}}
	if got, err := CheckWorkspaces([]string{api, web}); err != nil || !slices.Equal(got, want) {
		t.Errorf("got %+v, %v; want %+v", got, err, want)
	}
	refused := map[string][]string{
		"twice":          {api, web, api},
		"inside":         {api, web, filepath.Join(api, "src")},
		"around":         {filepath.Join(web, "src"), api, web},
		"through a link": {api, link},
		"none":           {},
		"missing":        {api, filepath.Join(web, "missing")},
		"a drive":        {filepath.VolumeName(dir) + string(filepath.Separator)},
	}
	if runtime.GOOS == "windows" {
		refused["another case"] = []string{api, strings.ToUpper(api)}
	}
	for what, dirs := range refused {
		if got, err := CheckWorkspaces(dirs); err == nil || strings.Contains(err.Error(), dir) {
			t.Errorf("%s: got %+v, %v; want an error that does not quote a path", what, got, err)
		}
	}
	if _, err := CheckWorkspaces(refused["missing"]); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Errorf("%v does not say which folder is missing", err)
	}

	names := strings.Split("abcdefghi", "")
	mkdirs(t, filepath.Join(dir, "many"), names...)
	var many []string
	for _, name := range names {
		many = append(many, filepath.Join(dir, "many", name))
	}
	if _, err := CheckWorkspaces(many); err == nil {
		t.Errorf("%d folders are accepted", len(many))
	}
	if _, err := CheckWorkspaces(many[1:]); err != nil {
		t.Errorf("%d folders: %v", len(many)-1, err)
	}
}
