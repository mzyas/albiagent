//go:build !windows

package snapshot

import "os/exec"

func hideCmdWindow(_ *exec.Cmd) {}
