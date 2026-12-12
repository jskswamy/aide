//go:build linux

package sessionhost

import "golang.org/x/sys/unix"

const termiosGetReq = unix.TCGETS
