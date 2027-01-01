package sandbox

import (
	"path/filepath"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/pathguard"
)

// tangledGrants holds the dynamic sandbox grants resolved for the
// built-in tangled capability.
type tangledGrants struct {
	Readable []string
	Writable []string
}

// resolveTangledGrants computes validated readable and writable grants for
// custom tangled XDG or TANGLED_* paths. Default ~/.config/tangled,
// ~/.local/state/tangled, and ~/.cache/tangled paths are skipped because
// static capability grants already cover them.
func resolveTangledGrants(cfg *config.Config, home string, getenv func(string) string, goos string) tangledGrants {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	checker := pathguard.NewChecker(cfg, home, getenv)
	var out tangledGrants

	resolveDir := func(tangledKey, xdgKey, defaultRel string) string {
		var candidate string
		if v := getenv(tangledKey); v != "" {
			if !filepath.IsAbs(v) {
				return ""
			}
			candidate = filepath.Clean(v)
		} else {
			base := fsutil.XDG(getenv(xdgKey), home, defaultRel)
			if base == "" {
				return ""
			}
			candidate = filepath.Join(base, "tangled")
		}
		if home != "" {
			defaultDir := filepath.Clean(filepath.Join(home, filepath.FromSlash(defaultRel), "tangled"))
			if fsutil.ResolveNearest(candidate) == fsutil.ResolveNearest(defaultDir) {
				return ""
			}
		}
		return candidate
	}

	if cfgDir := resolveDir("TANGLED_CONFIG_DIR", "XDG_CONFIG_HOME", ".config"); cfgDir != "" {
		if granted := checker.GrantDir(cfgDir, false); len(granted) > 0 && allSeatbeltSafe(granted, goos) {
			appendUnique(&out.Readable, granted...)
		}
	}
	if cfgFile := getenv("TANGLED_CONFIG"); cfgFile != "" && filepath.IsAbs(cfgFile) {
		if granted := checker.GrantFile(cfgFile); len(granted) > 0 && allSeatbeltSafe(granted, goos) {
			appendUnique(&out.Readable, granted...)
		}
	}
	for _, slot := range []struct {
		tangledKey string
		xdgKey     string
		defaultRel string
	}{
		{"TANGLED_STATE_DIR", "XDG_STATE_HOME", ".local/state"},
		{"TANGLED_CACHE_DIR", "XDG_CACHE_HOME", ".cache"},
	} {
		if dir := resolveDir(slot.tangledKey, slot.xdgKey, slot.defaultRel); dir != "" {
			if granted := checker.GrantDir(dir, true); len(granted) > 0 && allSeatbeltSafe(granted, goos) {
				appendUnique(&out.Writable, granted...)
			}
		}
	}

	return out
}
