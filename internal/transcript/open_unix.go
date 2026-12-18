//go:build unix

package transcript

import (
	"os"
	"os/exec"
	"syscall"
	"time"
)

const (
	// OpenReadNonBlockFlags opens read-only files with O_NONBLOCK so FIFOs cannot
	// block callers before fstat verifies Mode().IsRegular().
	OpenReadNonBlockFlags = os.O_RDONLY | syscall.O_NONBLOCK
	cmdWaitDelay          = 300 * time.Millisecond
)

// configureProcessGroup puts cmd in its own process group so context
// cancellation kills both the direct binary and any wrapper descendants
// without hanging on inherited stdout pipes.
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
		pid := cmd.Process.Pid
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		time.AfterFunc(150*time.Millisecond, func() {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		})
		return nil
	}
}

// RunInProcessGroup executes cmd in an isolated process group and reaps any
// surviving background descendants (-pgid) via SIGTERM -> SIGKILL before returning.
func RunInProcessGroup(cmd *exec.Cmd) error {
	configureProcessGroup(cmd)
	err := cmd.Run()
	if cmd != nil && cmd.Process != nil && cmd.Process.Pid > 0 {
		pid := cmd.Process.Pid
		if syscall.Kill(-pid, 0) != syscall.ESRCH {
			_ = syscall.Kill(-pid, syscall.SIGTERM)
			deadline := time.Now().Add(200 * time.Millisecond)
			for time.Now().Before(deadline) {
				if syscall.Kill(-pid, 0) == syscall.ESRCH {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if syscall.Kill(-pid, 0) != syscall.ESRCH {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
		}
	}
	return err
}
