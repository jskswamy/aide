package dashboard

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jskswamy/aide/internal/envscrub"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/pkg/seatbelt"
)

// pathExistenceBadge inspects rawPath on disk and returns an unbracketed
// status label ("✓ exists", "✓ file", "✓ base exists", "! not found",
// "template") along with whether the target is missing.
func pathExistenceBadge(rawPath, homeDir, cwd string) (label string, missing bool) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return "", false
	}
	if strings.Contains(trimmed, "{{") {
		return "template", false
	}

	home := homeDir
	if home == "" {
		home, _ = os.UserHomeDir()
	}

	expanded := expandHomeVar(trimmed, home)
	expanded = homepath.Expand(expanded, home)
	if expanded != "" && !filepath.IsAbs(expanded) && cwd != "" {
		expanded = filepath.Join(cwd, expanded)
	}

	isGlob := strings.ContainsAny(trimmed, "*?")
	if isGlob {
		base := expanded
		if subBase, ok := seatbelt.SplitSubtreePath(base); ok {
			base = subBase
		}
		base = stripFromGlobSegment(base)
		info, err := os.Stat(base)
		if err != nil || !info.IsDir() {
			return "! not found", true
		}
		return "✓ base exists", false
	}

	expectDir := false
	target := expanded
	if subBase, ok := seatbelt.SplitSubtreePath(target); ok {
		target = subBase
		expectDir = true
	}

	info, err := os.Stat(target)
	if err != nil {
		return "! not found", true
	}
	if info.IsDir() {
		return "✓ exists", false
	}
	if expectDir {
		return "! not found", true
	}
	return "✓ file", false
}

func expandHomeVar(path, home string) string {
	if home == "" {
		return path
	}
	switch {
	case path == "$HOME" || path == "${HOME}":
		return home
	case strings.HasPrefix(path, "$HOME/"):
		return home + "/" + strings.TrimPrefix(path, "$HOME/")
	case strings.HasPrefix(path, "${HOME}/"):
		return home + "/" + strings.TrimPrefix(path, "${HOME}/")
	default:
		return path
	}
}

func stripFromGlobSegment(path string) string {
	slash := filepath.ToSlash(path)
	parts := strings.Split(slash, "/")
	cut := len(parts)
	for i, seg := range parts {
		if strings.ContainsAny(seg, "*?") {
			cut = i
			break
		}
	}
	if cut == 0 {
		if strings.HasPrefix(slash, "/") {
			return "/"
		}
		return "."
	}
	base := strings.Join(parts[:cut], "/")
	if base == "" && strings.HasPrefix(slash, "/") {
		return "/"
	}
	return filepath.FromSlash(base)
}

// snapshotHostEnvKeySet captures only sanitized environment variable key names
// from environFn (defaulting to os.Environ), discarding all values.
func snapshotHostEnvKeySet(environFn func() []string) map[string]bool {
	keys := extractSanitizedEnvKeys(environFn)
	set := make(map[string]bool, len(keys))
	for _, k := range keys {
		set[k] = true
	}
	return set
}

// envKeyPresenceBadge returns an unbracketed status badge indicating whether
// pattern matches one or more keys in hostKeys without exposing values.
func envKeyPresenceBadge(pattern string, hostKeys map[string]bool) string {
	pat := strings.TrimSpace(pattern)
	if pat == "" {
		return ""
	}
	if strings.Contains(pat, "*") {
		matches := 0
		for k := range hostKeys {
			if envscrub.MatchEnvPattern(pat, k) {
				matches++
			}
		}
		if matches > 0 {
			return fmt.Sprintf("pattern · %d set", matches)
		}
		return "pattern"
	}
	if hostKeys[pat] {
		return "✓ set"
	}
	return "unset in shell"
}
