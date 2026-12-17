package session

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jskswamy/aide/internal/fsutil"
)

var uuidCanonicalRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ValidateSessionID enforces canonical lowercase UUID (8-4-4-4-12) format
// to prevent path traversal or non-canonical filename aliasing.
func ValidateSessionID(id string) error {
	if !uuidCanonicalRE.MatchString(id) {
		return fmt.Errorf("%w: %q", ErrInvalidSessionID, id)
	}
	return nil
}

// DefaultSessionsDir returns $XDG_STATE_HOME/aide/sessions (defaulting to
// <homeDir>/.local/state/aide/sessions) without falling back to legacy paths.
// Returns "" if fsutil.StateDir(homeDir) cannot be resolved.
func DefaultSessionsDir(homeDir string) string {
	stateDir := fsutil.StateDir(homeDir)
	if stateDir == "" {
		return ""
	}
	return filepath.Join(stateDir, "sessions")
}

// Store manages persisted session files in a directory.
type Store struct {
	dir string
}

// NewStore creates a Store backed by dir.
// If dir is empty/whitespace, Store keeps an empty dir and fails closed on I/O.
func NewStore(dir string) *Store {
	if strings.TrimSpace(dir) == "" {
		return &Store{}
	}
	return &Store{dir: filepath.Clean(dir)}
}

var errEmptyStoreDir = errors.New("session store: directory is empty (set HOME or XDG_STATE_HOME)")

func (s *Store) requireDir() error {
	if s == nil || strings.TrimSpace(s.dir) == "" {
		return errEmptyStoreDir
	}
	return nil
}

// DefaultStore creates a Store under the current user's DefaultSessionsDir.
func DefaultStore() (*Store, error) {
	home, _ := os.UserHomeDir()
	dir := DefaultSessionsDir(home)
	if dir == "" {
		return nil, errors.New("session: cannot resolve aide state directory (set HOME or XDG_STATE_HOME)")
	}
	return NewStore(dir), nil
}

// Dir returns the store's backing directory path.
func (s *Store) Dir() string {
	return s.dir
}

// Path returns the validated JSON file path for session id.
func (s *Store) Path(id string) (string, error) {
	if err := s.requireDir(); err != nil {
		return "", err
	}
	if err := ValidateSessionID(id); err != nil {
		return "", err
	}
	p := filepath.Join(s.dir, id+".json")
	if filepath.Base(p) != id+".json" || filepath.Dir(p) != filepath.Clean(s.dir) {
		return "", fmt.Errorf("%w: %q", ErrInvalidSessionID, id)
	}
	return p, nil
}

// Save validates st and writes it atomically with 0600 permissions inside a 0700 dir.
func (s *Store) Save(st State) error {
	if err := s.requireDir(); err != nil {
		return err
	}
	if err := st.Validate(); err != nil {
		return err
	}
	p, err := s.Path(st.AideSessionID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("session: creating sessions dir: %w", err)
	}
	// #nosec G302 -- 0700 required for owner-only session directory
	if err := os.Chmod(s.dir, 0o700); err != nil {
		return fmt.Errorf("session: setting permissions on sessions dir: %w", err)
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("session: encoding state: %w", err)
	}
	data = append(data, '\n')
	if err := fsutil.AtomicWrite(p, data); err != nil {
		return fmt.Errorf("session: writing state: %w", err)
	}
	return nil
}

// Load reads and validates the session State for id.
func (s *Store) Load(id string) (State, error) {
	p, err := s.Path(id)
	if err != nil {
		return State{}, err
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return State{}, err
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		if errors.Is(err, ErrPlaintextSecret) || errors.Is(err, ErrCorrupt) {
			return State{}, err
		}
		return State{}, fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	if err := st.Validate(); err != nil {
		return State{}, err
	}
	if st.AideSessionID != id {
		return State{}, fmt.Errorf("%w: session ID mismatch (%q != %q)", ErrCorrupt, st.AideSessionID, id)
	}
	return st, nil
}

// Delete removes the session file for id, ignoring missing files.
func (s *Store) Delete(id string) error {
	p, err := s.Path(id)
	if err != nil {
		return err
	}
	err = os.Remove(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// List returns all valid session states sorted newest-first.
func (s *Store) List() ([]State, error) {
	if err := s.requireDir(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("session: reading sessions dir: %w", err)
	}

	var states []State
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		if ValidateSessionID(id) != nil {
			continue
		}
		st, err := s.Load(id)
		if err != nil {
			continue
		}
		states = append(states, st)
	}

	sort.Slice(states, func(i, j int) bool {
		return compareStateOrder(states[i], time.Time{}, states[j], time.Time{}) < 0
	})
	return states, nil
}

// Prune removes session files inactive for more than SessionTTL (30 days)
// and enforces at most MaxSessionsPerProject (20) files per project_root,
// skipping any session IDs listed in keepIDs.
func (s *Store) Prune(now time.Time, keepIDs ...string) (int, error) {
	if err := s.requireDir(); err != nil {
		return 0, err
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("session: reading sessions dir: %w", err)
	}

	keep := make(map[string]bool, len(keepIDs))
	for _, id := range keepIDs {
		if id != "" {
			keep[id] = true
		}
	}

	type pruneEntry struct {
		state   State
		modTime time.Time
		path    string
	}

	var deleted int
	byProject := make(map[string][]pruneEntry)

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		if ValidateSessionID(id) != nil {
			continue
		}
		p := filepath.Join(s.dir, name)
		var modTime time.Time
		if info, infoErr := entry.Info(); infoErr == nil {
			modTime = info.ModTime()
		}

		st, err := s.Load(id)
		if err != nil {
			if !modTime.IsZero() && now.Sub(modTime) > SessionTTL && !keep[id] {
				if os.Remove(p) == nil {
					deleted++
				}
			}
			continue
		}

		ts := st.UpdatedAt
		if ts.IsZero() {
			ts = st.CreatedAt
		}
		if ts.IsZero() {
			ts = modTime
		}
		if !ts.IsZero() && now.Sub(ts) > SessionTTL && !keep[st.AideSessionID] {
			if os.Remove(p) == nil {
				deleted++
			}
			continue
		}

		groupKey := cmp.Or(st.ProjectRoot, st.CWD)
		byProject[groupKey] = append(byProject[groupKey], pruneEntry{
			state:   st,
			modTime: modTime,
			path:    p,
		})
	}

	for _, group := range byProject {
		if len(group) <= MaxSessionsPerProject {
			continue
		}
		sort.Slice(group, func(i, j int) bool {
			return compareStateOrder(group[i].state, group[i].modTime, group[j].state, group[j].modTime) < 0
		})
		for _, item := range group[MaxSessionsPerProject:] {
			if keep[item.state.AideSessionID] {
				continue
			}
			if os.Remove(item.path) == nil {
				deleted++
			}
		}
	}

	return deleted, nil
}

// compareStateOrder sorts newest-first by (UpdatedAt desc, CreatedAt desc, modTime desc, AideSessionID desc).
func compareStateOrder(a State, aMod time.Time, b State, bMod time.Time) int {
	if !a.UpdatedAt.Equal(b.UpdatedAt) {
		if a.UpdatedAt.After(b.UpdatedAt) {
			return -1
		}
		return 1
	}
	if !a.CreatedAt.Equal(b.CreatedAt) {
		if a.CreatedAt.After(b.CreatedAt) {
			return -1
		}
		return 1
	}
	if !aMod.Equal(bMod) {
		if aMod.After(bMod) {
			return -1
		}
		return 1
	}
	return cmp.Compare(b.AideSessionID, a.AideSessionID)
}
