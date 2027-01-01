//go:build unix

package harness

import (
	"fmt"
	"os"
	"syscall"
)

// openRootRegularNonBlocking opens name inside root with O_NONBLOCK and
// verifies via Lstat, fstat, and os.SameFile that it is a non-symlink regular
// file. os.Root.OpenFile resolves in-root symlinks before openat and ignores
// platform-specific O_NOFOLLOW, so the Lstat + SameFile check is required to
// reject intra-root symlinks while O_NONBLOCK prevents FIFO stalls on TOCTOU
// swaps.
func openRootRegularNonBlocking(root *os.Root, name string) (*os.File, error) {
	linfo, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !linfo.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file: %s", name)
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() || !os.SameFile(linfo, info) {
		_ = f.Close()
		return nil, fmt.Errorf("not a regular file: %s", name)
	}
	return f, nil
}
