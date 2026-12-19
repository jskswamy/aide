package conversation

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"

	"modernc.org/sqlite/vfs"
)

func seedTestSQLite(t *testing.T, dbPath string, wal bool) {
	t.Helper()
	// Use an RFC-3986 file: URI so paths containing spaces, '?', '#', and '%' work when seeding.
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(dbPath)}
	wdb, err := sql.Open("sqlite", u.String())
	if err != nil {
		t.Fatalf("open writable sqlite: %v", err)
	}
	defer func() { _ = wdb.Close() }()
	if wal {
		if _, err := wdb.Exec(`PRAGMA journal_mode=WAL;`); err != nil {
			t.Fatalf("enable wal: %v", err)
		}
	}
	if _, err := wdb.Exec(`CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT); INSERT INTO items (name) VALUES ('hello');`); err != nil {
		t.Fatalf("seed sqlite: %v", err)
	}
}

func TestWithReadOnlySQLite_SpecialPathsAndQueryOnly(t *testing.T) {
	base := t.TempDir()
	// Include spaces, '?', '#', and '%' to verify RFC-3986 URI encoding.
	specialDir := filepath.Join(base, "dir with spaces ? # %")
	if err := os.MkdirAll(specialDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(specialDir, "store ? # %.db")
	seedTestSQLite(t, dbPath, true)

	var got string
	err := withReadOnlySQLite(context.Background(), specialDir, "store ? # %.db", func(ctx context.Context, db *sql.DB) error {
		if qerr := db.QueryRowContext(ctx, `SELECT name FROM items WHERE id = 1`).Scan(&got); qerr != nil {
			return qerr
		}
		if _, werr := db.ExecContext(ctx, `INSERT INTO items (name) VALUES ('blocked')`); werr == nil {
			t.Error("expected write to be rejected under read-only/query_only")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("withReadOnlySQLite: %v", err)
	}
	if got != "hello" {
		t.Errorf("got = %q, want %q", got, "hello")
	}

	// Missing root and missing DB return os.ErrNotExist.
	if err := withReadOnlySQLite(context.Background(), filepath.Join(base, "missing"), "x.db", func(_ context.Context, _ *sql.DB) error { return nil }); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing root err = %v, want ErrNotExist", err)
	}
	if err := withReadOnlySQLite(context.Background(), specialDir, "missing.db", func(_ context.Context, _ *sql.DB) error { return nil }); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing db err = %v, want ErrNotExist", err)
	}
}

func TestWithReadOnlySQLite_SymlinkAndFIFORefusal(t *testing.T) {
	base := t.TempDir()
	store := filepath.Join(base, "store")
	if err := os.MkdirAll(filepath.Join(store, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	realDB := filepath.Join(store, "real.db")
	seedTestSQLite(t, realDB, false)

	symRoot := filepath.Join(base, "symroot")
	if err := os.Symlink(store, symRoot); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(store, "sub"), filepath.Join(store, "symsub")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDB, filepath.Join(store, "sym.db")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDB, filepath.Join(store, "real.db-wal")); err != nil {
		t.Fatal(err)
	}
	shmDB := filepath.Join(store, "shm.db")
	seedTestSQLite(t, shmDB, false)
	if err := os.Symlink(realDB, filepath.Join(store, "shm.db-shm")); err != nil {
		t.Fatal(err)
	}
	journalDB := filepath.Join(store, "journal.db")
	seedTestSQLite(t, journalDB, false)
	if err := os.Symlink(realDB, filepath.Join(store, "journal.db-journal")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(store, "fifo.db"), 0o600); err != nil {
		t.Fatal(err)
	}

	noop := func(_ context.Context, _ *sql.DB) error { return nil }
	for _, tc := range []struct {
		name string
		root string
		rel  string
	}{
		{"symlink root", symRoot, "real.db"},
		{"symlink intermediate", store, "symsub/x.db"},
		{"symlink db", store, "sym.db"},
		{"symlink wal sibling", store, "real.db"},
		{"symlink shm sibling", store, "shm.db"},
		{"symlink journal sibling", store, "journal.db"},
		{"fifo db", store, "fifo.db"},
		{"traversal", store, "../real.db"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := withReadOnlySQLite(context.Background(), tc.root, tc.rel, noop); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func TestRootNoFollowFS_RejectsNonRegularAndTraversal(t *testing.T) {
	base := t.TempDir()
	store := filepath.Join(base, "store")
	if err := os.MkdirAll(filepath.Join(store, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(base, "outside.db")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, "normal.db"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(store, "sym.db")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(store, "normal.db-wal")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(store, "normal.db-shm")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(store, "normal.db-journal")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(store, "pipe.db"), 0o600); err != nil {
		t.Fatal(err)
	}

	root, err := openStoreRoot(store)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()

	fsys := rootNoFollowVFS{root: root, dbRel: "normal.db"}

	// Regular file succeeds.
	f, _, err := fsys.Open("normal.db", vfs.OpenReadOnly)
	if err != nil {
		t.Fatalf("open normal.db: %v", err)
	}
	_ = f.Close()

	for _, name := range []string{
		"",
		".",
		"..",
		"../outside.db",
		"sub/../../outside.db",
		"/etc/passwd",
		"sub",
		"sym.db",
		"normal.db-wal",
		"normal.db-shm",
		"normal.db-journal",
		"pipe.db",
	} {
		t.Run(name, func(t *testing.T) {
			rf, _, oerr := fsys.Open(name, vfs.OpenReadOnly)
			if oerr == nil {
				_ = rf.Close()
				t.Fatalf("expected error opening %q via rootNoFollowVFS", name)
			}
		})
	}
}

func TestWithReadOnlySQLite_VFSClosesCleanly(t *testing.T) {
	base := t.TempDir()
	for _, tc := range []struct {
		name string
		wal  bool
	}{
		{"rollback", false},
		{"wal", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(base, tc.name)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			dbFile := "test.db"
			seedTestSQLite(t, filepath.Join(dir, dbFile), tc.wal)

			root, err := openStoreRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()

			vfsName, fsvfs, err := vfs.Register(rootNoFollowVFS{root: root, dbRel: dbFile})
			if err != nil {
				t.Fatalf("vfs.Register: %v", err)
			}

			var got string
			err = runSQLiteQuery(context.Background(), dbFile, vfsName, false, func(ctx context.Context, db *sql.DB) error {
				return db.QueryRowContext(ctx, `SELECT name FROM items WHERE id = 1`).Scan(&got)
			})
			if tc.wal && err != nil && isSQLiteReadOnlyOrCantOpen(err) {
				err = runSQLiteQuery(context.Background(), dbFile, vfsName, true, func(ctx context.Context, db *sql.DB) error {
					return db.QueryRowContext(ctx, `SELECT name FROM items WHERE id = 1`).Scan(&got)
				})
			}
			if err != nil {
				_ = fsvfs.Close()
				t.Fatalf("runSQLiteQuery: %v", err)
			}
			if got != "hello" {
				_ = fsvfs.Close()
				t.Fatalf("got = %q, want %q", got, "hello")
			}

			// db.Close() already ran inside runSQLiteQuery, so fsvfs.Close() must
			// succeed without returning vfs.ErrInUse (no leaked registration).
			if cerr := fsvfs.Close(); cerr != nil {
				t.Fatalf("fsvfs.Close() = %v, want nil", cerr)
			}
		})
	}
}

func TestWithReadOnlySQLite_ImmutableFallbackOnReadOnlyDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX chmod semantics")
	}
	base := t.TempDir()
	roDir := filepath.Join(base, "ro")
	if err := os.Mkdir(roDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(roDir, "ro.db")
	seedTestSQLite(t, dbPath, false)
	if err := os.Chmod(dbPath, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(roDir, 0o700) })

	var got string
	err := withReadOnlySQLite(context.Background(), roDir, "ro.db", func(ctx context.Context, db *sql.DB) error {
		return db.QueryRowContext(ctx, `SELECT name FROM items WHERE id = 1`).Scan(&got)
	})
	if err != nil {
		t.Fatalf("withReadOnlySQLite on read-only dir: %v", err)
	}
	if got != "hello" {
		t.Errorf("got = %q, want %q", got, "hello")
	}
}

func TestWithReadOnlySQLite_ActiveOpenWriterWAL(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "active.db")
	writer, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open writer: %v", err)
	}
	defer func() { _ = writer.Close() }()

	if _, err := writer.Exec(`PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0; CREATE TABLE items (id INTEGER PRIMARY KEY, name TEXT); INSERT INTO items VALUES (1, 'initial');`); err != nil {
		t.Fatalf("init WAL db: %v", err)
	}
	if _, err := writer.Exec(`PRAGMA wal_checkpoint(TRUNCATE);`); err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	// Commit a new row while keeping writer open and autocheckpoint disabled so
	// the new row lives exclusively in the non-empty -wal file.
	if _, err := writer.Exec(`INSERT INTO items VALUES (2, 'from-active-wal');`); err != nil {
		t.Fatalf("insert wal row: %v", err)
	}
	walInfo, err := os.Stat(dbPath + "-wal")
	if err != nil || walInfo.Size() == 0 {
		t.Fatalf("expected non-empty -wal file, stat=(%v, %v)", walInfo, err)
	}

	var got string
	if err := withReadOnlySQLite(context.Background(), dir, "active.db", func(ctx context.Context, db *sql.DB) error {
		return db.QueryRowContext(ctx, `SELECT name FROM items WHERE id = 2`).Scan(&got)
	}); err != nil {
		t.Fatalf("withReadOnlySQLite on active WAL db: %v", err)
	}
	if got != "from-active-wal" {
		t.Fatalf("got = %q, want %q", got, "from-active-wal")
	}
}

func TestIsSQLiteReadOnlyOrCantOpen(t *testing.T) {
	if !isSQLiteReadOnlyOrCantOpen(errors.New("SQLITE_CANTOPEN: unable to open")) {
		t.Error("expected SQLITE_CANTOPEN detected")
	}
	if !isSQLiteReadOnlyOrCantOpen(errors.New("attempt to write (SQLITE_READONLY)")) {
		t.Error("expected SQLITE_READONLY detected")
	}
	if isSQLiteReadOnlyOrCantOpen(errors.New("syntax error")) {
		t.Error("unexpected match for syntax error")
	}
}
