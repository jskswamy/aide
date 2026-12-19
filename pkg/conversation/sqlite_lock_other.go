//go:build !unix

package conversation

import (
	"os"
	"path/filepath"

	"modernc.org/sqlite/vfs"
)

func openVFSFileLock(_ *os.Root, _ string) (vfs.Locker, error) {
	return nil, nil
}

func openVFSReadOnlyFile(root *os.Root, rel string) (vfs.File, error) {
	f, _, err := openRegularInRoot(root, filepath.FromSlash(rel))
	if err != nil {
		return nil, err
	}
	return &readOnlyVFSFile{f: f}, nil
}

type readOnlyVFSFile struct {
	f *os.File
}

func (r *readOnlyVFSFile) ReadAt(p []byte, off int64) (int, error) {
	return r.f.ReadAt(p, off)
}

func (r *readOnlyVFSFile) WriteAt(_ []byte, _ int64) (int, error) {
	return 0, errReadOnlyVFS
}

func (r *readOnlyVFSFile) Close() error {
	return r.f.Close()
}

func (r *readOnlyVFSFile) Truncate(_ int64) error {
	return errReadOnlyVFS
}

func (r *readOnlyVFSFile) Sync(_ vfs.SyncFlag) error {
	return nil
}

func (r *readOnlyVFSFile) Size() (int64, error) {
	info, err := r.f.Stat()
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}
