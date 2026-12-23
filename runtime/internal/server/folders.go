package server

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mzyas/albiagent/runtime/internal/fsutil"
)

// maxListedFolders bounds one FolderList. A folder with more than this is not one to look through by hand.
const maxListedFolders = 1000

// handleFolders lists folders for the panel's folder browser, which stands in for the system's folder picker in a plain
// browser. It gives names only and changes nothing.
func (s *PanelServer) handleFolders(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	var list FolderList
	var err error
	if path == "" {
		list, err = s.manager.folderStarts()
	} else {
		list, err = listFolders(r.Context(), path, maxListedFolders)
	}
	if err != nil {
		replyManagerErr(w, err)
		return
	}
	replyJSON(w, http.StatusOK, list)
}

// folderStarts lists where to start looking: the home folder, the drives (or /) and the workspaces used before. It does
// not check that they exist: asking a network drive that is gone can take a very long time.
func (m *SessionManager) folderStarts() (FolderList, error) {
	res, err := m.List()
	if err != nil {
		return FolderList{}, err
	}
	var paths []string
	list := FolderList{Folders: []Folder{}}
	add := func(name, path string) {
		if !fsutil.ContainsDir(paths, path) {
			paths = append(paths, path)
			list.Folders = append(list.Folders, Folder{Name: name, Path: path})
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		add("Home", home)
	}
	for _, root := range filesystemRoots() {
		add(root, root)
	}
	for _, path := range res.Workspaces {
		add(filepath.Base(path), path)
	}
	return list, nil
}

// listFolders lists the folders directly inside path, by name with the dotted ones last, and no more than limit.
func listFolders(ctx context.Context, path string, limit int) (FolderList, error) {
	path, err := checkFolder(path)
	if err != nil {
		return FolderList{}, err
	}
	unreadable := &ManagerError{Code: ManagerErrInvalid, Message: "That folder can't be opened."}
	dir, err := os.Open(path)
	if err != nil {
		return FolderList{}, unreadable
	}
	defer dir.Close()

	list := FolderList{Path: path, Folders: []Folder{}}
	if parent := filepath.Dir(path); parent != path {
		list.Parent = parent
	}
	// In batches, so that a folder with a great many files is not held in memory, nor read on when nobody waits.
	for ctx.Err() == nil {
		entries, err := dir.ReadDir(1024)
		for _, e := range entries {
			if isListedFolder(path, e) {
				list.Folders = append(list.Folders, Folder{Name: e.Name(), Path: filepath.Join(path, e.Name())})
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return FolderList{}, unreadable
		}
	}
	slices.SortFunc(list.Folders, func(a, b Folder) int {
		return cmp.Or(
			cmp.Compare(dotted(a.Name), dotted(b.Name)),
			cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)),
			cmp.Compare(a.Name, b.Name),
		)
	})
	if len(list.Folders) > limit {
		list.Folders, list.Truncated = list.Folders[:limit], true
	}
	return list, nil
}

// dotted is 1 for a name that starts with a dot and 0 for any other, to sort by.
func dotted(name string) int {
	if strings.HasPrefix(name, ".") {
		return 1
	}
	return 0
}
