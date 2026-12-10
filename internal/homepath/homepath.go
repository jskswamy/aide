// Package homepath centralizes "~" / "$HOME" path conventions so that
// every package agrees on lone-tilde acceptance, trailing-slash semantics,
// and the fallback to os.UserHomeDir.
package homepath

import (
	"path/filepath"
	"strings"

	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/pkg/seatbelt"
)

// Expand replaces a leading "~" or "~/" in path with home.
//
// Trailing slashes are preserved by using string concatenation instead of
// filepath.Join (gitdir: prefix matching depends on this). When home is
// empty, os.UserHomeDir is consulted; if that fails, path is returned
// unchanged. Lone "~" expands to home; "~user" forms are not expanded.
func Expand(path, home string) string {
	return seatbelt.ExpandHome(path, home)
}

// Collapse rewrites occurrences of home in s with "~" (inverse of Expand).
// An empty home is a no-op so call sites need not branch.
func Collapse(s, home string) string {
	if home == "" {
		return s
	}
	return strings.ReplaceAll(s, home, "~")
}

// Tilde shows a path below home as ~/<rel>, as users write it; home
// itself and paths outside it are returned unchanged.
func Tilde(path, home string) string {
	if home == "" || !fsutil.IsUnderDir(path, home) || filepath.Clean(path) == filepath.Clean(home) {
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

// XDG is an XDG base dir: value (the variable's setting) when it is
// absolute, else home/def. The XDG spec says relative values are
// ignored.
func XDG(value, home, def string) string {
	if filepath.IsAbs(value) {
		return value
	}
	return filepath.Join(home, filepath.FromSlash(def))
}
