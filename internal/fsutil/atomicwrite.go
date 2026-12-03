// Package fsutil provides filesystem utility helpers shared across aide
// packages. The exported helpers pin durability semantics in one place so
// that callers cannot drift on permissions, parent-directory creation, or
// cleanup-on-failure behavior.
package fsutil

import (
	"fmt"
	"os"
	"path/filepath"
)

// AtomicWrite writes data to path atomically at mode 0o600.
//
// Steps:
//  1. Parent directories of path are created with mode 0o750 if missing.
//  2. A unique temporary file is created in the same directory.
//  3. The temporary file is chmodded to the given mode and data is written.
//  4. The temporary file is renamed over path. On failure at any step
//     after creation, the temporary file is best-effort removed.
//
// Same-directory placement keeps the rename within one filesystem so it is
// an atomic inode swap on POSIX. The overwrite path always ends at 0o600
// regardless of the prior mode.
//
// If path is a symlink to an existing file, the symlink is followed so the
// temp file lands beside the real file and the rename replaces the real
// file's inode. The symlink entry at path is preserved. This matters for
// users who manage ~/.config/aide via dotfiles tools (home-manager, stow,
// chezmoi) that point the config path at a file inside a git repo.
func AtomicWrite(path string, data []byte) error {
	return atomicWrite(path, data, 0o600)
}

// AtomicWriteExecutable writes data to path atomically at mode 0o700 (owner-execute).
// Use for generated scripts that must be directly executable by the owner.
func AtomicWriteExecutable(path string, data []byte) error {
	return atomicWrite(path, data, 0o700)
}

// AtomicWriteNoFollow writes data to path atomically at mode 0o600 without
// following a symlink at path. If path already exists as a symlink (valid or
// dangling), it returns an error without reading or modifying the target.
func AtomicWriteNoFollow(path string, data []byte) error {
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("fsutil: refusing to write through symlink %s", path)
	}
	return atomicWriteRaw(path, data, 0o600)
}

func atomicWrite(path string, data []byte, mode os.FileMode) error {
	return atomicWriteRaw(ResolveOrSelf(path), data, mode)
}

func atomicWriteRaw(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("fsutil: creating parent directory: %w", err)
	}
	f, err := os.CreateTemp(dir, ".fsutil-*")
	if err != nil {
		return fmt.Errorf("fsutil: creating temp file: %w", err)
	}
	tmp := f.Name()
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("fsutil: chmod temp file: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("fsutil: writing temp file: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("fsutil: closing temp file: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("fsutil: renaming temp file: %w", err)
	}
	return nil
}

// BackupToDir copies the file at srcPath to <backupRoot>/<relName>.bak
// and returns the backup's path. Parent directories are created, and the
// copy is atomic. A missing source is an error.
func BackupToDir(srcPath, backupRoot, relName string) (string, error) {
	data, err := os.ReadFile(srcPath) // #nosec G304 -- caller supplies aide's own config path
	if err != nil {
		return "", fmt.Errorf("reading %s for backup: %w", srcPath, err)
	}
	dst := filepath.Join(backupRoot, relName+".bak")
	if err := AtomicWrite(dst, data); err != nil {
		return "", fmt.Errorf("writing backup %s: %w", dst, err)
	}
	return dst, nil
}
