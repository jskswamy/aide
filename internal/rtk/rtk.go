// Package rtk knows where rtk (https://github.com/rtk-ai/rtk) keeps its
// files and which env points an aide session at its profile's own copy.
package rtk

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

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

// CheckProfileDir refuses a profile dir that aide must not create or
// grant: the sandbox can write inside the dir, so an agent can replace
// it (or its tee/) with a symlink, and the next launch would then grant
// or mkdir the link's target. profiles/, the dir and tee/ must each be
// missing or a real directory, and the dir must sit under home.
func CheckProfileDir(home, goos, dir string) error {
	if !strings.HasPrefix(dir, filepath.Clean(home)+string(filepath.Separator)) {
		return fmt.Errorf("rtk profile dir %s is not under %s", dir, home)
	}
	for _, p := range []string{filepath.Join(DataDir(home, goos), "profiles"), dir, filepath.Join(dir, "tee")} {
		info, err := os.Lstat(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil // nothing below a missing dir exists either
		case err != nil:
			return err
		case info.Mode()&fs.ModeSymlink != 0:
			return fmt.Errorf("rtk profile path %s is a symlink", p)
		case !info.IsDir():
			return fmt.Errorf("rtk profile path %s is not a directory", p)
		}
	}
	return nil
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
