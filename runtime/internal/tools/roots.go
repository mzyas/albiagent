package tools

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

// MaxWorkspaceRoots bounds the folders of one session. Each is described to the model in every request.
const MaxWorkspaceRoots = 8

// NewWorkspaceRoots makes the workspace of a new session from existing folders, named by their absolute paths. No
// folder may be in the list twice or lie inside another, wherever links lead: a file would have two paths, and two
// snapshots. Errors call a folder by its name, not its path.
func NewWorkspaceRoots(dirs []string) ([]types.WorkspaceRoot, error) {
	if len(dirs) == 0 {
		return nil, errors.New("A workspace folder is required.")
	}
	if len(dirs) > MaxWorkspaceRoots {
		return nil, fmt.Errorf("A session can work in at most %d folders.", MaxWorkspaceRoots)
	}
	roots := types.NameRoots(dirs)
	infos := make([]os.FileInfo, len(roots))
	real := make([]string, len(roots))
	for i, r := range roots {
		var err error
		if real[i], err = ResolveLinks(r.Path); err == nil {
			infos[i], err = os.Stat(real[i])
		}
		if err != nil || !filepath.IsAbs(r.Path) || !infos[i].IsDir() {
			return nil, fmt.Errorf("The workspace folder %s does not exist.", r.Name)
		}
	}
	for i := range roots {
		for j := range roots {
			if i != j && liesWithin(infos[i], real[j]) {
				return nil, fmt.Errorf("The workspace folders %s and %s overlap; pick folders that are not inside each other.", roots[i].Name, roots[j].Name)
			}
		}
	}
	return roots, nil
}

// liesWithin reports whether the link-free path p is dir or below it. It asks the file system, which knows better than
// the spelling where case does not matter or a folder has a short name as well.
func liesWithin(dir os.FileInfo, p string) bool {
	for {
		if info, err := os.Stat(p); err == nil && os.SameFile(dir, info) {
			return true
		}
		parent := filepath.Dir(p)
		if parent == p {
			return false
		}
		p = parent
	}
}

// WorkspacePath is a path the model gave, resolved.
type WorkspacePath struct {
	Root types.WorkspaceRoot
	// Rel is the path below Root, with slashes; "." for the root itself.
	Rel string
	Abs string
}

// String is the path with the name of its root first, as a session with several shows it.
func (p WorkspacePath) String() string {
	return path.Join(p.Root.Name, p.Rel)
}

// ResolveWorkspacePath finds the file or folder that p names in a session working in roots. Everything that takes a
// path from the model or the panel goes through it, so that they all mean the same file.
//
// With one root it is ResolveInside. With several, a relative path starts with the name of a root; one that does not
// is an error, never a guess, and ".." cannot lead from one root to another. An absolute path must be inside a root.
func ResolveWorkspacePath(roots []types.WorkspaceRoot, p string) (WorkspacePath, error) {
	switch len(roots) {
	case 0:
		return WorkspacePath{}, errNoWorkspace
	case 1:
		return resolveInRoot(roots[0], p, p)
	}

	if namesAbsolute(p) {
		// By name, one root may be inside another that has a link to it: the inner one is meant.
		var root types.WorkspaceRoot
		for _, r := range roots {
			if _, err := ResolveInsideByName(r.Path, p); err == nil && len(r.Path) > len(root.Path) {
				root = r
			}
		}
		if root.Path == "" {
			return WorkspacePath{}, fmt.Errorf("path escapes the workspace: %s", p)
		}
		return resolveInRoot(root, p, p)
	}

	// Not cleaned first: that would turn "api/../web/x", which leaves api, into a path in web.
	name, rest, _ := strings.Cut(trimHere(filepath.ToSlash(p)), "/")
	root, ok := types.FindRoot(roots, name)
	if !ok {
		return WorkspacePath{}, fmt.Errorf("%q does not start with the name of a workspace folder (%s)", p, types.RootNames(roots))
	}
	return resolveInRoot(root, trimHere(rest), p)
}

func resolveInRoot(root types.WorkspaceRoot, p, shown string) (WorkspacePath, error) {
	abs, err := resolveInside(root.Path, p, shown)
	if err != nil {
		return WorkspacePath{}, err
	}
	base, err := filepath.Abs(root.Path)
	if err != nil {
		return WorkspacePath{}, err
	}
	rel, err := filepath.Rel(base, abs)
	if err != nil {
		return WorkspacePath{}, err
	}
	return WorkspacePath{Root: root, Rel: filepath.ToSlash(rel), Abs: abs}, nil
}

// isWorkspaceTop reports whether p names no folder at all, which with several roots means all of them.
func isWorkspaceTop(p string) bool {
	return !namesAbsolute(p) && trimHere(filepath.ToSlash(p)) == ""
}

// trimHere cuts the leading parts of a relative path that stay where they are.
func trimHere(p string) string {
	for {
		part, rest, more := strings.Cut(p, "/")
		if part != "" && part != "." {
			return p
		}
		if !more {
			return ""
		}
		p = rest
	}
}
