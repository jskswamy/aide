package capability

import (
	"os"
	"strings"

	"github.com/jskswamy/aide/internal/fsutil"
)

// SuggestForPath returns capability names that would grant access to the given path.
func SuggestForPath(path string, registry map[string]Capability) []string {
	home, _ := os.UserHomeDir()
	var suggestions []string
	for name, cap := range registry {
		if matchesAnyPath(path, cap.Readable, home) || matchesAnyPath(path, cap.Writable, home) {
			suggestions = append(suggestions, name)
		}
	}
	return suggestions
}

func matchesAnyPath(path string, paths []string, home string) bool {
	if path == "" {
		return false
	}
	for _, p := range paths {
		expanded := fsutil.ExpandHome(p, home)
		if expanded == "" {
			continue
		}
		if len(expanded) > 1 {
			expanded = strings.TrimRight(expanded, "/")
		}
		if fsutil.IsUnderDir(path, expanded) {
			return true
		}
	}
	return false
}
