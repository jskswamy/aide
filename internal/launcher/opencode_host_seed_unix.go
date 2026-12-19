//go:build unix

package launcher

import (
	"os/exec"
	"sync/atomic"
	"syscall"
	"time"
)

const opencodeHostCmdWaitDelay = 300 * time.Millisecond

func configureHostProcessGroup(cmd *exec.Cmd) func() {
	if cmd == nil {
		return func() {}
	}
	var timer atomic.Pointer[time.Timer]
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = opencodeHostCmdWaitDelay
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		pid := cmd.Process.Pid
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		t := time.AfterFunc(150*time.Millisecond, func() {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		})
		if prev := timer.Swap(t); prev != nil {
			prev.Stop()
		}
		return nil
	}
	return func() {
		if t := timer.Swap(nil); t != nil {
			t.Stop()
		}
	}
}

// runInProcessGroup executes cmd in an isolated process group and reaps any
// surviving background descendants (-pgid) via SIGTERM -> SIGKILL before returning.
func runInProcessGroup(cmd *exec.Cmd) error {
	stopKillTimer := configureHostProcessGroup(cmd)
	err := cmd.Run()
	stopKillTimer()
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
