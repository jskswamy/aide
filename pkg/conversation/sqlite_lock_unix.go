//go:build unix

package conversation

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"modernc.org/sqlite/vfs"
)

// SQLite POSIX byte-range lock offsets (see SQLite os_unix.c and walformat.html):
//   - Main DB: PENDING_BYTE = 0x40000000, RESERVED_BYTE = 0x40000001,
//     SHARED_FIRST = 0x40000002, SHARED_SIZE = 510.
//   - WAL -shm: WAL_WRITE_LOCK (120), WAL_CKPT_LOCK (121),
//     WAL_RECOVER_LOCK (122), WAL_READ_LOCK(0..4) (123..127).
const (
	sqlitePendingByte  int64 = 0x40000000
	sqliteReservedByte int64 = 0x40000001
	sqliteSharedFirst  int64 = 0x40000002
	sqliteSharedSize   int64 = 510

	sqliteWALLockStart int64 = 120 // WAL_WRITE_LOCK through WAL_READ_LOCK(4)
	sqliteWALLockSpan  int64 = 8
)

type inodeKey struct {
	dev uint64
	ino uint64
}

type sharedInode struct {
	f             *os.File
	refs          int
	lockRefs      int
	deferredClose []*os.File
}

var (
	inodeRegistryMu sync.Mutex
	inodeRegistry   = make(map[inodeKey]*sharedInode)
)

func fileInodeKey(info os.FileInfo) (inodeKey, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return inodeKey{}, false
	}
	// #nosec G115 -- Stat_t.Dev is int32 on darwin and uint64 on linux; bit pattern is an opaque map key.
	return inodeKey{dev: uint64(st.Dev), ino: uint64(st.Ino)}, true
}

// acquireSharedInode opens rel inside root via openRegularInRoot and tracks
// the open descriptor by (dev, ino) so concurrent readers in this process share
// lock ownership and never drop another reader's POSIX F_SETLK locks on close.
func acquireSharedInode(root *os.Root, rel string) (inodeKey, *sharedInode, error) {
	f, info, err := openRegularInRoot(root, filepath.FromSlash(rel))
	if err != nil {
		return inodeKey{}, nil, err
	}
	key, ok := fileInodeKey(info)
	if !ok {
		// Fallback without inode deduplication (should not happen on unix).
		return inodeKey{}, &sharedInode{f: f, refs: 1}, nil
	}

	inodeRegistryMu.Lock()
	defer inodeRegistryMu.Unlock()
	if existing, exists := inodeRegistry[key]; exists {
		existing.refs++
		// On POSIX, closing any fd referring to a locked inode releases all
		// process F_SETLK locks on that inode. Defer closing the extra fd until
		// lockRefs reaches 0.
		if existing.lockRefs > 0 {
			existing.deferredClose = append(existing.deferredClose, f)
		} else {
			_ = f.Close()
		}
		return key, existing, nil
	}
	entry := &sharedInode{f: f, refs: 1}
	inodeRegistry[key] = entry
	return key, entry, nil
}

func releaseSharedInode(key inodeKey, entry *sharedInode) error {
	if entry == nil {
		return nil
	}
	inodeRegistryMu.Lock()
	defer inodeRegistryMu.Unlock()

	entry.refs--
	if entry.refs > 0 {
		return nil
	}
	delete(inodeRegistry, key)
	var firstErr error
	for _, df := range entry.deferredClose {
		if err := df.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	entry.deferredClose = nil
	if entry.f != nil {
		if err := entry.f.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		entry.f = nil
	}
	return firstErr
}

func flushDeferredClosesLocked(entry *sharedInode) {
	if entry.lockRefs != 0 || len(entry.deferredClose) == 0 {
		return
	}
	for _, df := range entry.deferredClose {
		_ = df.Close()
	}
	entry.deferredClose = nil
}

func openVFSReadOnlyFile(root *os.Root, rel string) (vfs.File, error) {
	key, entry, err := acquireSharedInode(root, rel)
	if err != nil {
		return nil, err
	}
	return &unixSharedVFSFile{key: key, entry: entry}, nil
}

type unixSharedVFSFile struct {
	key   inodeKey
	entry *sharedInode
	once  sync.Once
}

func (r *unixSharedVFSFile) ReadAt(p []byte, off int64) (int, error) {
	return r.entry.f.ReadAt(p, off)
}

func (r *unixSharedVFSFile) WriteAt(_ []byte, _ int64) (int, error) {
	return 0, errReadOnlyVFS
}

func (r *unixSharedVFSFile) Close() error {
	var err error
	r.once.Do(func() {
		err = releaseSharedInode(r.key, r.entry)
	})
	return err
}

func (r *unixSharedVFSFile) Truncate(_ int64) error {
	return errReadOnlyVFS
}

func (r *unixSharedVFSFile) Sync(_ vfs.SyncFlag) error {
	return nil
}

func (r *unixSharedVFSFile) Size() (int64, error) {
	info, err := r.entry.f.Stat()
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

type unixSQLiteLocker struct {
	dbKey    inodeKey
	dbEntry  *sharedInode
	shmKey   inodeKey
	shmEntry *sharedInode // nil when no -shm sidecar exists
	level    vfs.LockLevel
	closed   bool
}

func openVFSFileLock(root *os.Root, rel string) (vfs.Locker, error) {
	dbKey, dbEntry, err := acquireSharedInode(root, rel)
	if err != nil {
		return nil, err
	}
	shmKey, shmEntry, shmErr := acquireSharedInode(root, rel+"-shm")
	if shmErr != nil && !errors.Is(shmErr, os.ErrNotExist) {
		_ = releaseSharedInode(dbKey, dbEntry)
		return nil, shmErr
	}
	return &unixSQLiteLocker{
		dbKey:    dbKey,
		dbEntry:  dbEntry,
		shmKey:   shmKey,
		shmEntry: shmEntry,
		level:    vfs.LockNone,
	}, nil
}

func fcntlSetLock(fd uintptr, lockType int16, start, length int64) error {
	fl := syscall.Flock_t{
		Type:   lockType,
		Whence: 0, // SEEK_SET
		Start:  start,
		Len:    length,
	}
	err := syscall.FcntlFlock(fd, syscall.F_SETLK, &fl)
	if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EACCES) {
		return vfs.ErrBusy
	}
	return err
}

func (l *unixSQLiteLocker) Lock(level vfs.LockLevel) error {
	if level <= l.level {
		return nil
	}
	if l.level == vfs.LockNone {
		inodeRegistryMu.Lock()
		defer inodeRegistryMu.Unlock()

		// Only call F_SETLK when transitioning 0 -> 1 lockRefs on each inode so
		// concurrent readers in this process share lock ownership safely.
		if l.dbEntry.lockRefs == 0 {
			if err := fcntlSetLock(l.dbEntry.f.Fd(), syscall.F_RDLCK, sqlitePendingByte, 1); err != nil {
				return err
			}
			sharedErr := fcntlSetLock(l.dbEntry.f.Fd(), syscall.F_RDLCK, sqliteSharedFirst, sqliteSharedSize)
			_ = fcntlSetLock(l.dbEntry.f.Fd(), syscall.F_UNLCK, sqlitePendingByte, 1)
			if sharedErr != nil {
				return sharedErr
			}
		}
		l.dbEntry.lockRefs++

		if l.shmEntry != nil {
			if l.shmEntry.lockRefs == 0 {
				// Hold F_RDLCK across WAL_WRITE_LOCK (120), WAL_CKPT_LOCK (121),
				// WAL_RECOVER_LOCK (122), and WAL_READ_LOCK(0..4) (123..127) so
				// external writers cannot checkpoint or restart/reuse WAL frames
				// while our read transaction is active.
				if err := fcntlSetLock(l.shmEntry.f.Fd(), syscall.F_RDLCK, sqliteWALLockStart, sqliteWALLockSpan); err != nil {
					l.dbEntry.lockRefs--
					if l.dbEntry.lockRefs == 0 {
						_ = fcntlSetLock(l.dbEntry.f.Fd(), syscall.F_UNLCK, sqliteSharedFirst, sqliteSharedSize)
						flushDeferredClosesLocked(l.dbEntry)
					}
					return err
				}
			}
			l.shmEntry.lockRefs++
		}
	}
	l.level = level
	return nil
}

func (l *unixSQLiteLocker) Unlock(level vfs.LockLevel) error {
	if level >= l.level {
		return nil
	}
	if level == vfs.LockNone {
		inodeRegistryMu.Lock()
		defer inodeRegistryMu.Unlock()

		var firstErr error
		if l.shmEntry != nil && l.shmEntry.lockRefs > 0 {
			l.shmEntry.lockRefs--
			if l.shmEntry.lockRefs == 0 {
				if err := fcntlSetLock(l.shmEntry.f.Fd(), syscall.F_UNLCK, sqliteWALLockStart, sqliteWALLockSpan); err != nil {
					firstErr = err
				}
				flushDeferredClosesLocked(l.shmEntry)
			}
		}
		if l.dbEntry != nil && l.dbEntry.lockRefs > 0 {
			l.dbEntry.lockRefs--
			if l.dbEntry.lockRefs == 0 {
				if err := fcntlSetLock(l.dbEntry.f.Fd(), syscall.F_UNLCK, sqliteSharedFirst, sqliteSharedSize); err != nil && firstErr == nil {
					firstErr = err
				}
				flushDeferredClosesLocked(l.dbEntry)
			}
		}
		l.level = vfs.LockNone
		return firstErr
	}
	l.level = level
	return nil
}

func (l *unixSQLiteLocker) CheckReserved() (bool, error) {
	fl := syscall.Flock_t{
		Type:   syscall.F_WRLCK,
		Whence: 0, // SEEK_SET
		Start:  sqliteReservedByte,
		Len:    1,
	}
	if err := syscall.FcntlFlock(l.dbEntry.f.Fd(), syscall.F_GETLK, &fl); err != nil {
		return false, err
	}
	return fl.Type != syscall.F_UNLCK, nil
}

func (l *unixSQLiteLocker) Close() error {
	if l.closed {
		return nil
	}
	l.closed = true
	_ = l.Unlock(vfs.LockNone)
	var firstErr error
	if l.shmEntry != nil {
		if err := releaseSharedInode(l.shmKey, l.shmEntry); err != nil {
			firstErr = err
		}
		l.shmEntry = nil
	}
	if l.dbEntry != nil {
		if err := releaseSharedInode(l.dbKey, l.dbEntry); err != nil && firstErr == nil {
			firstErr = err
		}
		l.dbEntry = nil
	}
	return firstErr
}
