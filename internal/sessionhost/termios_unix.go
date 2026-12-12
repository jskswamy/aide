//go:build darwin || linux

package sessionhost

import "golang.org/x/sys/unix"

func ptyEchoEnabled(fd int) bool {
	if fd < 0 {
		return false
	}
	t, err := unix.IoctlGetTermios(fd, termiosGetReq)
	if err != nil || t == nil {
		return false
	}
	return t.Lflag&unix.ECHO != 0
}
