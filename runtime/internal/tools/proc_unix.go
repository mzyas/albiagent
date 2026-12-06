//go:build unix

package tools

import (
	"errors"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

func newShellCommand(cwd, command string, env []string) *exec.Cmd {
	cmd := exec.Command("/bin/sh", "-c", command) //nolint:noctx // an abort kills the whole process group; CommandContext would only kill the shell
	cmd.Dir = cwd
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd
}

func prepareDirectCommand(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

type managedProc struct {
	cmd *exec.Cmd
	mu  sync.Mutex
	pid int
}

func startManagedCmd(cmd *exec.Cmd) (*managedProc, error) {
	prepareDirectCommand(cmd)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	pid := 0
	if cmd.Process != nil {
		pid = cmd.Process.Pid
	}
	return &managedProc{cmd: cmd, pid: pid}, nil
}

// KillTree ends the command's process group: SIGTERM first, then SIGKILL for whatever is still in it
// after killGraceDelay. The group can outlive the command itself, and its members can ignore SIGTERM.
func (p *managedProc) KillTree() {
	p.mu.Lock()
	pid := p.pid
	p.mu.Unlock()

	if pid > 0 {
		if syscall.Kill(-pid, syscall.SIGTERM) == nil {
			for deadline := time.Now().Add(killGraceDelay); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
				if errors.Is(syscall.Kill(-pid, 0), syscall.ESRCH) {
					return
				}
			}
		}
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
	if p.cmd.Process != nil {
		_ = p.cmd.Process.Kill()
	}
}

func (p *managedProc) Close() {}
