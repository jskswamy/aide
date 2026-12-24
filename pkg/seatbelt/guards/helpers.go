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

// EnvOverridePath returns the env var value if set and non-empty, otherwise the
// home-relative default path resolved via ctx.HomePath.
func EnvOverridePath(ctx *seatbelt.Context, envKey, defaultPath string) string {
	if val, ok := ctx.EnvLookup(envKey); ok && val != "" {
		return val
	}
	return ctx.HomePath(defaultPath)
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
// path if resolution fails. Thin wrapper over fsutil.ResolveOrSelf so
// the symlink-resolution contract has one implementation in the repo.
func ResolveSymlink(path string) string {
	return seatbelt.ResolveOrSelf(path)
}

func pathVariants(p string) []string {
	if p == "" {
		return nil
	}
	clean := filepath.Clean(p)
	nearest := seatbelt.ResolveNearest(clean)
	resolved := seatbelt.ResolveOrSelf(clean)
	out := []string{clean}
	if nearest != clean {
		out = append(out, nearest)
	}
	if resolved != clean && resolved != nearest {
		out = append(out, resolved)
	}
	return out
}

// isLeafSymlink reports whether path itself (with any trailing slash stripped
// so POSIX lstat does not dereference the leaf) is a symlink.
func isLeafSymlink(path string) bool {
	info, err := os.Lstat(filepath.Clean(path))
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

// addProtected records pathVariants(p) in result.Protected and emits
// corresponding DenyDir or DenyFile rules once per unique variant.
// Directory symlink targets always emit DenyDir (subpath) so children stay denied.
func addProtected(result *seatbelt.GuardResult, seen map[string]bool, p string, isDir bool) {
	for _, v := range pathVariants(p) {
		if seen[v] {
			continue
		}
		seen[v] = true
		result.Protected = append(result.Protected, v)
		if isDir || dirExists(v) {
			result.Rules = append(result.Rules, DenyDir(v)...)
		} else {
			result.Rules = append(result.Rules, DenyFile(v)...)
		}
	}
}
