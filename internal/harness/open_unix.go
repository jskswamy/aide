//go:build unix

package harness

import (
	"fmt"
	"os"
	"syscall"
)

// openRootRegularNonBlocking opens name inside root with O_NONBLOCK and
// O_NOFOLLOW, and verifies via fstat on the open descriptor that it is a
// regular file. This prevents a compromised agent from swapping a log or
// history file for a symlink or FIFO and hanging or redirecting the host.
func openRootRegularNonBlocking(root *os.Root, name string) (*os.File, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("not a regular file: %s", name)
	}
	return f, nil
}
