package fsutil

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// IsNeutralProjectDir reports whether dir resolves (after filepath.Clean and
// filepath.EvalSymlinks) to a neutral directory that must never be treated as
// a project root: filesystem root (/), homeDir ($HOME), the parent of homeDir
// (e.g. /Users), os.TempDir(), or /tmp (handling macOS /tmp -> /private/tmp).
func IsNeutralProjectDir(dir, homeDir string) bool {
	dirCands := canonicalNeutralCandidates(dir)
	if len(dirCands) == 0 {
		return false
	}
	for _, c := range dirCands {
		if filepath.Dir(c) == c {
			return true
		}
	}
	var neutral []string
	if strings.TrimSpace(homeDir) != "" {
		homeCands := canonicalNeutralCandidates(homeDir)
		neutral = append(neutral, homeCands...)
		for _, hc := range homeCands {
			if parent := filepath.Dir(hc); parent != hc {
				neutral = append(neutral, canonicalNeutralCandidates(parent)...)
			}
		}
	}
	neutral = append(neutral, canonicalNeutralCandidates(os.TempDir())...)
	neutral = append(neutral, canonicalNeutralCandidates("/tmp")...)
	for _, c := range dirCands {
		if slices.Contains(neutral, c) {
			return true
		}
	}
	return false
}

func canonicalNeutralCandidates(p string) []string {
	p = strings.TrimSpace(p)
	if p == "" {
		return nil
	}
	clean := filepath.Clean(p)
	if abs, err := filepath.Abs(clean); err == nil {
		clean = filepath.Clean(abs)
	}
	out := []string{clean}
	if resolved, err := filepath.EvalSymlinks(clean); err == nil && resolved != "" {
		rc := filepath.Clean(resolved)
		if rc != clean {
			out = append(out, rc)
		}
	}
	return out
}
