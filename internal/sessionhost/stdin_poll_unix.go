//go:build unix

package sessionhost

import (
	"context"
	"math"
	"os"

	"golang.org/x/sys/unix"
)

// pollStdinReady blocks until f is readable (or EOF/error) or ctx is cancelled,
// without allocating any pipe/epoll/kqueue file descriptors that could be
// inherited by child processes on Linux.
func pollStdinReady(ctx context.Context, f *os.File) bool {
	fd := f.Fd()
	if fd > math.MaxInt32 {
		return true
	}
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	for {
		if ctx.Err() != nil {
			return false
		}
		n, err := unix.Poll(fds, 50)
		if err == unix.EINTR {
			continue
		}
		if err != nil || n > 0 {
			return ctx.Err() == nil
		}
	}
}
