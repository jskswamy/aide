//go:build unix

package usage

import (
	"os"
	"os/exec"
	"syscall"
	"time"
)

const (
	cmdWaitDelay          = 300 * time.Millisecond
	openReadNonBlockFlags = os.O_RDONLY | syscall.O_NONBLOCK
)

// configureProcessGroup puts cmd in its own process group so context
// cancellation kills both the direct binary and any wrapper descendants
// (e.g., Node/Bun grandchildren) without hanging on inherited stdio pipes.
func configureProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = cmdWaitDelay
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

// configureDetached starts cmd in a new session so a one-shot background
// refresher outlives a quickly exited interactive TUI parent.
func configureDetached(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
