package conversation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	sqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
	"modernc.org/sqlite/vfs"
)

const (
	sqliteBusyTimeoutMS = 1500
	sqliteQueryTimeout  = 2 * time.Second
)

var errReadOnlyVFS = errors.New("conversation: read-only sqlite vfs")

// rootNoFollowVFS is a strictly read-only, root-confined SQLite VFS backed by
// an already-opened *os.Root. Every Open and Access call is restricted to the
// validated database path and its "-wal" / "-journal" sidecars, opened via
// openRegularInRoot (O_RDONLY|O_NONBLOCK|O_NOFOLLOW + IsRegular). This closes
// symlink/FIFO TOCTOU windows on both the DB and its sidecars without copying
// any files to /tmp, and supports reading live WAL databases via
// PRAGMA locking_mode=EXCLUSIVE.
type rootNoFollowVFS struct {
	root  *os.Root
	dbRel string // slash-normalized validated relative path inside root
}

func (v rootNoFollowVFS) allowedRel(name string) (string, bool) {
	cleaned := strings.TrimPrefix(filepath.ToSlash(name), "/")
	if !fs.ValidPath(cleaned) || cleaned == "." {
		return "", false
	}
	if cleaned == v.dbRel || cleaned == v.dbRel+"-wal" || cleaned == v.dbRel+"-journal" {
		return cleaned, true
	}
	return "", false
}

func (v rootNoFollowVFS) Open(name string, _ vfs.OpenFlag) (vfs.File, vfs.OpenFlag, error) {
	rel, ok := v.allowedRel(name)
	if !ok {
		return nil, 0, &fs.PathError{Op: "open", Path: name, Err: errInvalidRelPath}
	}
	f, err := openVFSReadOnlyFile(v.root, rel)
	if err != nil {
		return nil, 0, err
	}
	return f, vfs.OpenReadOnly, nil
}

func (v rootNoFollowVFS) Delete(_ string, _ bool) error {
	return errReadOnlyVFS
}

func (v rootNoFollowVFS) Access(name string, flags vfs.AccessFlag) (bool, error) {
	if flags == vfs.AccessReadWrite {
		return false, nil
	}
	rel, ok := v.allowedRel(name)
	if !ok {
		return false, nil
	}
	info, err := v.root.Lstat(filepath.FromSlash(rel))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return false, nil
	}
	return true, nil
}

func (v rootNoFollowVFS) FullPathname(name string) (string, error) {
	rel, ok := v.allowedRel(name)
	if !ok {
		return "", &fs.PathError{Op: "fullpathname", Path: name, Err: errInvalidRelPath}
	}
	return rel, nil
}

// OpenLock implements vfs.LockOpener so our read-only VFS coordinates with
// external SQLite writers and WAL checkpointers via POSIX byte-range locks
// (DB SHARED/PENDING bytes + WAL -shm CKPT/RECOVER bytes) without copying
// any database files to /tmp.
func (v rootNoFollowVFS) OpenLock(name string) (vfs.Locker, error) {
	rel, ok := v.allowedRel(name)
	if !ok {
		return nil, &fs.PathError{Op: "openlock", Path: name, Err: errInvalidRelPath}
	}
	return openVFSFileLock(v.root, rel)
}

// withReadOnlySQLite opens relPath inside rootDir strictly read-only through a
// root-confined SQLite VFS (modernc.org/sqlite/vfs.Register) backed by
// openStoreRoot and openRegularInRoot. Every database and sidecar (-wal/-journal)
// open is restricted to regular, non-symlink files inside rootDir without
// copying data to /tmp.
//
// Missing store roots or database files return os.ErrNotExist directly so
// callers can treat uninitialized stores with zero warnings.
func withReadOnlySQLite(ctx context.Context, rootDir, relPath string, fn func(ctx context.Context, db *sql.DB) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	cleanRel, err := validateRelPath(relPath)
	if err != nil {
		return err
	}
	root, err := openStoreRoot(rootDir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	if err := checkSQLiteSegments(root, cleanRel); err != nil {
		return err
	}
	hasNonEmptyWAL, err := checkSQLiteSiblings(root, cleanRel)
	if err != nil {
		return err
	}

	slashRel := filepath.ToSlash(cleanRel)
	vfsName, fsvfs, err := vfs.Register(rootNoFollowVFS{root: root, dbRel: slashRel})
	if err != nil {
		return err
	}
	// runSQLiteQuery always closes db before returning, so fsvfs.Close() runs
	// strictly after db.Close() and root.Close() runs last.
	defer func() { _ = fsvfs.Close() }()

	err = runSQLiteQuery(ctx, slashRel, vfsName, false, fn)
	if err != nil && !hasNonEmptyWAL && isSQLiteReadOnlyOrCantOpen(err) {
		return runSQLiteQuery(ctx, slashRel, vfsName, true, fn)
	}
	return err
}

func checkSQLiteSegments(root *os.Root, cleanRel string) error {
	parts := strings.Split(cleanRel, string(filepath.Separator))
	cur := ""
	for i, part := range parts {
		if cur == "" {
			cur = part
		} else {
			cur = cur + string(filepath.Separator) + part
		}
		info, err := root.Lstat(cur)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: symlink at %q", errNonRegularFile, cur)
		}
		isLeaf := i == len(parts)-1
		if isLeaf {
			if !info.Mode().IsRegular() {
				return fmt.Errorf("%w: %q", errNonRegularFile, cur)
			}
		} else if !info.Mode().IsDir() {
			return fmt.Errorf("%w: non-directory segment %q", errInvalidRelPath, cur)
		}
	}
	return nil
}

func checkSQLiteSiblings(root *os.Root, cleanRel string) (hasNonEmptyWAL bool, err error) {
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		sib := cleanRel + suffix
		info, serr := root.Lstat(sib)
		if serr != nil {
			if errors.Is(serr, os.ErrNotExist) {
				continue
			}
			return false, serr
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return false, fmt.Errorf("%w: sqlite sibling %q", errNonRegularFile, sib)
		}
		if suffix == "-wal" && info.Size() > 0 {
			hasNonEmptyWAL = true
		}
	}
	return hasNonEmptyWAL, nil
}

func buildSQLiteReadOnlyURI(relPath, vfsName string, immutable bool) string {
	slashPath := filepath.ToSlash(relPath)
	q := url.Values{}
	q.Set("vfs", vfsName)
	q.Set("mode", "ro")
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", sqliteBusyTimeoutMS))
	q.Add("_pragma", "query_only(ON)")
	q.Add("_pragma", "locking_mode(EXCLUSIVE)")
	if immutable {
		q.Set("immutable", "1")
	}
	u := url.URL{
		Scheme:   "file",
		Opaque:   (&url.URL{Path: slashPath}).EscapedPath(),
		RawQuery: q.Encode(),
	}
	return u.String()
}

func runSQLiteQuery(ctx context.Context, relPath, vfsName string, immutable bool, fn func(ctx context.Context, db *sql.DB) error) error {
	uri := buildSQLiteReadOnlyURI(relPath, vfsName, immutable)
	db, err := sql.Open("sqlite", uri)
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	defer func() { _ = db.Close() }()

	qctx, cancel := context.WithTimeout(ctx, sqliteQueryTimeout)
	defer cancel()
	return fn(qctx, db)
}

func isSQLiteReadOnlyOrCantOpen(err error) bool {
	var sqErr *sqlite.Error
	if errors.As(err, &sqErr) {
		primary := sqErr.Code() & 0xff
		if primary == sqlite3.SQLITE_CANTOPEN || primary == sqlite3.SQLITE_READONLY {
			return true
		}
	}
	msg := strings.ToUpper(err.Error())
	return strings.Contains(msg, "SQLITE_CANTOPEN") || strings.Contains(msg, "SQLITE_READONLY")
}
