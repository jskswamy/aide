//go:build !unix

package guards

import "os"

// isRegularSingleLink reports whether path is a regular file (not a symlink or
// directory). Hardlink count checks are enforced on Unix builds only.
func isRegularSingleLink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}
