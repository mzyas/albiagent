package server

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mzyas/albiagent/runtime/internal/fsutil"
	"github.com/mzyas/albiagent/runtime/internal/tools"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

// MaxWorkspaceRoots bounds the folders of one session. Each is described to the model in every request.
const MaxWorkspaceRoots = 8

// CheckWorkspaces is checkWorkspace for all the folders of a new session, and names them. No folder may be in the list
// twice or lie inside another, wherever links lead: a file would have two paths, and two snapshots. Errors call a
// folder by its name, not its path; about a single one they are those of checkWorkspace.
func CheckWorkspaces(values []string) ([]types.WorkspaceRoot, error) {
	if len(values) == 0 {
		return nil, invalidFolders("A workspace folder is required.")
	}
	dirs, err := checkWorkspaceEach(values)
	if err != nil {
		return nil, err
	}
	if len(dirs) == 1 {
		return types.SingleRoot(dirs[0]), nil
	}
	roots := types.NameRoots(dirs)
	if err := checkOverlap(roots); err != nil {
		return nil, err
	}
	return roots, nil
}

// extendWorkspaces is CheckWorkspaces for a session that has been working in roots and is asked to work in the folders
// at values. Those must be all of roots, in any order, and may be more: the others are added at the end, so that the
// first folder and the positions of all, which snapshots go by, stay the same. Without others it returns roots.
func extendWorkspaces(roots []types.WorkspaceRoot, values []string) ([]types.WorkspaceRoot, error) {
	dirs, err := checkWorkspaceEach(values)
	if err != nil {
		return nil, err
	}
	for _, r := range roots {
		i := slices.IndexFunc(dirs, func(dir string) bool { return fsutil.SameDir(dir, r.Path) })
		if i < 0 {
			return nil, invalidFolders("This session works in %s. Folders can be added to it, but not removed or replaced; start a new session for that.", types.RootNames(roots))
		}
		dirs = slices.Delete(dirs, i, i+1) // only once: a folder named twice is an overlap
	}
	if len(dirs) == 0 {
		return roots, nil
	}
	reserved, err := entryNames(roots[0].Path)
	if err != nil {
		return nil, invalidFolders("The workspace folder %s can't be read.", roots[0].Name)
	}
	all := types.AddRoots(roots, dirs, reserved)
	if err := checkOverlap(all); err != nil {
		return nil, err
	}
	return all, nil
}

// entryNames lists what is directly in dir.
func entryNames(dir string) ([]string, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return f.Readdirnames(-1)
}

func invalidFolders(format string, args ...any) error {
	return &ManagerError{Code: ManagerErrInvalid, Message: fmt.Sprintf(format, args...)}
}

// checkWorkspaceEach is checkWorkspace for each of values. What they are to each other is up to checkOverlap.
func checkWorkspaceEach(values []string) ([]string, error) {
	if len(values) > MaxWorkspaceRoots {
		return nil, invalidFolders("A session can work in at most %d folders.", MaxWorkspaceRoots)
	}
	dirs := make([]string, len(values))
	for i, value := range values {
		var err error
		if dirs[i], err = checkWorkspace(value); err != nil {
			if len(values) == 1 || strings.TrimSpace(value) == "" {
				return nil, err
			}
			return nil, invalidFolders("%s: %v", filepath.Base(value), err)
		}
	}
	return dirs, nil
}

// checkOverlap refuses roots of which one is, or is inside, another.
func checkOverlap(roots []types.WorkspaceRoot) error {
	dirs, infos := make([]string, len(roots)), make([]os.FileInfo, len(roots))
	for i, r := range roots {
		var err error
		if dirs[i], err = tools.ResolveLinks(r.Path); err == nil {
			infos[i], err = os.Stat(dirs[i])
		}
		if err != nil {
			return invalidFolders("The workspace folder %s can't be read.", r.Name)
		}
	}
	// Each folder and those above it are looked for in the list. The file system decides which are the same: it knows
	// better than the spelling where case does not matter or a folder has a short name as well.
	for i, dir := range dirs {
		for {
			if info, err := os.Stat(dir); err == nil {
				j := slices.IndexFunc(infos, func(other os.FileInfo) bool { return os.SameFile(other, info) })
				if j >= 0 && j != i {
					return invalidFolders("The workspace folders %s and %s overlap; pick folders that are not inside each other.", roots[j].Name, roots[i].Name)
				}
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	return nil
}

// checkRoots is checkWorkspace for the folders of a session that exists already. They keep their names.
func checkRoots(roots []types.WorkspaceRoot) error {
	for _, r := range roots {
		if _, err := checkWorkspace(r.Path); err != nil {
			if len(roots) == 1 {
				return err
			}
			return &ManagerError{Code: ManagerErrInvalid, Message: fmt.Sprintf("%s: %v", r.Name, err)}
		}
	}
	return nil
}
