package config

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/trust"
	"github.com/jskswamy/aide/internal/yamlnode"
	"github.com/jskswamy/aide/schemas"
)

func rejectSymlink(path string) error {
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to modify symlinked project config %s", path)
	}
	return nil
}

// WriteProjectOverride writes the given ProjectOverride to the given path atomically.
// Final-component symlinks are rejected so untrusted repositories cannot redirect
// writes outside the working tree.
func WriteProjectOverride(path string, po *ProjectOverride) error {
	if err := rejectSymlink(path); err != nil {
		return err
	}
	data, err := yamlnode.Marshal(po)
	if err != nil {
		return fmt.Errorf("marshaling project override: %w", err)
	}
	if existing, err := os.ReadFile(path); err == nil { // #nosec G304 -- path checked non-symlink above
		existingModeline, hadModeline := schemas.ExtractModeline(existing)
		data = yamlnode.Merge(existing, data)
		if hadModeline {
			data = schemas.EnsureModelineLine(data, existingModeline)
		} else {
			data = schemas.EnsureModeline(data, schemas.DefaultURL(schemas.KindProject))
		}
	} else {
		data = schemas.EnsureModeline(data, schemas.DefaultURL(schemas.KindProject))
	}
	return fsutil.AtomicWriteNoFollow(path, data)
}

// WriteProjectOverrideWithTrust writes the project override and auto-re-trusts the file
// if it was previously trusted. This prevents users from being re-prompted after
// aide-initiated modifications (e.g., `aide cap enable docker`).
//
// Security: rejects symlinked targets before reading or checking trust, and only
// auto-re-trusts if the pre-modification content was trusted. If the file was
// externally modified after the last trust, the pre-modification content won't
// match any trust hash, so we skip auto-re-trust.
func WriteProjectOverrideWithTrust(path string, po *ProjectOverride, store *trust.Store) error {
	if err := rejectSymlink(path); err != nil {
		return err
	}
	// Check pre-modification trust status.
	before, readErr := store.CheckFile(path)
	wasTrusted := readErr == nil && before.Status == trust.Trusted

	// Write the new content using existing write function.
	if err := WriteProjectOverride(path, po); err != nil {
		return err
	}

	// Auto-re-trust if previously trusted.
	if wasTrusted {
		if after, err := store.CheckFile(path); err == nil {
			_ = store.Trust(after.Path, after.Contents)
		}
	}

	return nil
}

// ProjectConfigWriteTarget returns the .aide.yaml that project-scope
// edits from startDir write: this checkout's existing file, else one
// at the checkout root, else in startDir (in a linked worktree, the
// worktree's own file). With main, it returns the main checkout's
// .aide.yaml of the linked worktree startDir is in (created if absent);
// main outside a linked worktree is an error.
func ProjectConfigWriteTarget(startDir string, main bool) (string, error) {
	d := DiscoverProject(startDir)
	if !main {
		return d.LocalWritePath(startDir), nil
	}
	if d.Err != nil {
		return "", d.Err
	}
	if d.MainCheckoutRoot == "" {
		return "", fmt.Errorf("--main needs a linked git worktree; %s is not in one (edit its .aide.yaml without --main)", startDir)
	}
	return filepath.Join(d.MainCheckoutRoot, ProjectConfigFileName), nil
}
