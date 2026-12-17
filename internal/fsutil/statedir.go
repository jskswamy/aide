package fsutil

import (
	"errors"
	"os"
	"path/filepath"
)

const appName = "aide"

// StateDir returns aide's state directory for homeDir ($XDG_STATE_HOME/aide
// when XDG_STATE_HOME is an absolute path, else ~/.local/state/aide)
// without legacy-file fallback.
func StateDir(homeDir string) string {
	return filepath.Join(XDG(os.Getenv("XDG_STATE_HOME"), homeDir, ".local/state"), appName)
}

// StatePath returns the state file name under aide's state directory for
// homeDir. When XDG_STATE_HOME moves the directory away from
// ~/.local/state but the file still exists only at the old location,
// the old path is returned, so setting the variable never orphans
// existing state; the file moves when the user moves it.
func StatePath(homeDir, name string) string {
	legacy := filepath.Join(homeDir, ".local", "state", appName, name)
	current := filepath.Join(StateDir(homeDir), name)
	if current == legacy || exists(current) || !exists(legacy) {
		return current
	}
	return legacy
}

// CacheRoot returns aide's base cache directory for homeDir ($XDG_CACHE_HOME
// when XDG_CACHE_HOME is an absolute path, else ~/.cache).
func CacheRoot(homeDir string) string {
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	if homeDir == "" {
		if xdg := os.Getenv("XDG_CACHE_HOME"); filepath.IsAbs(xdg) {
			return xdg
		}
		return ""
	}
	return XDG(os.Getenv("XDG_CACHE_HOME"), homeDir, ".cache")
}

// DiagnoseDir returns aide's diagnostic report directory
// ($XDG_CACHE_HOME/aide/diagnose when XDG_CACHE_HOME is an absolute path, else
// ~/.cache/aide/diagnose).
func DiagnoseDir(homeDir string) string {
	root := CacheRoot(homeDir)
	if root == "" {
		return ""
	}
	return filepath.Join(root, appName, "diagnose")
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return !errors.Is(err, os.ErrNotExist)
}
