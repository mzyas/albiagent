package server

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mzyas/albiagent/runtime/internal/tools"
	"github.com/mzyas/albiagent/runtime/internal/types"
)

// MaxWorkspaceRoots bounds the folders of one session. Each is described to the model in every request.
const MaxWorkspaceRoots = 8

// CheckWorkspaces is CheckWorkspace for all the folders of a new session, and names them. No folder may be in the list
// twice or lie inside another, wherever links lead: a file would have two paths, and two snapshots. Errors call a
// folder by its name, not its path; about a single one they are those of CheckWorkspace.
func CheckWorkspaces(values []string) ([]types.WorkspaceRoot, error) {
	invalid := func(format string, args ...any) ([]types.WorkspaceRoot, error) {
		return nil, &ManagerError{Code: ManagerErrInvalid, Message: fmt.Sprintf(format, args...)}
	}
	if len(values) == 0 {
		return invalid("A workspace folder is required.")
	}
	if len(values) > MaxWorkspaceRoots {
		return invalid("A session can work in at most %d folders.", MaxWorkspaceRoots)
	}
	dirs := make([]string, len(values))
	for i, value := range values {
		var err error
		if dirs[i], err = CheckWorkspace(value); err != nil {
			if len(values) == 1 || strings.TrimSpace(value) == "" {
				return nil, err
			}
			return invalid("%s: %v", filepath.Base(value), err)
		}
	}
	if len(dirs) == 1 {
		return types.SingleRoot(dirs[0]), nil
	}

	roots := types.NameRoots(dirs)
	infos := make([]os.FileInfo, len(roots))
	for i, r := range roots {
		var err error
		if dirs[i], err = tools.ResolveLinks(r.Path); err == nil {
			infos[i], err = os.Stat(dirs[i])
		}
		if err != nil {
			return invalid("The workspace folder %s can't be read.", r.Name)
		}
	}
	// Each folder and those above it are looked for in the list. The file system decides which are the same: it knows
	// better than the spelling where case does not matter or a folder has a short name as well.
	for i, dir := range dirs {
		for {
			if info, err := os.Stat(dir); err == nil {
				j := slices.IndexFunc(infos, func(other os.FileInfo) bool { return os.SameFile(other, info) })
				if j >= 0 && j != i {
					return invalid("The workspace folders %s and %s overlap; pick folders that are not inside each other.", roots[j].Name, roots[i].Name)
				}
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	return roots, nil
}

// checkRoots is CheckWorkspace for the folders of a session that exists already. They keep their names.
func checkRoots(roots []types.WorkspaceRoot) error {
	for _, r := range roots {
		if _, err := CheckWorkspace(r.Path); err != nil {
			if len(roots) == 1 {
				return err
			}
			return &ManagerError{Code: ManagerErrInvalid, Message: fmt.Sprintf("%s: %v", r.Name, err)}
		}
	}
	return nil
}
