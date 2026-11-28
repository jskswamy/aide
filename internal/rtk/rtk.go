// Package rtk knows where rtk (https://github.com/rtk-ai/rtk) keeps its
// files and which env points an aide session at its profile's own copy.
package rtk

import (
	"path/filepath"

	"github.com/jskswamy/aide/internal/config"
)

// DataDir is rtk's data dir, as rtk resolves it with Rust's dirs crate.
// shortcut: default location only; XDG_DATA_HOME on Linux is not
// followed, upgrade when a user sets it.
func DataDir(home, goos string) string {
	if goos == "darwin" {
		return filepath.Join(home, "Library", "Application Support", "rtk")
	}
	return filepath.Join(home, ".local", "share", "rtk")
}

// ProfileDir is the profile's own rtk dir, or "" when the profile name
// maps to no dir name.
func ProfileDir(home, goos, profile string) string {
	name := config.ProfileDirName(profile)
	if name == "" {
		return ""
	}
	return filepath.Join(DataDir(home, goos), "profiles", name)
}

// SessionEnv points rtk's tracking database, tee spool and recall
// database into dir; nil when dir is "".
func SessionEnv(dir string) map[string]string {
	if dir == "" {
		return nil
	}
	return map[string]string{
		"RTK_DB_PATH":   filepath.Join(dir, "history.db"),
		"RTK_TEE_DIR":   filepath.Join(dir, "tee"),
		"RTK_RECALL_DB": filepath.Join(dir, "recall.db"),
	}
}
