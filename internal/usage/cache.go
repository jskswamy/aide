package usage

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/fsutil"
)

const (
	// CacheSchemaVersion is the on-disk snapshot format version.
	CacheSchemaVersion = 1

	cacheDirName     = "usage"
	snapshotsDirName = "snapshots"
	staleTempMaxAge  = 10 * time.Minute
)

// CachedSnapshot is the on-disk JSON envelope persisted per usage scope.
type CachedSnapshot struct {
	SchemaVersion     int       `json:"schema_version"`
	Scope             Scope     `json:"scope"`
	ConfigFingerprint string    `json:"config_fingerprint"`
	UpdatedAt         time.Time `json:"updated_at,omitempty"`
	LastAttemptAt     time.Time `json:"last_attempt_at,omitempty"`
	LastError         string    `json:"last_error,omitempty"`
	Report            Report    `json:"report"`
}

// CacheDir returns <stateDir>/usage (or "" when stateDir is empty).
func CacheDir(stateDir string) string {
	if strings.TrimSpace(stateDir) == "" {
		return ""
	}
	return filepath.Join(filepath.Clean(stateDir), cacheDirName)
}

// SnapshotsDir returns <cacheDir>/snapshots.
func SnapshotsDir(cacheDir string) string {
	return filepath.Join(filepath.Clean(cacheDir), snapshotsDirName)
}

func profileHashHex16(profileName string) string {
	sum := sha256.Sum256([]byte(profileName))
	return hex.EncodeToString(sum[:8])
}

// SnapshotPath returns the deterministic snapshot file path for scope under cacheDir.
func SnapshotPath(cacheDir string, scope Scope) string {
	scope = normalizeScope(scope)
	if scope.Kind == ScopeAll {
		return filepath.Join(SnapshotsDir(cacheDir), "all.json")
	}
	return filepath.Join(SnapshotsDir(cacheDir), "profile-"+profileHashHex16(scope.Profile)+".json")
}

func ensureOwnerDirNoSymlink(dir string) error {
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("usage cache refuses symlink directory %q", dir)
		}
		if !info.IsDir() {
			return fmt.Errorf("usage cache path %q is not a directory", dir)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating usage cache dir %q: %w", dir, err)
	}
	// Re-check after creation in case of symlink race, then enforce 0700.
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("usage cache refuses non-directory/symlink %q", dir)
	}
	// #nosec G302 -- 0700 required for owner-only usage cache directory
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("setting 0700 permissions on %q: %w", dir, err)
	}
	return nil
}

func ensureCacheDirs(cacheDir string) error {
	if cacheDir == "" {
		return fmt.Errorf("empty usage cache directory")
	}
	if err := ensureOwnerDirNoSymlink(cacheDir); err != nil {
		return err
	}
	return ensureOwnerDirNoSymlink(SnapshotsDir(cacheDir))
}

// ConfigFingerprint returns a SHA-256 fingerprint over schema version, backend
// name, scope, sorted resolved scopeEnv (pre-temp-config), and the SHA-256
// contents of every applicable ccusage.json file.
func ConfigFingerprint(b Backend, cfg *config.Config, scope Scope, homeDir string) (string, error) {
	scope = normalizeScope(scope)
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}

	var (
		scopeEnv     []string
		includeHome  bool
		ctxCfg       config.Context
	)
	if scope.Kind == ScopeAll {
		includeHome = true
		if cfg != nil {
			scopeEnv = AllEnv(b, cfg, homeDir, nil)
		}
	} else {
		if cfg != nil {
			if c, err := ResolveProfile(cfg, scope.Profile); err == nil {
				ctxCfg = c
			} else if scope.Profile != config.DefaultProfileName {
				return "", err
			}
		}
		includeHome = !ctxCfg.SelectsConfigDir()
		scopeEnv = ProfileEnv(b, ctxCfg, homeDir)
	}

	h := sha256.New()
	writeField := func(k, v string) {
		_, _ = fmt.Fprintf(h, "%s=%d:%s\n", k, len(v), v)
	}
	writeField("schema", fmt.Sprintf("%d", CacheSchemaVersion))
	writeField("backend", b.Name)
	writeField("kind", string(scope.Kind))
	writeField("profile", scope.Profile)

	sortedEnv := slices.Clone(scopeEnv)
	slices.Sort(sortedEnv)
	for _, entry := range sortedEnv {
		writeField("env", entry)
	}

	claudeDirs := collectClaudeConfigDirs(scopeEnv, homeDir, includeHome)
	for _, dir := range claudeDirs {
		cfgFile := filepath.Join(dir, "ccusage.json")
		data, err := os.ReadFile(cfgFile) // #nosec G304 -- user-configured ccusage.json
		if err != nil {
			writeField("ccusage.json:"+cfgFile, "absent")
			continue
		}
		sum := sha256.Sum256(data)
		writeField("ccusage.json:"+cfgFile, hex.EncodeToString(sum[:]))
	}

	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

func collectClaudeConfigDirs(scopeEnv []string, homeDir string, includeDefaultHome bool) []string {
	seen := map[string]bool{}
	var out []string
	addDir := func(d string) {
		d = strings.TrimSpace(d)
		if d == "" {
			return
		}
		d = filepath.Clean(d)
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	for _, entry := range scopeEnv {
		if val, ok := strings.CutPrefix(entry, "CLAUDE_CONFIG_DIR="); ok {
			for _, part := range strings.Split(val, ",") {
				addDir(part)
			}
		}
	}
	if includeDefaultHome && homeDir != "" {
		addDir(filepath.Join(homeDir, ".claude"))
	}
	slices.Sort(out)
	return out
}

// StatSnapshot performs a lightweight os.Stat on the scope's snapshot file for
// UI auto-reload change detection without reading or parsing JSON.
func StatSnapshot(cacheDir string, scope Scope) (modTime time.Time, size int64, ok bool) {
	if cacheDir == "" {
		return time.Time{}, 0, false
	}
	info, err := os.Lstat(SnapshotPath(cacheDir, scope))
	if err != nil || info.Mode()&os.ModeSymlink != 0 || info.IsDir() {
		return time.Time{}, 0, false
	}
	return info.ModTime(), info.Size(), true
}

// ReadSnapshot reads and validates the cached snapshot for scope. Missing
// files, symlinks, corrupt JSON, schema mismatches, or fingerprint mismatches
// return (nil, nil, nil).
func ReadSnapshot(cacheDir string, scope Scope, expectedFingerprint string) (*CachedSnapshot, os.FileInfo, error) {
	if cacheDir == "" {
		return nil, nil, nil
	}
	path := SnapshotPath(cacheDir, scope)
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || info.IsDir() {
		return nil, nil, nil
	}
	raw, err := os.ReadFile(path) // #nosec G304 -- validated snapshot path
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	var snap CachedSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return nil, nil, nil
	}
	if snap.SchemaVersion != CacheSchemaVersion {
		return nil, nil, nil
	}
	if expectedFingerprint != "" && snap.ConfigFingerprint != expectedFingerprint {
		return nil, nil, nil
	}
	return &snap, info, nil
}

// WriteSnapshot atomically persists snap under cacheDir/snapshots/ with 0700
// directory and 0600 file permissions.
func WriteSnapshot(cacheDir string, snap CachedSnapshot) error {
	if err := ensureCacheDirs(cacheDir); err != nil {
		return err
	}
	snap.SchemaVersion = CacheSchemaVersion
	snap.Scope = normalizeScope(snap.Scope)
	path := SnapshotPath(cacheDir, snap.Scope)
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("usage cache refuses symlink snapshot %q", path)
	}
	data, err := json.Marshal(snap)
	if err != nil {
		return fmt.Errorf("encoding usage snapshot: %w", err)
	}
	return fsutil.AtomicWrite(path, data)
}

// WriteFailure records a transient refresh failure while preserving any
// existing valid fingerprint-matching snapshot on disk.
func WriteFailure(cacheDir string, scope Scope, fingerprint, errText string, now time.Time) error {
	scope = normalizeScope(scope)
	if now.IsZero() {
		now = time.Now().UTC()
	}
	existing, _, _ := ReadSnapshot(cacheDir, scope, fingerprint)
	if existing != nil && !existing.UpdatedAt.IsZero() {
		existing.LastAttemptAt = now.UTC()
		existing.LastError = errText
		return WriteSnapshot(cacheDir, *existing)
	}
	return WriteSnapshot(cacheDir, CachedSnapshot{
		SchemaVersion:     CacheSchemaVersion,
		Scope:             scope,
		ConfigFingerprint: fingerprint,
		LastAttemptAt:     now.UTC(),
		LastError:         errText,
		Report:            Report{Scope: scope},
	})
}

// PruneOrphans removes profile snapshots that no longer correspond to
// "default", activeProfile, or any profile in cfg.Contexts, plus stale
// temporary files in snapshots/ (.fsutil-*) and usage/ (aide-ccusage-*.json)
// older than 10 minutes.
func PruneOrphans(cacheDir string, cfg *config.Config, activeProfile string, now time.Time) {
	if cacheDir == "" {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	keep := map[string]bool{
		"profile-" + profileHashHex16(config.DefaultProfileName) + ".json": true,
	}
	if activeProfile != "" {
		keep["profile-"+profileHashHex16(activeProfile)+".json"] = true
	}
	if cfg != nil {
		for name := range cfg.Contexts {
			keep["profile-"+profileHashHex16(name)+".json"] = true
		}
	}

	snapDir := SnapshotsDir(cacheDir)
	if entries, err := os.ReadDir(snapDir); err == nil {
		for _, e := range entries {
			name := e.Name()
			if strings.HasPrefix(name, "profile-") && strings.HasSuffix(name, ".json") {
				if !keep[name] {
					_ = os.Remove(filepath.Join(snapDir, name))
				}
				continue
			}
			if strings.HasPrefix(name, ".fsutil-") {
				if info, ierr := e.Info(); ierr == nil && now.Sub(info.ModTime()) > staleTempMaxAge {
					_ = os.Remove(filepath.Join(snapDir, name))
				}
			}
		}
	}

	if entries, err := os.ReadDir(cacheDir); err == nil {
		for _, e := range entries {
			name := e.Name()
			if strings.HasPrefix(name, "aide-ccusage-") && strings.HasSuffix(name, ".json") {
				if info, ierr := e.Info(); ierr == nil && now.Sub(info.ModTime()) > staleTempMaxAge {
					_ = os.Remove(filepath.Join(cacheDir, name))
				}
			}
		}
	}
}
