//go:build !unix

package usage

import (
	"os"
	"os/exec"
	"time"
)

const (
	cmdWaitDelay          = 300 * time.Millisecond
	openReadNonBlockFlags = os.O_RDONLY
)

func configureProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.WaitDelay = cmdWaitDelay
}

func configureDetached(_ *exec.Cmd) {}
