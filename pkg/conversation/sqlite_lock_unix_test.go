//go:build unix

package conversation

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"modernc.org/sqlite/vfs"
)

// TestHelperProbeSQLiteLock is invoked as a separate OS process by
// TestUnixSQLiteLocker_CrossProcessWALAndSharedReaders to test real POSIX
// F_SETLK lock contention across process boundaries.
func TestHelperProbeSQLiteLock(t *testing.T) {
	path := os.Getenv("AIDE_TEST_LOCK_PROBE_PATH")
	if path == "" {
		return
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open probe file: %v", err)
	}

	// Attempt non-blocking F_WRLCK on WAL_WRITE_LOCK (120) and WAL_READ_LOCK(0) (123).
	for _, off := range []int64{120, 121, 123} {
		fl := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: 0, Start: off, Len: 1}
		if err := syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &fl); err != nil {
			if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EACCES) {
				_ = f.Close()
				os.Exit(42) // locked by parent
			}
			_ = f.Close()
			t.Fatalf("fcntl offset %d: %v", off, err)
		}
		fl.Type = syscall.F_UNLCK
		_ = syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &fl)
	}
	_ = f.Close()
	os.Exit(0) // unlocked
}

func probeCrossProcessWALLock(t *testing.T, shmPath string) (locked bool) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	cmd := exec.Command(exe, "-test.run=^TestHelperProbeSQLiteLock$")
	cmd.Env = append(os.Environ(), "AIDE_TEST_LOCK_PROBE_PATH="+shmPath)
	err = cmd.Run()
	if err == nil {
		return false
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 42 {
		return true
	}
	t.Fatalf("probe subprocess failed unexpectedly: %v", err)
	return false
}

func TestUnixSQLiteLocker_CrossProcessWALAndSharedReaders(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "wal.db")
	writer, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open writer: %v", err)
	}
	defer func() { _ = writer.Close() }()

	if _, err := writer.Exec(`PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0; CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT); INSERT INTO items VALUES (1, 'v1');`); err != nil {
		t.Fatalf("seed WAL db: %v", err)
	}
	shmPath := dbPath + "-shm"
	if _, err := os.Stat(shmPath); err != nil {
		t.Fatalf("expected -shm file: %v", err)
	}

	root, err := openStoreRoot(dir)
	if err != nil {
		t.Fatalf("openStoreRoot: %v", err)
	}
	defer func() { _ = root.Close() }()

	l1, err := openVFSFileLock(root, "wal.db")
	if err != nil {
		t.Fatalf("openVFSFileLock #1: %v", err)
	}
	l2, err := openVFSFileLock(root, "wal.db")
	if err != nil {
		_ = l1.Close()
		t.Fatalf("openVFSFileLock #2: %v", err)
	}

	if err := l1.Lock(vfs.LockShared); err != nil {
		t.Fatalf("l1.Lock: %v", err)
	}
	if err := l2.Lock(vfs.LockShared); err != nil {
		t.Fatalf("l2.Lock: %v", err)
	}
	if !probeCrossProcessWALLock(t, shmPath) {
		t.Fatal("expected external process to see WAL locks held while l1 and l2 are locked")
	}

	// Closing reader #1 must NOT drop reader #2's POSIX locks on the shared inode.
	if err := l1.Unlock(vfs.LockNone); err != nil {
		t.Fatalf("l1.Unlock: %v", err)
	}
	if err := l1.Close(); err != nil {
		t.Fatalf("l1.Close: %v", err)
	}
	if !probeCrossProcessWALLock(t, shmPath) {
		t.Fatal("closing l1 prematurely released l2's POSIX WAL locks")
	}

	// Once reader #2 unlocks and closes, external writers can acquire the WAL locks again.
	if err := l2.Unlock(vfs.LockNone); err != nil {
		t.Fatalf("l2.Unlock: %v", err)
	}
	if err := l2.Close(); err != nil {
		t.Fatalf("l2.Close: %v", err)
	}
	if probeCrossProcessWALLock(t, shmPath) {
		t.Fatal("expected WAL locks released after both l1 and l2 closed")
	}

	// End-to-end read through withReadOnlySQLite still succeeds with open writer.
	var got string
	if err := withReadOnlySQLite(context.Background(), dir, "wal.db", func(ctx context.Context, db *sql.DB) error {
		return db.QueryRowContext(ctx, `SELECT name FROM items WHERE id = 1`).Scan(&got)
	}); err != nil || got != "v1" {
		t.Fatalf("withReadOnlySQLite = (%q, %v), want (v1, nil)", got, err)
	}
}
