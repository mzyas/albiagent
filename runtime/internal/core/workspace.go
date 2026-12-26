package core

import (
	"fmt"
	"runtime"
	"slices"
	"strings"

	"github.com/mzyas/albiagent/runtime/internal/types"
)

// DescribeWorkspace is a prompt about the workspace: the folders, then what to do in them, with %s standing for them.
func DescribeWorkspace(label string, roots []types.WorkspaceRoot, use string) string {
	if len(roots) > 1 {
		return describeFolders(roots) + " " + fmt.Sprintf(use, "these folders")
	}
	return fmt.Sprintf("%s: %s (platform: %s). ", label, types.RootsCwd(roots), runtime.GOOS) + fmt.Sprintf(use, "this directory")
}

// describeFolders tells the model which folders a session works in and how paths name them. It is for a session with
// several; the prompts for one folder just give its path.
func describeFolders(roots []types.WorkspaceRoot) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Workspace folders (platform: %s):\n", runtime.GOOS)
	for _, r := range roots {
		fmt.Fprintf(&b, "- %s: %s\n", r.Name, r.Path)
	}
	fmt.Fprintf(&b, "Paths that workspace tools take and return start with the name of one of these folders, such as `%s/README.md`.", roots[0].Name)
	// True of every session, however it got its folders, so nobody has to remember which ones were added.
	fmt.Fprintf(&b, " Folders can be added during a conversation: a relative path from earlier in it that starts with none of these names is in `%s`.", roots[0].Name)
	return b.String()
}

// Cwd returns the first of the session's folders, or "" when it has none.
func (s *Session) Cwd() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return types.RootsCwd(s.roots)
}

// Roots returns the folders the session works in.
func (s *Session) Roots() []types.WorkspaceRoot {
	_, roots := s.workspace()
	return roots
}

// workspace is Cwd and Roots at one moment. The list is the caller's own.
func (s *Session) workspace() (cwd string, roots []types.WorkspaceRoot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return types.RootsCwd(s.roots), slices.Clone(s.roots)
}
