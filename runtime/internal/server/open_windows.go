//go:build windows

package server

import "os/exec"

func openHTMLInSystemBrowser(absPath string) error {
	//nolint:noctx // browser launch is fire-and-forget and must outlive the HTTP request
	cmd := exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", fileURLFromPath(absPath))
	hideCmdWindow(cmd)
	return startDetachedCmd(cmd)
}
