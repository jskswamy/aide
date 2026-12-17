package trust

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/jskswamy/aide/internal/fsutil"
)

var errApprovalStoreBaseDir = errors.New("trust: approval store base directory must be an absolute path (set HOME or XDG_DATA_HOME)")

// ApprovalStore is a content-addressed set backed by a directory of files.
// It provides storage for the trust and consent aggregates under the User
// Approval bounded context.
type ApprovalStore struct {
	baseDir string
}

// ApprovalRecord is the result of reading a key from an ApprovalStore.
type ApprovalRecord struct {
	Key     string
	Body    []byte
	ModTime time.Time
}

// NewApprovalStore creates an ApprovalStore rooted at baseDir. The directory
// is created on first write. When baseDir is empty or relative, all store
// operations fail closed without touching the working directory.
func NewApprovalStore(baseDir string) *ApprovalStore {
	return &ApprovalStore{baseDir: baseDir}
}

func (s *ApprovalStore) validateBaseDir() error {
	if s == nil || !filepath.IsAbs(s.baseDir) {
		return errApprovalStoreBaseDir
	}
	return nil
}

// Sub returns an ApprovalStore rooted at baseDir/name. It is the canonical way
// for sibling aggregates (trust, deny, consent, ...) to share an XDG root
// without each one re-implementing filepath.Join wiring. If s is nil or its
// baseDir is not absolute, Sub returns a fail-closed empty ApprovalStore.
func (s *ApprovalStore) Sub(name string) *ApprovalStore {
	if s.validateBaseDir() != nil {
		return &ApprovalStore{}
	}
	return &ApprovalStore{baseDir: filepath.Join(s.baseDir, name)}
}

// DefaultRoot returns XDG_DATA_HOME/aide (or ~/.local/share/aide when
// XDG_DATA_HOME is unset or relative), or "" when no absolute root can be
// resolved. Aggregates should nest their namespaces underneath this root.
func DefaultRoot() string {
	return defaultRootFrom(os.Getenv("XDG_DATA_HOME"), os.Getenv("HOME"), os.UserHomeDir, func() (string, error) {
		u, err := user.Current()
		if err != nil {
			return "", err
		}
		return u.HomeDir, nil
	})
}

func defaultRootFrom(xdgDataHome, envHome string, homeFn, passwdHomeFn func() (string, error)) string {
	if xdg := strings.TrimSpace(xdgDataHome); xdg != "" && filepath.IsAbs(xdg) {
		return filepath.Join(filepath.Clean(xdg), "aide")
	}
	for _, resolve := range []func() (string, error){
		homeFn,
		func() (string, error) { return envHome, nil },
		passwdHomeFn,
	} {
		if resolve == nil {
			continue
		}
		if home, err := resolve(); err == nil {
			if trimmed := strings.TrimSpace(home); trimmed != "" && filepath.IsAbs(trimmed) {
				return filepath.Join(filepath.Clean(trimmed), ".local", "share", "aide")
			}
		}
	}
	return ""
}

// Has reports whether a record with the given key exists.
func (s *ApprovalStore) Has(key string) bool {
	if s.validateBaseDir() != nil {
		return false
	}
	_, err := os.Stat(filepath.Join(s.baseDir, key))
	return err == nil
}

// Add writes body to the record at key, creating the base directory if
// needed. Add is idempotent: re-adding the same key overwrites the body.
func (s *ApprovalStore) Add(key string, body []byte) error {
	if err := s.validateBaseDir(); err != nil {
		return err
	}
	if key == "" {
		return errors.New("trust: empty approval key")
	}
	if err := os.MkdirAll(s.baseDir, 0o700); err != nil {
		return err
	}
	return fsutil.AtomicWrite(filepath.Join(s.baseDir, key), body)
}

// Remove deletes the record for key. Missing keys are a no-op.
func (s *ApprovalStore) Remove(key string) error {
	if err := s.validateBaseDir(); err != nil {
		return err
	}
	err := os.Remove(filepath.Join(s.baseDir, key))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// Read returns the record for key, or os.ErrNotExist if absent.
func (s *ApprovalStore) Read(key string) (ApprovalRecord, error) {
	if err := s.validateBaseDir(); err != nil {
		return ApprovalRecord{}, err
	}
	path := filepath.Join(s.baseDir, key)
	body, err := os.ReadFile(path)
	if err != nil {
		return ApprovalRecord{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return ApprovalRecord{}, err
	}
	return ApprovalRecord{Key: key, Body: body, ModTime: info.ModTime()}, nil
}

// List returns all records in the store sorted by key. An empty store
// returns an empty (non-nil) slice.
func (s *ApprovalStore) List() ([]ApprovalRecord, error) {
	if err := s.validateBaseDir(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(s.baseDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []ApprovalRecord{}, nil
		}
		return nil, err
	}
	keys := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		keys = append(keys, e.Name())
	}
	sort.Strings(keys)
	out := make([]ApprovalRecord, 0, len(keys))
	for _, k := range keys {
		rec, err := s.Read(k)
		if err != nil {
			continue // skip unreadable records
		}
		out = append(out, rec)
	}
	return out, nil
}
