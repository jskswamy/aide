package launcher

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/session"
)

// RuntimeDir manages an ephemeral directory for aide's runtime files.
type RuntimeDir struct {
	path    string
	pid     int
	once    sync.Once
	cleaned bool
}

// NewRuntimeDir creates a new runtime directory at
// $XDG_RUNTIME_DIR/aide-<pid>/ with mode 0700.
// Falls back to os.TempDir() if XDG_RUNTIME_DIR is not set.
func NewRuntimeDir() (*RuntimeDir, error) {
	base := os.Getenv("XDG_RUNTIME_DIR")
	if base == "" {
		base = os.TempDir()
	} else if info, err := os.Lstat(base); err == nil && info.Mode()&os.ModeSymlink != 0 {
		// Canonicalize symlinked XDG_RUNTIME_DIR while leaving system /var/folders
		// and os.TempDir() prefixes intact (handled natively by Seatbelt guards).
		if resolved, rerr := filepath.EvalSymlinks(base); rerr == nil && resolved != "" {
			base = resolved
		}
	}
	return newRuntimeDirIn(base)
}

// SandboxProfileBaseDir returns the aide-owned base directory for per-PID
// sandbox profile artifacts ($XDG_STATE_HOME/aide/runtime, defaulting to
// ~/.local/state/aide/runtime). Unlike macOS $TMPDIR (/var/folders/.../T),
// this directory is not swept by OS temp cleaners and is already denied to
// sandboxed agents by aide-control.
func SandboxProfileBaseDir(homeDir string) string {
	if homeDir == "" {
		var err error
		homeDir, err = os.UserHomeDir()
		if err != nil || homeDir == "" {
			return os.TempDir()
		}
	}
	stateHome := homepath.XDG(os.Getenv("XDG_STATE_HOME"), homeDir, ".local/state")
	return filepath.Join(stateHome, "aide", "runtime")
}

// NewSandboxProfileDir creates a per-PID directory under SandboxProfileBaseDir
// with mode 0700 for storing Seatbelt/sandbox profiles across hot restarts.
func NewSandboxProfileDir(homeDir string) (*RuntimeDir, error) {
	return newRuntimeDirIn(SandboxProfileBaseDir(homeDir))
}

func newRuntimeDirIn(base string) (*RuntimeDir, error) {
	pid := os.Getpid()
	dirPath := filepath.Join(base, fmt.Sprintf("aide-%d", pid))

	// If it already exists (stale from PID wraparound), remove it first.
	if _, err := os.Lstat(dirPath); err == nil {
		if err := os.RemoveAll(dirPath); err != nil {
			return nil, fmt.Errorf("failed to remove existing runtime dir %s: %w", dirPath, err)
		}
	}

	if err := EnsureRuntimeDir(dirPath); err != nil {
		return nil, err
	}

	return &RuntimeDir{
		path: dirPath,
		pid:  pid,
	}, nil
}

// EnsureRuntimeDir verifies dirPath is a real directory (never a symlink) with
// mode 0700, recreating it if it was removed externally (e.g. OS temp cleaner),
// and refreshes its mtime so active sessions stay fresh.
func EnsureRuntimeDir(dirPath string) error {
	if dirPath == "" {
		return errors.New("empty runtime dir path")
	}
	info, err := os.Lstat(dirPath)
	switch {
	case err == nil:
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("runtime dir %s is not a real directory", dirPath)
		}
	case os.IsNotExist(err):
		if mkErr := os.MkdirAll(dirPath, 0o700); mkErr != nil {
			return fmt.Errorf("failed to create runtime dir %s: %w", dirPath, mkErr)
		}
	default:
		return fmt.Errorf("stat runtime dir %s: %w", dirPath, err)
	}

	// #nosec G302 -- 0700 required for owner to traverse directory
	if err := os.Chmod(dirPath, 0o700); err != nil {
		return fmt.Errorf("failed to set permissions on runtime dir %s: %w", dirPath, err)
	}
	now := time.Now()
	_ = os.Chtimes(dirPath, now, now)
	return nil
}

// Ensure idempotently ensures r's directory still exists with mode 0700.
func (r *RuntimeDir) Ensure() error {
	if r == nil {
		return errors.New("nil runtime dir")
	}
	return EnsureRuntimeDir(r.path)
}

// Path returns the runtime directory path.
func (r *RuntimeDir) Path() string {
	return r.path
}

// Cleanup removes the runtime directory and all its contents.
// Safe to call multiple times.
func (r *RuntimeDir) Cleanup() error {
	var cleanupErr error
	r.once.Do(func() {
		cleanupErr = os.RemoveAll(r.path)
		r.cleaned = true
	})
	return cleanupErr
}

// RegisterSignalHandlers sets up signal handlers for SIGTERM, SIGINT,
// SIGQUIT, and SIGHUP that trigger Cleanup on r (and any extra RuntimeDirs)
// before exit. Returns a cancel function to deregister the handlers.
func (r *RuntimeDir) RegisterSignalHandlers(extra ...*RuntimeDir) context.CancelFunc {
	ctx, cancel := context.WithCancel(context.Background()) // #nosec G118 -- cancel is returned to caller
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGHUP)

	go func() {
		select {
		case sig := <-sigCh:
			if err := r.Cleanup(); err != nil {
				log.Printf("aide: failed to clean runtime dir on signal: %v", err)
			}
			for _, d := range extra {
				if d == nil {
					continue
				}
				if err := d.Cleanup(); err != nil {
					log.Printf("aide: failed to clean sandbox profile dir on signal: %v", err)
				}
			}
			signal.Stop(sigCh)
			// Re-raise signal for default behavior
			p, _ := os.FindProcess(os.Getpid())
			_ = p.Signal(sig)
		case <-ctx.Done():
			signal.Stop(sigCh)
		}
	}()

	return cancel
}

// CleanStale removes any leftover aide-* directories in $XDG_RUNTIME_DIR (or
// os.TempDir()) and $XDG_STATE_HOME/aide/runtime/ that belong to processes
// that no longer exist, and prunes expired/excess session files under
// $XDG_STATE_HOME/aide/sessions. Called on startup to handle SIGKILL and
// direct-exec edge cases.
func CleanStale() error {
	base := os.Getenv("XDG_RUNTIME_DIR")
	if base == "" {
		base = os.TempDir()
	}
	err := CleanStaleIn(base)
	if home, herr := os.UserHomeDir(); herr == nil && home != "" {
		sbBase := SandboxProfileBaseDir(home)
		if sbBase != base {
			if sbErr := CleanStaleIn(sbBase); sbErr != nil && err == nil {
				err = sbErr
			}
		}
		_, _ = session.NewStore(session.DefaultSessionsDir(home)).Prune(time.Now())
	}
	return err
}

// CleanStaleIn removes stale aide-* directories from the given base directory.
func CleanStaleIn(base string) error {
	entries, err := os.ReadDir(base)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("failed to read base dir %s: %w", base, err)
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasPrefix(name, "aide-") {
			continue
		}
		pidStr := strings.TrimPrefix(name, "aide-")
		pid, err := strconv.Atoi(pidStr)
		if err != nil {
			continue // not a valid aide runtime dir
		}

		if isProcessAlive(pid) {
			continue
		}

		dirPath := filepath.Join(base, name)
		if err := os.RemoveAll(dirPath); err != nil {
			log.Printf("aide: failed to clean stale runtime dir %s: %v", dirPath, err)
		}
	}

	return nil
}

// isProcessAlive checks if a process with the given PID is still running.
func isProcessAlive(pid int) bool {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	// Signal 0 checks if the process exists without actually sending a signal
	err = proc.Signal(syscall.Signal(0))
	return err == nil
}
