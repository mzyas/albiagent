package tools

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// maxLinkHops bounds how many links resolving one path may follow, so that a cycle ends in an error.
const maxLinkHops = 40

// ResolveInside resolves path p relative to cwd and rejects a target outside cwd, whether p names one
// outright or reaches it through a link. It returns the path as named, not the link-free one.
func ResolveInside(cwd, p string) (string, error) {
	return resolveInside(cwd, p, p)
}

// resolveInside is ResolveInside with errors that call the path shown.
func resolveInside(cwd, p, shown string) (string, error) {
	target, err := resolveInsideByName(cwd, p, shown)
	if err != nil {
		return "", err
	}
	root, err := filepath.Abs(cwd)
	if err != nil {
		return "", err
	}
	realRoot, err := ResolveLinks(root)
	if err == nil {
		var realTarget string
		if realTarget, err = ResolveLinks(target); err == nil && !isInside(realRoot, realTarget) {
			return "", fmt.Errorf("path escapes the workspace through a link: %s", shown)
		}
	}
	if err != nil {
		return "", fmt.Errorf("cannot check that %s stays inside the workspace: %w", shown, err)
	}
	return target, nil
}

// ResolveInsideByName is ResolveInside judging by the path alone, without looking for links. It is
// only for callers that never open what the path leads to, such as a git pathspec naming a link.
func ResolveInsideByName(cwd, p string) (string, error) {
	return resolveInsideByName(cwd, p, p)
}

func resolveInsideByName(cwd, p, shown string) (string, error) {
	root, err := filepath.Abs(cwd)
	if err != nil {
		return "", err
	}
	var target string
	if namesAbsolute(p) {
		target, err = filepath.Abs(p)
		if err != nil {
			return "", fmt.Errorf("path escapes the workspace: %s", shown)
		}
	} else {
		target = filepath.Clean(filepath.Join(root, p))
	}
	if !isInside(root, target) {
		return "", fmt.Errorf("path escapes the workspace: %s", shown)
	}
	return target, nil
}

func isInside(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// namesAbsolute reports whether p is not relative to the workspace, by the rules of any platform.
func namesAbsolute(p string) bool {
	return filepath.IsAbs(p) || hasWinDrivePrefix(p) || strings.HasPrefix(p, `\`) || strings.HasPrefix(p, `/`)
}

func hasWinDrivePrefix(p string) bool {
	if len(p) < 2 {
		return false
	}
	c := p[0]
	return ((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) && p[1] == ':'
}

// ResolveLinks returns where the absolute path p really leads, following every symbolic link and, on
// Windows, junction on the way. A part that does not exist yet is kept as written, which places a file
// that is about to be created, and the target of a dangling link, where they would end up.
// filepath.EvalSymlinks can do neither: it fails on a missing path and does not follow junctions.
func ResolveLinks(p string) (string, error) {
	volume := filepath.VolumeName(p)
	resolved := volume + string(filepath.Separator)
	rest := pathParts(p[len(volume):])
	hops := 0
	for len(rest) > 0 {
		part := rest[0]
		rest = rest[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			resolved = filepath.Dir(resolved)
			continue
		}
		next := filepath.Join(resolved, part)
		info, err := os.Lstat(next)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return filepath.Join(append([]string{next}, rest...)...), nil
		}
		if err != nil {
			return "", err
		}
		// A junction shows up as an irregular file rather than as a symlink.
		if info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) == 0 {
			resolved = next
			continue
		}
		dest, err := os.Readlink(next)
		if err != nil {
			if info.Mode()&fs.ModeSymlink != 0 {
				return "", err
			}
			resolved = next // another kind of reparse point, such as a cloud placeholder: nothing to follow
			continue
		}
		if hops++; hops > maxLinkHops {
			return "", fmt.Errorf("too many levels of links: %s", p)
		}
		volume := filepath.VolumeName(dest)
		switch {
		case filepath.IsAbs(dest):
			resolved = volume + string(filepath.Separator)
			dest = dest[len(volume):]
		case dest != "" && os.IsPathSeparator(dest[0]): // Windows: from the root of the link's own drive
			resolved = filepath.VolumeName(resolved) + string(filepath.Separator)
		}
		// Not cleaned first: ".." after a link applies to where the link leads, not to its name.
		rest = append(pathParts(dest), rest...)
	}
	return resolved, nil
}

func pathParts(p string) []string {
	return strings.Split(filepath.ToSlash(p), "/")
}
