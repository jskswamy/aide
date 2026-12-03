package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/jskswamy/aide/internal/fsutil"
)

// BackupConfigDir snapshots all aide config YAML files in configDir
// (config.yaml, sandbox.yaml, provisioning.yaml, and profiles/*.yaml) into
// <stateDir>/backups/<UTC-timestamp>[-N]/ with 0o700 directories and 0o600
// files, preserving raw relative filenames so `cp -R "<backupDir>/." "<configDir>/"`
// restores directly.
//
// Invariants:
//   - Returns ("", nil, nil) when configDir does not exist or has no config files.
//   - Probes configDir writability before creating any backup directory.
//   - Follows valid symlinks to store real bytes; fails explicitly on broken symlinks.
//   - Removes any partial backup directory if an error occurs mid-backup.
//   - Never touches secrets/*.enc.yaml or keys.txt, and never writes inside configDir.
func BackupConfigDir(configDir, stateDir string, now time.Time) (backupDir string, backedUp []string, err error) {
	if _, err := os.Stat(configDir); errors.Is(err, os.ErrNotExist) {
		return "", nil, nil
	} else if err != nil {
		return "", nil, fmt.Errorf("stat config dir %s: %w", configDir, err)
	}

	rels := enumerateBackupFiles(configDir)
	if len(rels) == 0 {
		return "", nil, nil
	}

	// Probe configDir writability before creating a backup dir so a read-only
	// configDir fails cleanly without leaving stray backups behind.
	probe, err := os.CreateTemp(configDir, ".aide-write-check-*")
	if err != nil {
		return "", nil, fmt.Errorf("config directory %s is not writable: %w", configDir, err)
	}
	_ = probe.Close()
	_ = os.Remove(probe.Name())

	backupsRoot := filepath.Join(stateDir, "backups")
	if err := os.MkdirAll(backupsRoot, 0o700); err != nil {
		return "", nil, fmt.Errorf("creating backups root %s: %w", backupsRoot, err)
	}

	createdDir, err := allocateBackupDir(backupsRoot, now.UTC().Format("20060102T150405Z"))
	if err != nil {
		return "", nil, err
	}

	defer func() {
		if err != nil {
			_ = os.RemoveAll(createdDir)
			backupDir = ""
			backedUp = nil
		}
	}()

	for _, rel := range rels {
		src := filepath.Join(configDir, filepath.FromSlash(rel))
		data, readErr := os.ReadFile(src) // #nosec G304 -- rel is enumerated from aide's own configDir
		if readErr != nil {
			return "", nil, fmt.Errorf("reading %s for backup: %w", src, readErr)
		}
		dst := filepath.Join(createdDir, filepath.FromSlash(rel))
		if mkErr := os.MkdirAll(filepath.Dir(dst), 0o700); mkErr != nil {
			return "", nil, fmt.Errorf("creating backup subdir for %s: %w", rel, mkErr)
		}
		if writeErr := fsutil.AtomicWrite(dst, data); writeErr != nil {
			return "", nil, fmt.Errorf("writing backup %s: %w", dst, writeErr)
		}
		backedUp = append(backedUp, rel)
	}

	return createdDir, backedUp, nil
}

func enumerateBackupFiles(configDir string) []string {
	var rels []string
	for _, name := range []string{"config.yaml", "sandbox.yaml", "provisioning.yaml"} {
		if _, err := os.Lstat(filepath.Join(configDir, name)); err == nil {
			rels = append(rels, name)
		}
	}
	for _, pFile := range listProfileFiles(configDir) {
		rels = append(rels, "profiles/"+filepath.Base(pFile))
	}
	return rels
}

func allocateBackupDir(backupsRoot, ts string) (string, error) {
	base := filepath.Join(backupsRoot, ts)
	for i := 0; i < 10000; i++ {
		candidate := base
		if i > 0 {
			candidate = fmt.Sprintf("%s-%d", base, i)
		}
		err := os.Mkdir(candidate, 0o700)
		if err == nil {
			return candidate, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("creating backup dir %s: %w", candidate, err)
		}
	}
	return "", fmt.Errorf("exhausted backup directory suffixes for %s", base)
}
