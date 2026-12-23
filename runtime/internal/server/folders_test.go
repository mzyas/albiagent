package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func startFolderServer(t *testing.T, cwd string) (base, token string) {
	t.Helper()
	srv := startPanelOn(t, 0, cwd)
	return "http://" + srv.Addr, srv.Token
}

func getFolders(t *testing.T, base, token, path string) (int, FolderList, string) {
	t.Helper()
	route := "/folders"
	if path != "" {
		route += "?path=" + url.QueryEscape(path)
	}
	status, _, body := httpJSON(t, base, http.MethodGet, route, token, nil)
	var list FolderList
	if status == http.StatusOK {
		if err := json.Unmarshal([]byte(body), &list); err != nil {
			t.Fatalf("GET %s: %v in %s", route, err, body)
		}
	}
	return status, list, body
}

func mkdirs(t *testing.T, root string, names ...string) {
	t.Helper()
	for _, name := range names {
		if err := os.MkdirAll(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFoldersListsTheFoldersInsideOne(t *testing.T) {
	root := t.TempDir()
	projects := filepath.Join(root, "projects")
	mkdirs(t, root, "projects/web/src", "projects/API", "projects/.cache", "elsewhere")
	linkDir(t, filepath.Join(root, "elsewhere"), filepath.Join(projects, "linked"))
	if err := os.WriteFile(filepath.Join(projects, "notes.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	base, token := startFolderServer(t, root)

	status, list, body := getFolders(t, base, token, projects+string(filepath.Separator))
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, body)
	}
	if list.Path != projects || list.Parent != root || list.Truncated {
		t.Errorf("path %q, parent %q, truncated %v; want %q in %q, whole", list.Path, list.Parent, list.Truncated, projects, root)
	}
	// One level, no files, whatever the case; folders with a dot come last. A link keeps its own path.
	var want []Folder
	for _, name := range []string{"API", "linked", "web", ".cache"} {
		want = append(want, Folder{Name: name, Path: filepath.Join(projects, name)})
	}
	if !slices.Equal(list.Folders, want) {
		t.Errorf("folders %+v\nwant    %+v", list.Folders, want)
	}

	if _, list, _ = getFolders(t, base, token, filepath.Join(projects, "API")); list.Folders == nil || len(list.Folders) != 0 {
		t.Errorf("an empty folder lists %#v, want an empty list and not null", list.Folders)
	}
}

func TestFoldersStopsAtARoot(t *testing.T) {
	root := filepath.VolumeName(t.TempDir()) + string(filepath.Separator)
	base, token := startFolderServer(t, t.TempDir())
	status, list, body := getFolders(t, base, token, root)
	if status != http.StatusOK || list.Path != root || list.Parent != "" || len(list.Folders) == 0 {
		t.Errorf("status %d, path %q, parent %q, %d folders (%.200s); want %q without a parent", status, list.Path, list.Parent, len(list.Folders), body, root)
	}
}

func TestFoldersListIsBounded(t *testing.T) {
	root := t.TempDir()
	mkdirs(t, root, "c", "a", "b")
	for limit, want := range map[int]int{2: 2, 3: 3} {
		list, err := listFolders(context.Background(), root, limit)
		if err != nil || len(list.Folders) != want || list.Truncated != (want < 3) {
			t.Fatalf("limit %d: %+v, %v; want %d folders", limit, list, err, want)
		}
		if first := list.Folders[0].Name; first != "a" {
			t.Errorf("limit %d: starts at %s, want the first by name", limit, first)
		}
	}
}

func TestFoldersStartsFromHomeRootsAndUsedWorkspaces(t *testing.T) {
	home, used := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	base, token := startFolderServer(t, used)

	status, list, body := getFolders(t, base, token, "")
	if status != http.StatusOK || list.Path != "" || list.Parent != "" {
		t.Fatalf("status %d: %s", status, body)
	}
	root := filepath.VolumeName(used) + string(filepath.Separator)
	n := len(list.Folders)
	if n < 3 || list.Folders[0] != (Folder{Name: "Home", Path: home}) || list.Folders[n-1] != (Folder{Name: filepath.Base(used), Path: used}) {
		t.Errorf("folders %+v; want home %q first and the used workspace %q last", list.Folders, home, used)
	}
	if !slices.Contains(list.Folders, Folder{Name: root, Path: root}) {
		t.Errorf("folders %+v; want the root %q too", list.Folders, root)
	}

	// Home used as a workspace is one place, not two.
	base, token = startFolderServer(t, home)
	_, list, _ = getFolders(t, base, token, "")
	if i := slices.IndexFunc(list.Folders[1:], func(f Folder) bool { return f.Path == home }); i >= 0 {
		t.Errorf("folders %+v; home is there twice", list.Folders)
	}
}

func TestFoldersRefusesWhatIsNotAFolderWithoutQuotingIt(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "secret-name.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	base, token := startFolderServer(t, root)
	for _, tc := range []struct{ path, want string }{
		{"secret-name", "absolute path"},
		{filepath.Join(root, "secret-name\x00"), "absolute path"},
		{filepath.Join(root, "secret-name-missing"), "does not exist"},
		{filepath.Join(root, "secret-name.txt"), "does not exist"},
	} {
		status, _, body := getFolders(t, base, token, tc.path)
		if status != http.StatusBadRequest || !strings.Contains(body, tc.want) || strings.Contains(body, "secret-name") {
			t.Errorf("%q: status %d, %s; want 400 saying %q without the path", tc.path, status, body, tc.want)
		}
	}
}

func TestFoldersIsBehindTheSameGatesAsNewSessions(t *testing.T) {
	root := t.TempDir()
	base, token := startFolderServer(t, root)
	route := "/folders?path=" + url.QueryEscape(root)
	for name, tc := range map[string]struct {
		method, token, host string
		want                int
	}{
		"the page":          {http.MethodGet, token, "", http.StatusOK},
		"no token":          {http.MethodGet, "", "", http.StatusUnauthorized},
		"another host":      {http.MethodGet, token, "evil.example", http.StatusForbidden},
		"it only reads":     {http.MethodPost, token, "", http.StatusNotFound},
		"nothing to delete": {http.MethodDelete, token, "", http.StatusNotFound},
	} {
		if status, _, body := httpReq(t, base, tc.method, route, tc.token, tc.host, nil); status != tc.want {
			t.Errorf("%s: status %d (%s), want %d", name, status, body, tc.want)
		}
	}

	// A server for one fixed session starts no others, so nobody has a folder to choose.
	base, token = startCORSServer(t, nil)
	if status, _, body := httpReq(t, base, http.MethodGet, route, token, "", nil); status != http.StatusNotFound {
		t.Errorf("single-session server: status %d (%s), want 404", status, body)
	}
}
