//go:build unix

package agentquery

import (
	"os/exec"
	"syscall"
	"time"
)

const reapGracePeriod = 500 * time.Millisecond

func configureProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// reapProcessGroup sends SIGTERM to -pgid, waits up to reapGracePeriod for
// waitDone and any surviving descendants in the process group, and escalates
// to SIGKILL on -pgid so grandchildren holding stdout open or ignoring SIGTERM
// are always reaped before Ask() returns.
func reapProcessGroup(pid int, waitDone <-chan struct{}) {
	if pid <= 0 {
		return
	}
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	deadline := time.Now().Add(reapGracePeriod)
	select {
	case <-waitDone:
	case <-time.After(reapGracePeriod):
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		<-waitDone
		return
	}
	// Direct child exited, but orphaned descendants in -pid may still be alive.
	for time.Now().Before(deadline) {
		if err := syscall.Kill(-pid, 0); err == syscall.ESRCH {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err := syscall.Kill(-pid, 0); err != syscall.ESRCH {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
}
