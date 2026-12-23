//go:build !windows

package server

import (
	"io/fs"
	"path/filepath"
)

func filesystemRoots() []string { return []string{"/"} }

// isListedFolder reports whether e, found in dir, is a folder or a link to one, which only following it can tell.
func isListedFolder(dir string, e fs.DirEntry) bool {
	return e.IsDir() || (e.Type()&fs.ModeSymlink != 0 && isDirExists(filepath.Join(dir, e.Name())))
}
