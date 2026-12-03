//go:build unix

package usage

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

const (
	lockFileName      = "refresh.lock"
	lockPollInterval  = 150 * time.Millisecond
	defaultLockWait   = 45 * time.Second
)

type fileLock struct {
	fd int
}

// tryLock attempts a non-blocking exclusive flock on lockPath using
// O_CLOEXEC|O_NOFOLLOW so child processes never inherit the lock FD and
// symlinks are rejected.
func tryLock(lockPath string) (*fileLock, bool, error) {
	fd, err := unix.Open(lockPath, unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, false, fmt.Errorf("opening lock %q: %w", lockPath, err)
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = unix.Close(fd)
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("locking %q: %w", lockPath, err)
	}
	return &fileLock{fd: fd}, true, nil
}

// acquireLockWithWait polls tryLock until acquired, ctx cancels, or maxWait elapses.
func acquireLockWithWait(ctx context.Context, lockPath string, maxWait time.Duration, onBusy func()) (*fileLock, error) {
	if maxWait <= 0 {
		maxWait = defaultLockWait
	}
	deadline := time.Now().Add(maxWait)
	notified := false
	for {
		fl, acquired, err := tryLock(lockPath)
		if err != nil {
			return nil, err
		}
		if acquired {
			return fl, nil
		}
		if !notified && onBusy != nil {
			notified = true
			onBusy()
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timed out after %s waiting for usage refresh lock", maxWait)
		}
		timer := time.NewTimer(lockPollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func (l *fileLock) Unlock() error {
	if l == nil || l.fd < 0 {
		return nil
	}
	fd := l.fd
	l.fd = -1
	uErr := unix.Flock(fd, unix.LOCK_UN)
	cErr := unix.Close(fd)
	if uErr != nil {
		return uErr
	}
	return cErr
}

// IsRefreshInFlight probes refresh.lock read-only (never creating directories
// or lockfiles) to report whether another process currently holds the refresh
// lock.
func IsRefreshInFlight(cacheDir string) bool {
	if cacheDir == "" {
		return false
	}
	lockPath := filepath.Join(cacheDir, lockFileName)
	fd, err := unix.Open(lockPath, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return false
	}
	defer func() { _ = unix.Close(fd) }()
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN)
	}
	_ = unix.Flock(fd, unix.LOCK_UN)
	return false
}
