//go:build !unix

package agentquery

import (
	"os"
	"os/exec"
	"time"
)

const reapGracePeriod = 500 * time.Millisecond

func configureProcessGroup(_ *exec.Cmd) {}

func reapProcessGroup(pid int, waitDone <-chan struct{}) {
	if pid <= 0 {
		return
	}
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
	}
	select {
	case <-waitDone:
	case <-time.After(reapGracePeriod):
	}
}
