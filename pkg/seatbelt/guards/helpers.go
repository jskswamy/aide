package guards

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/jskswamy/aide/pkg/seatbelt"
)

// DenyDir denies read+write to a directory tree using (subpath ...).
func DenyDir(path string) []seatbelt.Rule {
	if _, ok := seatbelt.QuoteSBPL(path); !ok {
		return nil
	}
	return []seatbelt.Rule{
		seatbelt.DenySubpath(path, "file-read-data"),
		seatbelt.DenySubpath(path, "file-write*"),
	}
}

// DenyFile denies read+write to a single file using (literal ...).
func DenyFile(path string) []seatbelt.Rule {
	if _, ok := seatbelt.QuoteSBPL(path); !ok {
		return nil
	}
	return []seatbelt.Rule{
		seatbelt.DenyLiteral(path, "file-read-data"),
		seatbelt.DenyLiteral(path, "file-write*"),
	}
}

// AllowReadFile allows reading a single file using (literal ...).
func AllowReadFile(path string) seatbelt.Rule {
	return seatbelt.AllowLiteral(path, "file-read*")
}

// SplitColonPaths splits a colon-separated path string, skipping empty segments.
func SplitColonPaths(s string) []string {
	parts := strings.Split(s, ":")
	var result []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			result = append(result, p)
		}
	}
	return result
}

// dirExists returns true if path exists and is a directory.
func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// pathExists returns true if path exists (file or directory).
func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// ResolveSymlink resolves symlinks in a path, returning the original
// path if resolution fails. Thin wrapper over seatbelt.ResolveOrSelf so
// the symlink-resolution contract has one implementation in the repo.
func ResolveSymlink(path string) string {
	return seatbelt.ResolveOrSelf(path)
}

// isWithinBase reports whether target is equal to or a descendant of base.
func isWithinBase(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// isBrokenSymlink reports whether path is a symlink whose target cannot be
// resolved (dangling or symlink loop).
func isBrokenSymlink(path string) bool {
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return false
	}
	_, err = filepath.EvalSymlinks(path)
	return err != nil
}
