package launcher

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/envscrub"
	"github.com/jskswamy/aide/internal/fsutil"
)

// opensOpenCodeProfileDB reports whether an OpenCode launch with these
// final args opens its own database: it starts a private server, or it
// is debug paths, which prints this process's database path. Commands
// that start or manage the shared background server do not, or a
// profile's accounts would be served to every other OpenCode client.
func opensOpenCodeProfileDB(args []string) bool {
	if len(args) >= 2 && args[0] == "debug" && args[1] == "paths" {
		return true
	}
	return slices.Contains(args, "--standalone")
}

// openCodeProfileDB returns <OPENCODE_CONFIG_DIR>/opencode.db from env,
// the OPENCODE_DB value for a launch whose profile selects a config
// dir. OpenCode resolves a relative OPENCODE_DB under the shared data
// dir, so a path that is not absolute is an error, as is a
// never_allow_env entry that would strip it. The file is not created.
func openCodeProfileDB(env, blocked []string) (string, error) {
	if envscrub.MatchAnyEnvPattern(blocked, "OPENCODE_DB") {
		return "", errors.New("opencode profile database path is blocked by never_allow_env")
	}
	var path string
	for _, e := range env {
		if dir, ok := strings.CutPrefix(e, "OPENCODE_CONFIG_DIR="); ok && dir != "" {
			path = filepath.Join(dir, "opencode.db")
		}
	}
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("opencode profile database path is not absolute: %s", path)
	}
	return path, nil
}

// ResolveOpenCodeDBPath returns the profile-scoped OpenCode SQLite database
// path without ever consulting ambient OPENCODE_DB in the unsandboxed host
// process.
//   - When profileCtx.SelectsConfigDir() is true, returns
//     <LaunchConfigDir("opencode")>/opencode.db (matching openCodeProfileDB).
//   - When false (shared profile), returns
//     <XDG_DATA_HOME>/opencode/opencode.db verified under homeDir.
func ResolveOpenCodeDBPath(profileCtx config.Context, homeDir, xdgDataHome string) string {
	if profileCtx.SelectsConfigDir() {
		dir := profileCtx.LaunchConfigDir("opencode", homeDir, nil)
		if dir == "" || !filepath.IsAbs(dir) {
			return ""
		}
		return filepath.Join(filepath.Clean(dir), "opencode.db")
	}
	if homeDir == "" || homeDir == string(filepath.Separator) {
		return ""
	}
	ocDataDir := filepath.Join(fsutil.XDG(xdgDataHome, homeDir, ".local/share"), "opencode")
	if !fsutil.IsUnderDir(ocDataDir, homeDir) {
		return ""
	}
	return filepath.Join(ocDataDir, "opencode.db")
}
