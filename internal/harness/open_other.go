//go:build !unix

package harness

import (
	"fmt"
	"os"
)

func openRootRegularNonBlocking(root *os.Root, name string) (*os.File, error) {
	linfo, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !linfo.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file: %s", name)
	}
	f, err := root.Open(name)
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
