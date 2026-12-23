//go:build windows

package server

import (
	"io/fs"
	"syscall"

	"golang.org/x/sys/windows"
)

// filesystemRoots lists the drives by letter. Windows answers from its own table, without touching the drives.
func filesystemRoots() []string {
	mask, err := windows.GetLogicalDrives()
	if err != nil {
		return nil
	}
	var roots []string
	for i := range 26 {
		if mask&(1<<i) != 0 {
			roots = append(roots, string(rune('A'+i))+`:\`)
		}
	}
	return roots
}

// isListedFolder reports whether e is a folder or a link to one, and not one of Windows' own (both hidden and system),
// which Explorer does not show either. All of it was read with the listing: links are not followed, since one to a
// server that is gone can take a very long time.
func isListedFolder(_ string, e fs.DirEntry) bool {
	info, err := e.Info()
	if err != nil {
		return false
	}
	const protected = windows.FILE_ATTRIBUTE_HIDDEN | windows.FILE_ATTRIBUTE_SYSTEM
	data, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return ok && data.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 && data.FileAttributes&protected != protected
}
