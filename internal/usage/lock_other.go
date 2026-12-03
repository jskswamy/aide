//go:build !unix

package usage

import (
	"context"
	"fmt"
	"sync"
	"time"
)

const (
	lockFileName    = "refresh.lock"
	defaultLockWait = 45 * time.Second
)

var nonUnixLockMu sync.Mutex

type fileLock struct {
	held bool
}

func tryLock(_ string) (*fileLock, bool, error) {
	if !nonUnixLockMu.TryLock() {
		return nil, false, nil
	}
	return &fileLock{held: true}, true, nil
}

func acquireLockWithWait(ctx context.Context, lockPath string, maxWait time.Duration, onBusy func()) (*fileLock, error) {
	if maxWait <= 0 {
		maxWait = defaultLockWait
	}
	deadline := time.Now().Add(maxWait)
	notified := false
	for {
		fl, ok, err := tryLock(lockPath)
		if err != nil {
			return nil, err
		}
		if ok {
			return fl, nil
		}
		if !notified && onBusy != nil {
			notified = true
			onBusy()
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timed out after %s waiting for usage refresh lock", maxWait)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func (l *fileLock) Unlock() error {
	if l != nil && l.held {
		l.held = false
		nonUnixLockMu.Unlock()
	}
	return nil
}

// IsRefreshInFlight reports whether an in-process refresh lock is currently held.
func IsRefreshInFlight(_ string) bool {
	if nonUnixLockMu.TryLock() {
		nonUnixLockMu.Unlock()
		return false
	}
	return true
}
