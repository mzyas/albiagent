package types

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/mzyas/albiagent/runtime/internal/fsutil"
)

// WorkspaceRoot is one of the folders a session works in. The first one is the session's cwd.
type WorkspaceRoot struct {
	// Name is unique within the session, whatever the case. With several folders it is the first part of every path
	// the tools take and show.
	Name string `json:"name"`
	// Path is absolute.
	Path string `json:"path"`
}

// SingleRoot is the workspace of a session that works in one folder, or none if path is blank.
func SingleRoot(path string) []WorkspaceRoot {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	return NameRoots([]string{path})
}

// NameRoots names each folder after the last part of its path. One whose name an earlier folder has gets a number.
// The names are saved with the session: naming the same folders again later could give others.
func NameRoots(paths []string) []WorkspaceRoot {
	return nameRoots(make([]WorkspaceRoot, 0, len(paths)), paths, nil)
}

// AddRoots is roots, the folders a session has been working in, and after them those at paths. No folder gets a name in
// reserved, whatever the case: those are what the paths in the conversation may start with, so far without the name of a
// folder, and none of them may come to mean a file in another folder.
//
// Several folders keep their names. An only one is named anew, because no path has had its name in front yet.
func AddRoots(roots []WorkspaceRoot, paths, reserved []string) []WorkspaceRoot {
	if len(roots) == 1 && len(paths) > 0 {
		return nameRoots(nil, append(RootPaths(roots), paths...), reserved)
	}
	return nameRoots(slices.Clone(roots), paths, reserved)
}

func nameRoots(roots []WorkspaceRoot, paths, reserved []string) []WorkspaceRoot {
	for _, path := range paths {
		base := cleanRootName(filepath.Base(filepath.Clean(path)))
		name := base
		for n := 2; ; n++ {
			_, taken := FindRoot(roots, name)
			if !taken && !slices.ContainsFunc(reserved, func(r string) bool { return strings.EqualFold(r, name) }) {
				break
			}
			name = fmt.Sprintf("%s-%d", base, n)
		}
		roots = append(roots, WorkspaceRoot{Name: name, Path: path})
	}
	return roots
}

// RootsCwd is the path of the first folder, which is what everything that knows a single folder works in, or "".
func RootsCwd(roots []WorkspaceRoot) string {
	if len(roots) == 0 {
		return ""
	}
	return roots[0].Path
}

// RootPaths lists the paths of the folders, in order.
func RootPaths(roots []WorkspaceRoot) []string {
	paths := make([]string, len(roots))
	for i, r := range roots {
		paths[i] = r.Path
	}
	return paths
}

// SameRoots reports whether two sessions with these folders would work in the same ones, under the same names if they
// have several.
func SameRoots(a, b []WorkspaceRoot) bool {
	return slices.EqualFunc(a, b, func(x, y WorkspaceRoot) bool {
		return fsutil.SameDir(x.Path, y.Path) && (len(a) == 1 || strings.EqualFold(x.Name, y.Name))
	})
}

// AddsRoots reports whether more is all of roots, as SameRoots has it, and further folders after them.
func AddsRoots(roots, more []WorkspaceRoot) bool {
	return len(roots) > 0 && len(more) > len(roots) && SameRoots(roots, more[:len(roots)])
}

// SameFolders reports whether the folders at paths are those of roots: all of them and no others, in any order.
func SameFolders(roots []WorkspaceRoot, paths []string) bool {
	return len(paths) == len(roots) && !slices.ContainsFunc(roots, func(r WorkspaceRoot) bool {
		return !fsutil.ContainsDir(paths, r.Path)
	})
}

// FindRoot looks a folder up by its name, whatever the case.
func FindRoot(roots []WorkspaceRoot, name string) (WorkspaceRoot, bool) {
	for _, r := range roots {
		if strings.EqualFold(r.Name, name) {
			return r, true
		}
	}
	return WorkspaceRoot{}, false
}

// RootNames lists the names of the folders, for a message.
func RootNames(roots []WorkspaceRoot) string {
	names := make([]string, len(roots))
	for i, r := range roots {
		names[i] = r.Name
	}
	return strings.Join(names, ", ")
}

// ListRoots lists the paths of the folders, for a message. With several, the paths in the conversation start with a
// folder's name; where that is not the last part of its path, it is given as well.
func ListRoots(roots []WorkspaceRoot) string {
	paths := RootPaths(roots)
	for i, r := range roots {
		if len(roots) > 1 && r.Name != filepath.Base(r.Path) {
			paths[i] += fmt.Sprintf(" (%s)", r.Name)
		}
	}
	return strings.Join(paths, ", ")
}

// CheckRoots reports what makes roots unusable as the folders of one session, judging by names and spelling alone.
// It is for roots that were saved: the names come back as they are, so each must still be one that NameRoots gives.
func CheckRoots(roots []WorkspaceRoot) error {
	for i, r := range roots {
		if r.Name != cleanRootName(r.Name) {
			return fmt.Errorf("workspace folder %d has an invalid name", i+1)
		}
		if strings.TrimSpace(r.Path) == "" {
			return fmt.Errorf("workspace folder %q has no path", r.Name)
		}
		if _, taken := FindRoot(roots[:i], r.Name); taken {
			return fmt.Errorf("two workspace folders are named %q", r.Name)
		}
		for _, earlier := range roots[:i] {
			if fsutil.SameDir(earlier.Path, r.Path) {
				return fmt.Errorf("workspace folders %q and %q are the same", earlier.Name, r.Name)
			}
		}
	}
	return nil
}

// cleanRootName makes name usable as the first part of a relative path, on one line of a prompt.
func cleanRootName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune(`/\:`, r) {
			return '_'
		}
		return r
	}, strings.ToValidUTF8(name, "_"))
	if trimmed := strings.TrimSpace(name); trimmed == "" || trimmed == "." || trimmed == ".." {
		return "_"
	}
	return name
}
