package tools

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

// WorkspacePath is a path the model gave, resolved.
type WorkspacePath struct {
	Root types.WorkspaceRoot
	// Rel is the path below Root, with slashes; "." for the root itself.
	Rel string
	Abs string
}

// ShownIn is the path as results call it in a session working in roots: with the name of its root first if there are
// several.
func (p WorkspacePath) ShownIn(roots []types.WorkspaceRoot) string {
	if len(roots) > 1 {
		return path.Join(p.Root.Name, p.Rel)
	}
	return p.Rel
}

// ResolveWorkspacePath finds the file or folder that p names in a session working in roots. Everything that takes a
// path from the model or the panel goes through it or FindWorkspaceRoot, so that they all mean the same file.
//
// With one root it is ResolveInside. With several, a relative path starts with the name of a root; one that does not
// is an error, never a guess, and ".." cannot lead from one root to another. An absolute path must be inside a root.
func ResolveWorkspacePath(roots []types.WorkspaceRoot, p string) (WorkspacePath, error) {
	root, rest, err := FindWorkspaceRoot(roots, p)
	if err != nil {
		return WorkspacePath{}, err
	}
	abs, err := resolveInside(root.Path, rest, p)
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

// FindWorkspaceRoot is the part of ResolveWorkspacePath that finds the root p is in, and what p names there. Whether that
// stays inside the root is not checked: rest still has to go through ResolveInside.
func FindWorkspaceRoot(roots []types.WorkspaceRoot, p string) (root types.WorkspaceRoot, rest string, err error) {
	switch len(roots) {
	case 0:
		return types.WorkspaceRoot{}, "", errNoWorkspace
	case 1:
		return roots[0], p, nil
	}

	if namesAbsolute(p) {
		// By name, one root may be inside another that has a link to it: the inner one is meant.
		for _, r := range roots {
			if _, err := ResolveInsideByName(r.Path, p); err == nil && len(r.Path) > len(root.Path) {
				root = r
			}
		}
		if root.Path == "" {
			return types.WorkspaceRoot{}, "", fmt.Errorf("path escapes the workspace: %s", p)
		}
		return root, p, nil
	}

	// Not cleaned first: that would turn "api/../web/x", which leaves api, into a path in web.
	name, rest, _ := strings.Cut(trimHere(filepath.ToSlash(p)), "/")
	root, ok := types.FindRoot(roots, name)
	if !ok {
		return types.WorkspaceRoot{}, "", fmt.Errorf("%q does not start with the name of a workspace folder (%s)", p, types.RootNames(roots))
	}
	return root, trimHere(rest), nil
}

// meansAllRoots reports whether p names none of several roots, which means all of them.
func meansAllRoots(roots []types.WorkspaceRoot, p string) bool {
	return len(roots) > 1 && !namesAbsolute(p) && trimHere(filepath.ToSlash(p)) == ""
}

// trimHere cuts the leading parts of a relative path that stay where they are.
func trimHere(p string) string {
	for p != "" {
		part, rest, _ := strings.Cut(p, "/")
		if part != "" && part != "." {
			break
		}
		p = rest
	}
	return p
}
