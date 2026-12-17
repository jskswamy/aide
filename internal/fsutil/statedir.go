package fsutil

import (
	"errors"
	"os"
	"path/filepath"
)

const appName = "aide"

// StateDir returns aide's state directory for homeDir ($XDG_STATE_HOME/aide
// when XDG_STATE_HOME is an absolute path, else ~/.local/state/aide)
// without legacy-file fallback. Returns "" if no absolute directory can be
// resolved (e.g. HOME and XDG_STATE_HOME are unset or relative).
func StateDir(homeDir string) string {
	base := resolveBaseDir("XDG_STATE_HOME", homeDir, ".local", "state")
	if base == "" {
		return ""
	}
	return filepath.Join(base, appName)
}

// StatePath returns the state file name under aide's state directory for
// homeDir. When XDG_STATE_HOME moves the directory away from
// ~/.local/state but the file still exists only at the old location,
// the old path is returned, so setting the variable never orphans
// existing state; the file moves when the user moves it.
// Returns "" if StateDir(homeDir) cannot be resolved.
func StatePath(homeDir, name string) string {
	dir := StateDir(homeDir)
	if dir == "" {
		return ""
	}
	current := filepath.Join(dir, name)
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	if !filepath.IsAbs(homeDir) {
		return current
	}
	legacy := filepath.Join(homeDir, ".local", "state", appName, name)
	if current == legacy || exists(current) || !exists(legacy) {
		return current
	}
	return legacy
}

// CacheRoot returns aide's base cache directory for homeDir ($XDG_CACHE_HOME
// when XDG_CACHE_HOME is an absolute path, else ~/.cache). Returns "" if no
// absolute directory can be resolved.
func CacheRoot(homeDir string) string {
	return resolveBaseDir("XDG_CACHE_HOME", homeDir, ".cache")
}

func resolveBaseDir(xdgEnv, homeDir string, rel ...string) string {
	if xdg := os.Getenv(xdgEnv); filepath.IsAbs(xdg) {
		return xdg
	}
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	if !filepath.IsAbs(homeDir) {
		return ""
	}
	return filepath.Join(append([]string{homeDir}, rel...)...)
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
