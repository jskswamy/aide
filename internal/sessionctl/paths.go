// Package sessionctl implements daemonless per-instance discovery and
// HTTP-over-Unix session control (ctl/<pid>/{meta.json,api.sock}) and
// ui-bridge.key HMAC confirmation verification for aide.
package sessionctl

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/jskswamy/aide/internal/fsutil"
)

const (
	// CtlDirName is the subdirectory under stateDir holding per-PID control dirs.
	CtlDirName = "ctl"
	// MetaFileName is the per-instance discovery metadata file.
	MetaFileName = "meta.json"
	// SocketFileName is the per-instance Unix domain socket filename.
	SocketFileName = "api.sock"
	// UIBridgeKeyFileName is the HMAC signing key shared with external UI bridges.
	UIBridgeKeyFileName = "ui-bridge.key"
)

// DefaultStateDir returns $XDG_STATE_HOME/aide (defaulting to
// <homeDir>/.local/state/aide).
func DefaultStateDir(homeDir string) string {
	return fsutil.StateDir(homeDir)
}

// CtlDir returns <stateDir>/ctl.
func CtlDir(stateDir string) string {
	return filepath.Join(filepath.Clean(stateDir), CtlDirName)
}

// InstanceDir returns <stateDir>/ctl/<pid>.
func InstanceDir(stateDir string, pid int) string {
	return filepath.Join(CtlDir(stateDir), strconv.Itoa(pid))
}

// MetaPath returns <stateDir>/ctl/<pid>/meta.json.
func MetaPath(stateDir string, pid int) string {
	return filepath.Join(InstanceDir(stateDir, pid), MetaFileName)
}

// SocketPath returns <stateDir>/ctl/<pid>/api.sock.
func SocketPath(stateDir string, pid int) string {
	return filepath.Join(InstanceDir(stateDir, pid), SocketFileName)
}

// UIBridgeKeyPath returns <stateDir>/ui-bridge.key.
func UIBridgeKeyPath(stateDir string) string {
	return filepath.Join(filepath.Clean(stateDir), UIBridgeKeyFileName)
}

func maxUnixSocketPathLen() int {
	var sa syscall.RawSockaddrUnix
	return len(sa.Path) - 1
}

// ValidateSocketPath verifies that sockPath fits within the OS sockaddr_un.sun_path
// limit (103 bytes on Darwin, 107 on Linux). It never falls back to /tmp.
func ValidateSocketPath(sockPath string) error {
	if sockPath == "" {
		return fmt.Errorf("sessionctl: empty socket path")
	}
	limit := maxUnixSocketPathLen()
	if len(sockPath) > limit {
		return fmt.Errorf("sessionctl: socket path length %d exceeds OS sun_path limit %d (%q)", len(sockPath), limit, sockPath)
	}
	return nil
}

func validateStateDir(stateDir string) error {
	if strings.TrimSpace(stateDir) == "" || !filepath.IsAbs(stateDir) {
		return fmt.Errorf("sessionctl: state directory %q is unset or relative (set HOME or XDG_STATE_HOME)", stateDir)
	}
	return nil
}

func ensureOwnerDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("sessionctl: creating directory %q: %w", dir, err)
	}
	// #nosec G302 -- 0700 required for owner-only sessionctl directory
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("sessionctl: setting 0700 permissions on %q: %w", dir, err)
	}
	return nil
}
