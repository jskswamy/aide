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

// pathVariants returns the cleaned path plus its nearest-ancestor and
// symlink-resolved variants so deny rules cover both literal and
// kernel-resolved paths (including symlinked parent directories and leaf
// symlink targets).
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

type optOutLevel uint8

const (
	optOutNone optOutLevel = iota
	optOutReadOnly
	optOutReadWrite
)

// canonicalizeOptOutPath cleans p and resolves symlinked ancestors of
// filepath.Dir(clean) without following a leaf symlink. This lets symlinked
// parent paths (such as /tmp vs /private/tmp on macOS) match symmetrically
// without allowing a leaf symlink in ExtraReadable/ExtraWritable to opt out
// an unrelated resolved target.
func canonicalizeOptOutPath(p string) string {
	if p == "" {
		return ""
	}
	clean := filepath.Clean(p)
	if !filepath.IsAbs(clean) {
		return ""
	}
	if filepath.Dir(clean) == clean {
		return clean
	}
	return filepath.Join(seatbelt.ResolveNearest(filepath.Dir(clean)), filepath.Base(clean))
}

// optOutMatcher tracks parent-canonicalized ExtraReadable and ExtraWritable
// entries using two exact-match maps (files and dirs). Subtree patterns
// (trailing "/" or "/**") are stripped before canonicalization and recorded
// only in dirs so ".env/" cannot opt out a regular ".env" file.
type optOutMatcher struct {
	files map[string]optOutLevel
	dirs  map[string]optOutLevel
}

func newOptOutMatcher(ctx *seatbelt.Context) optOutMatcher {
	m := optOutMatcher{}
	if ctx == nil {
		return m
	}
	m.addAll(ctx.ExtraReadable, optOutReadOnly)
	m.addAll(ctx.ExtraWritable, optOutReadWrite)
	return m
}

func (m *optOutMatcher) addAll(paths []string, lvl optOutLevel) {
	if len(paths) == 0 {
		return
	}
	if m.dirs == nil {
		m.dirs = make(map[string]optOutLevel, len(paths))
	}
	for _, raw := range paths {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		if base, isSubtree := seatbelt.SplitSubtreePath(raw); isSubtree {
			if canon := canonicalizeOptOutPath(base); canon != "" {
				setMaxOptOut(m.dirs, canon, lvl)
			}
			continue
		}
		canon := canonicalizeOptOutPath(raw)
		if canon == "" {
			continue
		}
		if m.files == nil {
			m.files = make(map[string]optOutLevel, len(paths))
		}
		setMaxOptOut(m.files, canon, lvl)
		setMaxOptOut(m.dirs, canon, lvl)
	}
}

func setMaxOptOut(dst map[string]optOutLevel, key string, lvl optOutLevel) {
	if lvl > dst[key] {
		dst[key] = lvl
	}
}

func (m optOutMatcher) match(path string, isDir bool) optOutLevel {
	canon := canonicalizeOptOutPath(path)
	if canon == "" {
		return optOutNone
	}
	if isDir {
		return m.dirs[canon]
	}
	return m.files[canon]
}

// writeOnlyDenyRule returns a Seatbelt file-write* deny rule (subpath for dirs,
// literal for files). Callers must still record path in WriteProtected so
// validateSeatbeltDenyTargets fails closed when QuoteSBPL returns an empty Rule.
func writeOnlyDenyRule(path string, isDir bool) seatbelt.Rule {
	if isDir {
		return seatbelt.DenySubpath(path, "file-write*")
	}
	return seatbelt.DenyLiteral(path, "file-write*")
}

// isLeafSymlink reports whether path itself (with any trailing slash stripped
// so POSIX lstat does not dereference the leaf) is a symlink.
func isLeafSymlink(path string) bool {
	info, err := os.Lstat(filepath.Clean(path))
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

// addProtected records pathVariants(p) in result.Protected and emits
// corresponding DenyDir or DenyFile rules once per unique variant.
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

// addWriteProtected records pathVariants(p) in result.WriteProtected and emits
// corresponding file-write* deny rules once per unique variant.
func addWriteProtected(result *seatbelt.GuardResult, seen map[string]bool, p string, isDir bool) {
	for _, v := range pathVariants(p) {
		if seen[v] {
			continue
		}
		seen[v] = true
		result.WriteProtected = append(result.WriteProtected, v)
		if rule := writeOnlyDenyRule(v, isDir); rule.String() != "" {
			result.Rules = append(result.Rules, rule)
		}
	}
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
