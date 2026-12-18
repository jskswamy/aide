package launcher

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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

	"github.com/jskswamy/aide/internal/fsutil"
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
// Falls back to os.TempDir() if XDG_RUNTIME_DIR is not a valid directory.
func NewRuntimeDir() (*RuntimeDir, error) {
	return newRuntimeDirIn(fsutil.RuntimeBaseDir())
}

// SandboxProfileBaseDir returns the aide-owned base directory for per-PID
// sandbox profile artifacts ($XDG_STATE_HOME/aide/runtime, defaulting to
// ~/.local/state/aide/runtime). Unlike macOS $TMPDIR (/var/folders/.../T),
// this directory is not swept by OS temp cleaners and is already denied to
// sandboxed agents by aide-control.
func SandboxProfileBaseDir(homeDir string) string {
	stateDir := fsutil.StateDir(homeDir)
	if stateDir == "" {
		return os.TempDir()
	}
	return filepath.Join(stateDir, "runtime")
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

// HeadlessQueryBaseDir returns the private 0700 parent directory (~/.local/run/aide)
// for ephemeral per-Ask() headless query scratch directories and Unix sockets.
func HeadlessQueryBaseDir(homeDir string) string {
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	return filepath.Join(homeDir, ".local", "run", "aide")
}

// NewHeadlessScratchDir creates a verified 0700 non-symlink hq-<pid>-<8hex>
// directory under HeadlessQueryBaseDir(homeDir).
func NewHeadlessScratchDir(homeDir string) (string, error) {
	base := HeadlessQueryBaseDir(homeDir)
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", fmt.Errorf("create headless query dir %s: %w", base, err)
	}
	info, err := os.Lstat(base)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("refusing non-directory or symlink headless query base %s", base)
	}
	if err := os.Chmod(base, 0o700); err != nil { // #nosec G302 -- directory requires 0o700 execute bit for traversal
		return "", fmt.Errorf("chmod headless query dir %s: %w", base, err)
	}
	var rnd [4]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return "", err
	}
	dir := filepath.Join(base, fmt.Sprintf("hq-%d-%s", os.Getpid(), hex.EncodeToString(rnd[:])))
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

// CleanStale removes any leftover aide-* directories in $XDG_RUNTIME_DIR (or
// os.TempDir()) and $XDG_STATE_HOME/aide/runtime/ that belong to processes
// that no longer exist, and prunes expired/excess session files under
// $XDG_STATE_HOME/aide/sessions. Called on startup to handle SIGKILL and
// direct-exec edge cases.
func CleanStale() error {
	base := fsutil.RuntimeBaseDir()
	err := CleanStaleIn(base)
	if home, herr := os.UserHomeDir(); herr == nil && home != "" {
		sbBase := SandboxProfileBaseDir(home)
		if sbBase != base {
			if sbErr := CleanStaleIn(sbBase); sbErr != nil && err == nil {
				err = sbErr
			}
		}
		hqBase := HeadlessQueryBaseDir(home)
		if hqBase != base && hqBase != sbBase {
			if hqErr := CleanStaleIn(hqBase); hqErr != nil && err == nil {
				err = hqErr
			}
		}
		if sessDir := session.DefaultSessionsDir(home); sessDir != "" {
			_, _ = session.NewStore(sessDir).Prune(time.Now())
		}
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
		pid, ok := parseStaleDirPID(name)
		if !ok {
			continue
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

// parseStaleDirPID extracts the owning PID from aide-<pid>, hq-<pid>-<hex>, or
// hq-sb-<pid>-<hex> runtime directory names.
func parseStaleDirPID(name string) (int, bool) {
	if rest, ok := strings.CutPrefix(name, "aide-"); ok {
		pid, err := strconv.Atoi(rest)
		return pid, err == nil && pid > 0
	}
	for _, prefix := range []string{"hq-sb-", "hq-"} {
		if rest, ok := strings.CutPrefix(name, prefix); ok {
			pidPart, _, hasDash := strings.Cut(rest, "-")
			if !hasDash {
				return 0, false
			}
			pid, err := strconv.Atoi(pidPart)
			return pid, err == nil && pid > 0
		}
	}
	return 0, false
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
