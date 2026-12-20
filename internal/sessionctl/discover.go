package sessionctl

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"
)

const defaultDiscoveryGrace = 5 * time.Second

// DiscoverOptions configures DiscoverWithOptions for unit testing.
type DiscoverOptions struct {
	IsAlive   func(int) bool
	StartTime func(int) (int64, error)
	Now       func() time.Time
	Grace     time.Duration
}

// VerifyLive reports whether meta refers to a live process with matching
// StartTime. Fails closed on invalid PID/StartTime, dead PID, StartTime lookup
// errors, or PID reuse.
func VerifyLive(meta Meta) bool {
	return VerifyLiveWithOptions(meta, DiscoverOptions{})
}

// VerifyLiveWithOptions behaves like VerifyLive using custom liveness hooks.
// Fails closed on invalid PID/StartTime, dead PID, StartTime lookup errors,
// or PID reuse.
func VerifyLiveWithOptions(meta Meta, opts DiscoverOptions) bool {
	if meta.PID <= 0 || meta.StartTime <= 0 {
		return false
	}
	isAlive := opts.IsAlive
	if isAlive == nil {
		isAlive = IsProcessAlive
	}
	startTimeFn := opts.StartTime
	if startTimeFn == nil {
		startTimeFn = ProcessStartTime
	}
	if !isAlive(meta.PID) {
		return false
	}
	actualStart, err := startTimeFn(meta.PID)
	if err != nil {
		return false
	}
	return actualStart == meta.StartTime
}

// Discover scans <stateDir>/ctl/*/meta.json, prunes stale dead-PID and
// PID-reused entries, and returns live Meta records sorted newest StartTime first,
// then PID ascending.
func Discover(stateDir string) ([]Meta, error) {
	return DiscoverWithOptions(stateDir, DiscoverOptions{})
}

// DiscoverWithOptions behaves like Discover using custom liveness/clock hooks.
func DiscoverWithOptions(stateDir string, opts DiscoverOptions) ([]Meta, error) {
	if err := validateStateDir(stateDir); err != nil {
		return nil, err
	}
	ctlDir := CtlDir(stateDir)
	entries, err := os.ReadDir(ctlDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("sessionctl: reading ctl dir %q: %w", ctlDir, err)
	}

	isAlive := opts.IsAlive
	if isAlive == nil {
		isAlive = IsProcessAlive
	}
	startTimeFn := opts.StartTime
	if startTimeFn == nil {
		startTimeFn = ProcessStartTime
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	grace := opts.Grace
	if grace <= 0 {
		grace = defaultDiscoveryGrace
	}
	now := nowFn()

	var live []Meta
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 || strconv.Itoa(pid) != entry.Name() {
			continue
		}

		dirPath := filepath.Join(ctlDir, entry.Name())
		if !isAlive(pid) {
			_ = os.RemoveAll(dirPath)
			continue
		}

		metaPath := filepath.Join(dirPath, MetaFileName)
		raw, readErr := os.ReadFile(metaPath)
		if readErr != nil || len(raw) == 0 {
			if info, infoErr := entry.Info(); infoErr == nil && now.Sub(info.ModTime()) > grace {
				_ = os.RemoveAll(dirPath)
			}
			continue
		}

		var m Meta
		if jerr := json.Unmarshal(raw, &m); jerr != nil {
			if info, infoErr := os.Stat(metaPath); infoErr == nil && now.Sub(info.ModTime()) > grace {
				_ = os.RemoveAll(dirPath)
			}
			continue
		}
		if m.SchemaVersion != SchemaVersion || m.PID != pid || m.StartTime <= 0 {
			_ = os.RemoveAll(dirPath)
			continue
		}

		if actualStart, serr := startTimeFn(pid); serr == nil && actualStart != m.StartTime {
			_ = os.RemoveAll(dirPath)
			continue
		}

		live = append(live, m)
	}

	slices.SortFunc(live, func(a, b Meta) int {
		if c := cmp.Compare(b.StartTime, a.StartTime); c != 0 {
			return c
		}
		return cmp.Compare(a.PID, b.PID)
	})

	return live, nil
}
