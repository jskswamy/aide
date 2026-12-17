package sessionctl

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// MinUIBridgeKeyLen is the minimum trimmed byte length required for ui-bridge.key.
const MinUIBridgeKeyLen = 32

const uiBridgeRandomBytes = 32

// EnsureUIBridgeKey ensures <stateDir>/ui-bridge.key exists with 0600 permissions
// inside a 0700 stateDir. If a valid key (>=32 trimmed bytes) already exists, it
// enforces 0600 permissions and returns the trimmed key without overwriting it.
// Concurrent initializations and short/corrupt key replacements serialize via
// advisory flock and atomic link/rename so all callers converge on one key.
func EnsureUIBridgeKey(stateDir string) ([]byte, error) {
	if err := validateStateDir(stateDir); err != nil {
		return nil, err
	}
	if err := ensureOwnerDir(stateDir); err != nil {
		return nil, err
	}
	lockPath := filepath.Join(filepath.Clean(stateDir), ".ui-bridge.lock")
	// #nosec G304 -- lockPath is derived from trusted stateDir
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("sessionctl: opening key lock %q: %w", lockPath, err)
	}
	defer func() { _ = lockFile.Close() }()
	if err := unix.Flock(int(lockFile.Fd()), unix.LOCK_EX); err != nil { // #nosec G115 -- file fd fits in int
		return nil, fmt.Errorf("sessionctl: locking key file %q: %w", lockPath, err)
	}
	defer func() { _ = unix.Flock(int(lockFile.Fd()), unix.LOCK_UN) }() // #nosec G115 -- file fd fits in int

	keyPath := UIBridgeKeyPath(stateDir)
	if info, lerr := os.Lstat(keyPath); lerr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("sessionctl: ui-bridge.key %q must not be a symlink", keyPath)
		}
		if existing, err := ReadUIBridgeKey(stateDir); err == nil {
			if chErr := os.Chmod(keyPath, 0o600); chErr != nil {
				return nil, fmt.Errorf("sessionctl: setting permissions on %q: %w", keyPath, chErr)
			}
			return existing, nil
		}
		// Existing regular file is corrupt or shorter than MinUIBridgeKeyLen:
		// replace atomically via 0600 temp file + rename while holding flock.
		return writeTempAndPublishKey(stateDir, keyPath, true)
	} else if !errors.Is(lerr, os.ErrNotExist) {
		return nil, fmt.Errorf("sessionctl: stat %q: %w", keyPath, lerr)
	}

	return writeTempAndPublishKey(stateDir, keyPath, false)
}

func writeTempAndPublishKey(stateDir, keyPath string, replace bool) ([]byte, error) {
	key, err := generateUIBridgeKey()
	if err != nil {
		return nil, err
	}

	tmp, err := os.CreateTemp(stateDir, ".ui-bridge-*")
	if err != nil {
		return nil, fmt.Errorf("sessionctl: creating temp key file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("sessionctl: chmod temp key file: %w", err)
	}
	if _, err := tmp.Write(key); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("sessionctl: writing temp key file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("sessionctl: closing temp key file: %w", err)
	}

	if replace {
		if err := os.Rename(tmpPath, keyPath); err != nil {
			return nil, fmt.Errorf("sessionctl: replacing ui-bridge.key: %w", err)
		}
		cleanupTmp = false
		return key, nil
	}

	if err := os.Link(tmpPath, keyPath); err != nil {
		if errors.Is(err, os.ErrExist) {
			return ReadUIBridgeKey(stateDir)
		}
		return nil, fmt.Errorf("sessionctl: linking ui-bridge.key: %w", err)
	}
	_ = os.Remove(tmpPath)
	cleanupTmp = false
	return key, nil
}

func generateUIBridgeKey() ([]byte, error) {
	raw := make([]byte, uiBridgeRandomBytes)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("sessionctl: generating random bridge key: %w", err)
	}
	out := make([]byte, hex.EncodedLen(len(raw)))
	hex.Encode(out, raw)
	return out, nil
}

// ReadUIBridgeKey reads <stateDir>/ui-bridge.key without creating it.
// Returns an error if the file is missing or shorter than MinUIBridgeKeyLen after trimming.
func ReadUIBridgeKey(stateDir string) ([]byte, error) {
	if err := validateStateDir(stateDir); err != nil {
		return nil, err
	}
	keyPath := UIBridgeKeyPath(stateDir)
	raw, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < MinUIBridgeKeyLen {
		return nil, fmt.Errorf("sessionctl: ui-bridge.key length %d is below minimum %d", len(trimmed), MinUIBridgeKeyLen)
	}
	return trimmed, nil
}

// SHA256Hex returns the lowercase hexadecimal SHA-256 digest of data.
func SHA256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// SignApply computes HMAC-SHA256(bytes.TrimSpace(key), "<aidePID>:<hashHex>")
// and returns the lowercase hexadecimal signature.
func SignApply(key []byte, aidePID int, hashHex string) string {
	trimmed := bytes.TrimSpace(key)
	mac := hmac.New(sha256.New, trimmed)
	_, _ = fmt.Fprintf(mac, "%d:%s", aidePID, hashHex)
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyApplyHMAC verifies macHex against SignApply(key, aidePID, hashHex)
// in constant time using hmac.Equal.
func VerifyApplyHMAC(key []byte, aidePID int, hashHex, macHex string) bool {
	trimmed := bytes.TrimSpace(key)
	if len(trimmed) < MinUIBridgeKeyLen || aidePID <= 0 || hashHex == "" {
		return false
	}
	got, err := hex.DecodeString(strings.TrimSpace(macHex))
	if err != nil || len(got) != sha256.Size {
		return false
	}
	mac := hmac.New(sha256.New, trimmed)
	_, _ = fmt.Fprintf(mac, "%d:%s", aidePID, hashHex)
	expected := mac.Sum(nil)
	return hmac.Equal(got, expected)
}
