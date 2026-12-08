//go:build !windows && !darwin

package server

import "os/exec"

func openHTMLInSystemBrowser(absPath string) error {
	//nolint:noctx // browser launch is fire-and-forget and must outlive the HTTP request
	return startDetachedCmd(exec.Command("xdg-open", fileURLFromPath(absPath)))
}
