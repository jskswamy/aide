package fsutil

import (
	"os"
	"path/filepath"
	"strings"
)

// RuntimeBaseDir returns the base directory for ephemeral runtime files:
// $XDG_RUNTIME_DIR when it names an existing absolute directory (resolving
// symlinked leaves for Seatbelt/path-guard consistency), otherwise os.TempDir().
func RuntimeBaseDir() string {
	return runtimeBaseDir(os.Getenv("XDG_RUNTIME_DIR"))
}

func runtimeBaseDir(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !filepath.IsAbs(trimmed) {
		return os.TempDir()
	}
	cleaned := filepath.Clean(trimmed)
	info, err := os.Stat(cleaned)
	if err != nil || !info.IsDir() {
		return os.TempDir()
	}
	if linfo, lerr := os.Lstat(cleaned); lerr == nil && linfo.Mode()&os.ModeSymlink != 0 {
		resolved, rerr := filepath.EvalSymlinks(cleaned)
		if rerr != nil || !filepath.IsAbs(resolved) {
			return os.TempDir()
		}
		rinfo, serr := os.Stat(resolved)
		if serr != nil || !rinfo.IsDir() {
			return os.TempDir()
		}
		return resolved
	}
	return cleaned
}
