//go:build darwin

package sessionhost

import "golang.org/x/sys/unix"

const termiosGetReq = unix.TIOCGETA
