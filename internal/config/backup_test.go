package config

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestHasConfigFiles(t *testing.T) {
	t.Run("missing dir", func(t *testing.T) {
		if HasConfigFiles(filepath.Join(t.TempDir(), "does-not-exist")) {
			t.Fatal("expected false for missing dir")
		}
	})

	t.Run("empty dir", func(t *testing.T) {
		if HasConfigFiles(t.TempDir()) {
			t.Fatal("expected false for empty dir")
		}
	})

	t.Run("config.yaml only", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("agents: {}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if !HasConfigFiles(dir) {
			t.Fatal("expected true when config.yaml exists")
		}
	})

	t.Run("split profile without config.yaml", func(t *testing.T) {
		dir := t.TempDir()
		profDir := filepath.Join(dir, "profiles")
		if err := os.MkdirAll(profDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(profDir, "work.yaml"), []byte("agent: claude\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if !HasConfigFiles(dir) {
			t.Fatal("expected true when profiles/work.yaml exists without config.yaml")
		}
	})

	t.Run("broken top-level symlink detected via Lstat", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Symlink(filepath.Join(dir, "missing-target.yaml"), filepath.Join(dir, "sandbox.yaml")); err != nil {
			t.Fatal(err)
		}
		if !HasConfigFiles(dir) {
			t.Fatal("expected true when top-level broken symlink exists")
		}
	})
}

func TestBackupConfigDir(t *testing.T) {
	fixedNow := time.Date(2026, 12, 3, 1, 2, 3, 0, time.UTC)

	t.Run("missing or empty dir returns empty without creating backup", func(t *testing.T) {
		stateDir := t.TempDir()
		bdir, files, err := BackupConfigDir(filepath.Join(t.TempDir(), "missing"), stateDir, fixedNow)
		if err != nil || bdir != "" || len(files) != 0 {
			t.Fatalf("missing dir: got (%q, %v, %v), want empty nil", bdir, files, err)
		}
		bdir, files, err = BackupConfigDir(t.TempDir(), stateDir, fixedNow)
		if err != nil || bdir != "" || len(files) != 0 {
			t.Fatalf("empty dir: got (%q, %v, %v), want empty nil", bdir, files, err)
		}
		if _, err := os.Stat(filepath.Join(stateDir, "backups")); !os.IsNotExist(err) {
			t.Fatalf("expected no backups dir created for empty configDir")
		}
	})

	t.Run("backs up all split files with 0700 dirs, 0600 files, symlink bytes, leaves secrets untouched", func(t *testing.T) {
		configDir := t.TempDir()
		stateDir := t.TempDir()
		dotfilesDir := t.TempDir()

		// Real files + symlinked config.yaml + secrets file (must NOT be backed up or touched)
		realCfg := filepath.Join(dotfilesDir, "config.yaml")
		if err := os.WriteFile(realCfg, []byte("default_profile: work\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realCfg, filepath.Join(configDir, "config.yaml")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(configDir, "sandbox.yaml"), []byte("never_allow: []\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(configDir, "provisioning.yaml"), []byte("mcp: {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(configDir, "profiles"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(configDir, "profiles", "work.yaml"), []byte("agent: claude\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(configDir, "secrets"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(configDir, "secrets", "work.enc.yaml"), []byte("sops: encrypted\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		bdir, backedUp, err := BackupConfigDir(configDir, stateDir, fixedNow)
		if err != nil {
			t.Fatalf("BackupConfigDir failed: %v", err)
		}
		wantDir := filepath.Join(stateDir, "backups", "20261203T010203Z")
		if bdir != wantDir {
			t.Fatalf("backupDir = %q, want %q", bdir, wantDir)
		}
		wantFiles := []string{"config.yaml", "sandbox.yaml", "provisioning.yaml", "profiles/work.yaml"}
		if !slices.Equal(backedUp, wantFiles) {
			t.Fatalf("backedUp = %v, want %v", backedUp, wantFiles)
		}

		// Verify 0700 dirs and 0600 files and real bytes (not symlink)
		for _, d := range []string{bdir, filepath.Join(bdir, "profiles")} {
			info, err := os.Stat(d)
			if err != nil {
				t.Fatalf("stat %s: %v", d, err)
			}
			if got := info.Mode().Perm(); got != 0o700 {
				t.Errorf("dir %s perm = %o, want 0700", d, got)
			}
		}
		for _, rel := range wantFiles {
			dst := filepath.Join(bdir, filepath.FromSlash(rel))
			info, err := os.Lstat(dst)
			if err != nil {
				t.Fatalf("lstat %s: %v", dst, err)
			}
			if info.Mode()&os.ModeSymlink != 0 {
				t.Errorf("backup %s should be regular file, got symlink", dst)
			}
			if got := info.Mode().Perm(); got != 0o600 {
				t.Errorf("file %s perm = %o, want 0600", dst, got)
			}
		}
		// Verify no extra metadata files or secrets in backupDir
		if _, err := os.Stat(filepath.Join(bdir, "secrets")); !os.IsNotExist(err) {
			t.Errorf("secrets/ must not be copied into backupDir")
		}
		entries, err := os.ReadDir(bdir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 4 {
			t.Errorf("expected 4 entries in backupDir (no extra metadata files), got %d", len(entries))
		}
		// Verify secrets still intact in configDir
		if _, err := os.Stat(filepath.Join(configDir, "secrets", "work.enc.yaml")); err != nil {
			t.Errorf("secrets/work.enc.yaml should remain untouched: %v", err)
		}
	})

	t.Run("same-second collision appends -1 suffix", func(t *testing.T) {
		configDir := t.TempDir()
		stateDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte("agents: {}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		b1, _, err := BackupConfigDir(configDir, stateDir, fixedNow)
		if err != nil {
			t.Fatalf("first backup: %v", err)
		}
		b2, _, err := BackupConfigDir(configDir, stateDir, fixedNow)
		if err != nil {
			t.Fatalf("second backup: %v", err)
		}
		if !strings.HasSuffix(b2, "20261203T010203Z-1") || b1 == b2 {
			t.Fatalf("expected -1 collision suffix, got b1=%q b2=%q", b1, b2)
		}
	})

	t.Run("broken symlink fails explicitly and cleans up partial backup", func(t *testing.T) {
		configDir := t.TempDir()
		stateDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte("agents: {}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(configDir, "dangling.yaml"), filepath.Join(configDir, "sandbox.yaml")); err != nil {
			t.Fatal(err)
		}

		bdir, backedUp, err := BackupConfigDir(configDir, stateDir, fixedNow)
		if err == nil {
			t.Fatalf("expected error on broken symlink, got backupDir=%q backedUp=%v", bdir, backedUp)
		}
		if bdir != "" || len(backedUp) != 0 {
			t.Fatalf("expected empty outputs on error, got (%q, %v)", bdir, backedUp)
		}
		// Verify partial backup directory was removed
		wantDir := filepath.Join(stateDir, "backups", "20261203T010203Z")
		if _, statErr := os.Stat(wantDir); !os.IsNotExist(statErr) {
			t.Fatalf("partial backup dir %s was not cleaned up", wantDir)
		}
	})

	t.Run("read-only configDir fails pre-probe without creating backup", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("chmod 0o500 test not applicable")
		}
		configDir := t.TempDir()
		stateDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte("agents: {}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(configDir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(configDir, 0o700) })

		_, _, err := BackupConfigDir(configDir, stateDir, fixedNow)
		if err == nil {
			t.Fatal("expected error for read-only configDir")
		}
		if _, statErr := os.Stat(filepath.Join(stateDir, "backups")); !os.IsNotExist(statErr) {
			t.Fatal("expected no backups dir created when configDir is read-only")
		}
	})

	t.Run("unreadable profiles dir fails closed in HasConfigFiles and BackupConfigDir", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("chmod 0o300 test not applicable")
		}
		configDir := t.TempDir()
		stateDir := t.TempDir()
		profDir := filepath.Join(configDir, "profiles")
		if err := os.MkdirAll(profDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(profDir, "default.yaml"), []byte("agent: claude\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(profDir, 0o300); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(profDir, 0o700) })

		if !HasConfigFiles(configDir) {
			t.Fatal("HasConfigFiles must fail closed (true) when profiles/ is unreadable")
		}
		if _, _, err := BackupConfigDir(configDir, stateDir, fixedNow); err == nil {
			t.Fatal("BackupConfigDir must fail when profiles/ cannot be listed")
		}
		if _, statErr := os.Stat(filepath.Join(stateDir, "backups")); !os.IsNotExist(statErr) {
			t.Fatal("expected no backups dir created when profiles/ listing fails")
		}
	})

	t.Run("empty or relative stateDir fails closed and writes nothing to CWD", func(t *testing.T) {
		for _, badState := range []string{"", "   ", "rel/state", "."} {
			cwd := t.TempDir()
			t.Chdir(cwd)
			configDir := t.TempDir()
			if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte("default_profile: work\n"), 0o600); err != nil {
				t.Fatal(err)
			}

			bdir, backedUp, err := BackupConfigDir(configDir, badState, fixedNow)
			if err == nil {
				t.Fatalf("BackupConfigDir(%q) succeeded (%q, %v), want error", badState, bdir, backedUp)
			}
			if bdir != "" || len(backedUp) != 0 {
				t.Errorf("BackupConfigDir(%q) returned non-empty outputs (%q, %v)", badState, bdir, backedUp)
			}
			if _, statErr := os.Stat(filepath.Join(cwd, "backups")); !os.IsNotExist(statErr) {
				t.Errorf("BackupConfigDir(%q) created ./backups in CWD (statErr=%v)", badState, statErr)
			}
		}
	})
}
