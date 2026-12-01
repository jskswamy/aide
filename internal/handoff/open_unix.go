//go:build unix

package handoff

import (
	"os"
	"syscall"
)

const openReadNonBlockFlags = os.O_RDONLY | syscall.O_NONBLOCK
