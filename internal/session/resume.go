package session

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/jskswamy/aide/internal/fsutil"
)

// ResumeMode identifies how aide --resume resolves its target session.
type ResumeMode int

const (
	// ResumeModeSession resumes a persisted aide session State.
	ResumeModeSession ResumeMode = iota + 1
	// ResumeModeContinue falls back to the harness's CWD-latest continue flags.
	ResumeModeContinue
	// ResumeModeHarnessID forwards a raw harness-native session ID.
	ResumeModeHarnessID
)

// ResumeResolution is the outcome of resolving a --resume argument against Store.
type ResumeResolution struct {
	Mode             ResumeMode
	State            *State
	HarnessSessionID string
}

// ResolveResume resolves idOrLatest for cwd against store:
//   - "" or "latest": selects the most recently updated State whose CWD matches
//     cwd, or falls back to ResumeModeContinue when none matches.
//   - canonical UUID: loads the State if present; falls back to ResumeModeHarnessID
//     when missing; fails closed on corrupt or forbidden session files.
//   - any other string: returns ResumeModeHarnessID without touching disk.
func ResolveResume(store *Store, idOrLatest, cwd string) (ResumeResolution, error) {
	if idOrLatest == "" || idOrLatest == "latest" {
		if store == nil {
			return ResumeResolution{Mode: ResumeModeContinue}, nil
		}
		states, err := store.List()
		if err != nil {
			return ResumeResolution{}, err
		}
		for i := range states {
			if samePath(states[i].CWD, cwd) {
				st := states[i].Clone()
				return ResumeResolution{
					Mode:  ResumeModeSession,
					State: &st,
				}, nil
			}
		}
		return ResumeResolution{Mode: ResumeModeContinue}, nil
	}

	if ValidateSessionID(idOrLatest) == nil && store != nil {
		st, err := store.Load(idOrLatest)
		if err == nil {
			return ResumeResolution{
				Mode:  ResumeModeSession,
				State: &st,
			}, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return ResumeResolution{}, err
		}
		return ResumeResolution{
			Mode:             ResumeModeHarnessID,
			HarnessSessionID: idOrLatest,
		}, nil
	}

	return ResumeResolution{
		Mode:             ResumeModeHarnessID,
		HarnessSessionID: idOrLatest,
	}, nil
}

// ResolveResumeForHarness resolves value for cwd, calling ResolveResume first
// and—only when value != "" and ResolveResume returned ResumeModeHarnessID—
// scanning store.List() for the newest persisted State matching cwd,
// HarnessSessionID == value, and (harnessName == "" || Harness == harnessName).
// Plain CLI `aide --resume` (value == "") is unaffected.
func ResolveResumeForHarness(store *Store, value, cwd, harnessName string) (ResumeResolution, error) {
	res, err := ResolveResume(store, value, cwd)
	if err != nil || value == "" || res.Mode != ResumeModeHarnessID || store == nil {
		return res, err
	}
	states, lerr := store.List()
	if lerr != nil {
		return res, nil
	}
	for i := range states {
		st := &states[i]
		if !samePath(st.CWD, cwd) {
			continue
		}
		if st.HarnessSessionID != value {
			continue
		}
		if harnessName != "" && st.Harness != harnessName {
			continue
		}
		cp := st.Clone()
		return ResumeResolution{
			Mode:  ResumeModeSession,
			State: &cp,
		}, nil
	}
	return res, nil
}

func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	if ca == cb {
		return true
	}
	return fsutil.ResolveOrSelf(ca) == fsutil.ResolveOrSelf(cb)
}
