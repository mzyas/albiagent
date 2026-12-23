//go:build windows

package server

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/sys/windows"
)

// Windows keeps folders of its own next to the user's ($Recycle.Bin, the "Application Data" junctions). Explorer
// hides them, and most can't be opened. A folder that is only hidden, like AppData, is the user's.
func TestFoldersLeavesOutProtectedSystemFolders(t *testing.T) {
	root := t.TempDir()
	mkdirs(t, root, "mine", "hidden", "system")
	for name, attrs := range map[string]uint32{
		"hidden": windows.FILE_ATTRIBUTE_HIDDEN,
		"system": windows.FILE_ATTRIBUTE_HIDDEN | windows.FILE_ATTRIBUTE_SYSTEM,
	} {
		p, err := windows.UTF16PtrFromString(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := windows.SetFileAttributes(p, attrs); err != nil {
			t.Fatal(err)
		}
	}
	base, token := startFolderServer(t, root)
	_, list, body := getFolders(t, base, token, root)
	var names []string
	for _, f := range list.Folders {
		names = append(names, f.Name)
	}
	if !slices.Equal(names, []string{"hidden", "mine"}) {
		t.Errorf("folders %q (%s), want hidden and mine", names, body)
	}
}

// Windows opens "web." and "web " as "web". The panel puts the answer in the field, so it has to be the spelling that
// a session in that folder gets.
func TestFoldersNamesAFolderAsAWorkspaceIsNamed(t *testing.T) {
	root := t.TempDir()
	mkdirs(t, root, "web")
	web := filepath.Join(root, "web")
	base, token := startFolderServer(t, root)
	for _, typed := range []string{web + ".", web + " "} {
		status, list, body := getFolders(t, base, token, typed)
		workspace, err := checkWorkspace(typed)
		if status != http.StatusOK || err != nil || list.Path != web || workspace != web {
			t.Errorf("%q: listed as %q (%d, %s), a workspace as %q (%v); want %q", typed, list.Path, status, body, workspace, err, web)
		}
	}
	drive := filepath.VolumeName(root) + `\ `
	if got, err := checkWorkspace(drive); err == nil {
		t.Errorf("%q is accepted as the workspace %q, but it is a drive", drive, got)
	}
}

// Following a link to a server that is gone takes as long as the network allows, for every such link in the folder.
func TestFoldersListsALinkWithoutFollowingIt(t *testing.T) {
	root, target := t.TempDir(), filepath.Join(t.TempDir(), "gone")
	mkdirs(t, target, ".")
	linkDir(t, target, filepath.Join(root, "link"))
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	base, token := startFolderServer(t, root)
	if _, list, body := getFolders(t, base, token, root); len(list.Folders) != 1 || list.Folders[0].Name != "link" {
		t.Errorf("folders %s, want the link", body)
	}
	if status, _, body := getFolders(t, base, token, filepath.Join(root, "link")); status != http.StatusBadRequest {
		t.Errorf("opening the link: status %d (%s), want 400", status, body)
	}
}
