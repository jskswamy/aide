//go:build !unix

package launcher

import (
	"os/exec"
	"time"
)

const opencodeHostCmdWaitDelay = 300 * time.Millisecond

func runInProcessGroup(cmd *exec.Cmd) error {
	if cmd != nil {
		cmd.WaitDelay = opencodeHostCmdWaitDelay
	}
	return cmd.Run()
}
