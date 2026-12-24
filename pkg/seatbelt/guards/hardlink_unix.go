//go:build unix

package guards

import (
	"os"
	"syscall"
)

// isRegularSingleLink reports whether path is a regular file (not a symlink or
// directory) with exactly one hardlink. Fails closed on stat errors so a
// symlink or hardlink masquerading as an exempt template stays protected.
func isRegularSingleLink(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Nlink == 1
}
