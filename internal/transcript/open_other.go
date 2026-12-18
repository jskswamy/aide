//go:build !unix

package transcript

import (
	"os"
	"os/exec"
	"time"
)

const (
	// OpenReadNonBlockFlags is the read-only open flag on non-Unix platforms.
	OpenReadNonBlockFlags = os.O_RDONLY
	cmdWaitDelay          = 300 * time.Millisecond
)

func configureProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.WaitDelay = cmdWaitDelay
}

// RunInProcessGroup executes cmd with bounded WaitDelay on non-Unix platforms.
func RunInProcessGroup(cmd *exec.Cmd) error {
	configureProcessGroup(cmd)
	return cmd.Run()
}
