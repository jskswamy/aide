package seatbelt

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// SplitSubtreePath reports whether p is an explicit directory-subtree
// pattern (ending in "/**", "/**/", or a trailing "/" on a non-root path)
// and returns its cleaned directory base. Bare "/" and "/**" return ("", false).
func SplitSubtreePath(p string) (string, bool) {
	if p == "" {
		return "", false
	}
	hasTrailingSlash := len(p) > 1 && strings.HasSuffix(p, "/")
	trimmed := strings.TrimRight(p, "/")
	if trimmed == "" {
		return "", false
	}
	if base, ok := strings.CutSuffix(trimmed, "/**"); ok {
		if strings.TrimRight(base, "/") == "" {
			return "", false
		}
		return filepath.Clean(base), true
	}
	if hasTrailingSlash {
		return filepath.Clean(trimmed), true
	}
	return "", false
}

// QuoteSBPL validates and formats s as a double-quoted Seatbelt SBPL string
// literal. It returns ("", false) when s contains NUL, CR, or LF bytes, and
// escapes backslashes and double quotes so s cannot break out of a quoted
// S-expression.
func QuoteSBPL(s string) (string, bool) {
	if strings.ContainsAny(s, "\x00\r\n") {
		return "", false
	}
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\', '"':
			b.WriteByte('\\')
			b.WriteByte(s[i])
		default:
			b.WriteByte(s[i])
		}
	}
	b.WriteByte('"')
	return b.String(), true
}

// Path returns the Seatbelt path expression for a filesystem path.
// Explicit subtree patterns (trailing "/" or "/**") always emit (subpath ...)
// resolved through ResolveNearest so uncreated target directories still match;
// other existing directories use (subpath ...) and files use (literal ...).
// Paths containing NUL, CR, or LF bytes return "" so callers skip emitting
// malformed SBPL.
func Path(p string) string {
	if _, ok := QuoteSBPL(p); !ok {
		return ""
	}
	if base, ok := SplitSubtreePath(p); ok {
		q, ok := QuoteSBPL(ResolveNearest(base))
		if !ok {
			return ""
		}
		return fmt.Sprintf(`(subpath %s)`, q)
	}
	info, err := os.Stat(p)
	if err == nil && info.IsDir() {
		q, _ := QuoteSBPL(p)
		return fmt.Sprintf(`(subpath %s)`, q)
	}
	q, _ := QuoteSBPL(p)
	return fmt.Sprintf(`(literal %s)`, q)
}

// HomeSubpath returns (subpath "<home>/<rel>") for use in profile rules.
func HomeSubpath(home, rel string) string { return homeExpr("subpath", home, rel) }

// HomeLiteral returns (literal "<home>/<rel>") for use in profile rules.
func HomeLiteral(home, rel string) string { return homeExpr("literal", home, rel) }

// HomePrefix returns (prefix "<home>/<rel>") for use in profile rules.
func HomePrefix(home, rel string) string { return homeExpr("prefix", home, rel) }

func homeExpr(form, home, rel string) string {
	q, ok := QuoteSBPL(filepath.Join(home, rel))
	if !ok {
		return ""
	}
	return fmt.Sprintf(`(%s %s)`, form, q)
}

// SubpathWithParentMetadata returns two rules: (allow file-read* (subpath ...))
// for the given path, and (allow file-read-metadata (literal ...)) for its
// parent directory. Seatbelt subpath rules don't grant lstat on the parent
// itself, which breaks filepath.EvalSymlinks traversal.
func SubpathWithParentMetadata(path string) []Rule {
	return []Rule{
		AllowSubpath(path, "file-read*"),
		AllowLiteral(filepath.Dir(path), "file-read-metadata"),
	}
}

// ExpandGlobs expands glob patterns in a list of paths.
// Subtree patterns (trailing "/" or "/**"), non-glob paths, and existing
// literal paths that contain glob characters (such as brackets) are preserved
// alongside any glob matches.
func ExpandGlobs(patterns []string) []string {
	var result []string
	for _, p := range patterns {
		if _, ok := SplitSubtreePath(p); ok {
			result = append(result, p)
			continue
		}
		if strings.ContainsAny(p, "*?[") {
			matches, _ := filepath.Glob(p)
			if _, err := os.Lstat(p); err == nil {
				result = append(result, p)
			}
			for _, m := range matches {
				if m != p {
					result = append(result, m)
				}
			}
		} else {
			result = append(result, p)
		}
	}
	return result
}

// ExpandHome replaces a leading "~" or "~/" in path with home.
// Trailing slashes are preserved by using string concatenation instead of
// filepath.Join. When home is empty, os.UserHomeDir is consulted; if that
// fails, path is returned unchanged. Lone "~" expands to home; "~user" forms
// are not expanded.
func ExpandHome(path, home string) string {
	if path == "~" {
		h := resolveHomeDir(home)
		if h == "" {
			return path
		}
		return h
	}
	if strings.HasPrefix(path, "~/") {
		h := resolveHomeDir(home)
		if h == "" {
			return path
		}
		return h + "/" + path[2:]
	}
	return path
}

func resolveHomeDir(home string) string {
	if home != "" {
		return home
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return h
}

// ResolveOrSelf returns filepath.EvalSymlinks(path) when resolution succeeds,
// otherwise the input path unchanged.
func ResolveOrSelf(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

// ResolveNearest is ResolveOrSelf for paths that may not exist yet: it
// resolves the nearest existing ancestor of the cleaned path and
// re-attaches the missing tail, so two spellings of a path that will be
// created later compare equal when an ancestor is a symlink. When no
// ancestor resolves, the cleaned path is returned.
func ResolveNearest(path string) string {
	path = filepath.Clean(path)
	tail := ""
	for cur := path; ; {
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(resolved, tail)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return path
		}
		tail = filepath.Join(filepath.Base(cur), tail)
		cur = parent
	}
}

// IsUnderDir reports whether path is dir itself or nested below it, using
// path-separator-aware comparison after filepath.Clean.
func IsUnderDir(path, dir string) bool {
	p := filepath.Clean(path)
	d := filepath.Clean(dir)
	if p == d {
		return true
	}
	return strings.HasPrefix(p, d+string(filepath.Separator))
}

// ResolveWidening reports how a capability path classifies once symlinks are
// followed: (resolved target, did it differ from the input, does the resolved
// target live under home).
func ResolveWidening(path, home string) (resolved string, changed, underHome bool) {
	resolved = ResolveOrSelf(path)
	if resolved == path {
		return path, false, home != "" && IsUnderDir(path, home)
	}
	underHome = home != "" && IsUnderDir(resolved, home)
	return resolved, true, underHome
}
