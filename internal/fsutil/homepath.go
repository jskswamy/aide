package fsutil

import (
	"os"
	"os/user"
	"path/filepath"
	"strings"

	"github.com/jskswamy/aide/pkg/seatbelt"
)

// ExpandHome replaces a leading "~" or "~/" in path with home.
//
// Trailing slashes are preserved by using string concatenation instead of
// filepath.Join (gitdir: prefix matching depends on this). When home is
// empty, os.UserHomeDir is consulted; if that fails, path is returned
// unchanged. Lone "~" expands to home; "~user" forms are not expanded.
func ExpandHome(path, home string) string {
	return seatbelt.ExpandHome(path, home)
}

// CollapseHome rewrites occurrences of home in s with "~" (inverse of ExpandHome).
// An empty home is a no-op so call sites need not branch.
func CollapseHome(s, home string) string {
	if home == "" {
		return s
	}
	return strings.ReplaceAll(s, home, "~")
}

// Tilde shows a path below home as ~/<rel>, as users write it; home
// itself and paths outside it are returned unchanged.
func Tilde(path, home string) string {
	if home == "" || !IsUnderDir(path, home) || filepath.Clean(path) == filepath.Clean(home) {
		return path
	}
	if rel, err := filepath.Rel(home, path); err == nil {
		return "~/" + filepath.ToSlash(rel)
	}
	return path
}

// TildeSlice applies Tilde to each path in paths, returning a new slice.
func TildeSlice(paths []string, home string) []string {
	if len(paths) == 0 {
		return paths
	}
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = Tilde(p, home)
	}
	return out
}

// XDG is an XDG base dir: cleaned value (the variable's setting) when it
// contains no NUL/CR/LF bytes and is absolute after trimming whitespace, else
// cleaned home/def. Returns "" when value is unset/relative/malformed and home
// is not an absolute path or contains NUL/CR/LF bytes. The XDG spec says
// relative values are ignored.
func XDG(value, home, def string) string {
	if !strings.ContainsAny(value, "\x00\r\n") {
		if v := strings.TrimSpace(value); filepath.IsAbs(v) {
			return filepath.Clean(v)
		}
	}
	if strings.ContainsAny(home, "\x00\r\n") {
		return ""
	}
	h := strings.TrimSpace(home)
	if !filepath.IsAbs(h) {
		return ""
	}
	return filepath.Join(filepath.Clean(h), filepath.FromSlash(def))
}

func passwdHome() (string, error) {
	u, err := user.Current()
	if err != nil {
		return "", err
	}
	return u.HomeDir, nil
}

// ConfigHome returns the base config directory: an absolute $XDG_CONFIG_HOME,
// else ~/.config on all platforms (including macOS, where CLI tools
// conventionally use ~/.config), or "" when no absolute root can be resolved.
func ConfigHome() string {
	return ConfigHomeFrom(os.Getenv("XDG_CONFIG_HOME"), os.Getenv("HOME"), os.UserHomeDir, passwdHome)
}

// ConfigHomeFrom resolves the base config directory from explicit inputs and
// resolver functions, returning "" when no absolute root can be resolved.
func ConfigHomeFrom(xdgConfigHome, envHome string, homeFn, passwdHomeFn func() (string, error)) string {
	return xdgHomeFrom(xdgConfigHome, envHome, homeFn, passwdHomeFn, ".config")
}

// DataHome returns the base data directory: an absolute $XDG_DATA_HOME,
// else ~/.local/share, or "" when no absolute root can be resolved.
func DataHome() string {
	return DataHomeFrom(os.Getenv("XDG_DATA_HOME"), os.Getenv("HOME"), os.UserHomeDir, passwdHome)
}

// DataHomeFrom resolves the base data directory from explicit inputs and
// resolver functions, returning "" when no absolute root can be resolved.
func DataHomeFrom(xdgDataHome, envHome string, homeFn, passwdHomeFn func() (string, error)) string {
	return xdgHomeFrom(xdgDataHome, envHome, homeFn, passwdHomeFn, ".local", "share")
}

func xdgHomeFrom(xdgVal, envHome string, homeFn, passwdHomeFn func() (string, error), rel ...string) string {
	def := filepath.Join(rel...)
	if dir := XDG(xdgVal, "", def); dir != "" {
		return dir
	}
	for _, resolve := range []func() (string, error){
		homeFn,
		func() (string, error) { return envHome, nil },
		passwdHomeFn,
	} {
		if resolve == nil {
			continue
		}
		if home, err := resolve(); err == nil {
			if dir := XDG("", home, def); dir != "" {
				return dir
			}
		}
	}
	return ""
}
