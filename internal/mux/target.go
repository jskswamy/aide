// Package mux provides daemonless multiplexer pane targeting and native
// configuration integrations across Rex, Herdr, tmux, WezTerm, Zellij, and Kitty.
package mux

import (
	"fmt"
	"path/filepath"
	"strings"

	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/sessionctl"
)

// TargetQuery specifies criteria to select one active aide session.
// Precedence: PID > RexBlock > Pane > CWD (defaulting to callerCWD).
type TargetQuery struct {
	PID      int
	Pane     string
	RexBlock string
	CWD      string
}

// ResolveTarget discovers active aide sessions under stateDir and selects
// the unique session matching q.
//
// Precedence:
//  1. q.PID > 0 (q.PID < 0 returns an error)
//  2. q.RexBlock != ""
//  3. q.Pane != "" (matches any of the 6 mux pane fields)
//  4. q.CWD (or callerCWD when q.CWD is empty) matched against project_root / cwd
//
// Returns a clear error on 0 matches or >1 ambiguous matches (listing every
// candidate's PID, harness, CWD, and all non-empty pane IDs).
func ResolveTarget(stateDir, callerCWD string, q TargetQuery) (sessionctl.Meta, error) {
	if q.PID < 0 {
		return sessionctl.Meta{}, fmt.Errorf("invalid target PID %d: must be positive", q.PID)
	}

	metas, err := sessionctl.Discover(stateDir)
	if err != nil {
		return sessionctl.Meta{}, fmt.Errorf("discovering active sessions: %w", err)
	}

	var matches []sessionctl.Meta
	var criteria string

	switch {
	case q.PID > 0:
		criteria = fmt.Sprintf("PID %d", q.PID)
		for _, m := range metas {
			if m.PID == q.PID {
				matches = append(matches, m)
			}
		}
	case q.RexBlock != "":
		criteria = fmt.Sprintf("rex block %q", q.RexBlock)
		for _, m := range metas {
			if m.Panes.RexBlock == q.RexBlock {
				matches = append(matches, m)
			}
		}
	case q.Pane != "":
		criteria = fmt.Sprintf("pane %q", q.Pane)
		for _, m := range metas {
			if m.Panes.Matches(q.Pane) {
				matches = append(matches, m)
			}
		}
	default:
		targetDir := q.CWD
		if targetDir == "" {
			targetDir = callerCWD
		}
		criteria = fmt.Sprintf("directory %q", targetDir)
		matches = matchByDirectory(metas, targetDir, q.CWD != "")
	}

	switch len(matches) {
	case 0:
		return sessionctl.Meta{}, fmt.Errorf("no active aide session matches %s", criteria)
	case 1:
		return matches[0], nil
	default:
		return sessionctl.Meta{}, formatAmbiguousTargetError(criteria, matches)
	}
}

func matchByDirectory(metas []sessionctl.Meta, targetDir string, explicitCWD bool) []sessionctl.Meta {
	if targetDir == "" {
		return nil
	}
	cleanTarget := cleanResolvePath(targetDir)
	projRoot := cleanResolvePath(aidectx.ProjectRoot(cleanTarget))

	var exactCWD []sessionctl.Meta
	var rootMatches []sessionctl.Meta
	for _, m := range metas {
		mCWD := cleanResolvePath(m.CWD)
		mRoot := cleanResolvePath(m.ProjectRoot)
		if mCWD != "" && mCWD == cleanTarget {
			exactCWD = append(exactCWD, m)
			rootMatches = append(rootMatches, m)
			continue
		}
		if (projRoot != "" && (mRoot == projRoot || mCWD == projRoot)) ||
			(mRoot != "" && mRoot == cleanTarget) {
			rootMatches = append(rootMatches, m)
		}
	}
	// When an explicit --cwd matches exact session working directories while
	// sharing a project root with sessions in other subdirectories, prefer
	// exact CWD matches; otherwise return all project_root matches.
	if explicitCWD && len(exactCWD) > 0 {
		return exactCWD
	}
	return rootMatches
}

func cleanResolvePath(p string) string {
	if p == "" {
		return ""
	}
	cleaned := filepath.Clean(p)
	if resolved := fsutil.ResolveNearest(cleaned); resolved != "" {
		return resolved
	}
	return fsutil.ResolveOrSelf(cleaned)
}

func formatAmbiguousTargetError(criteria string, matches []sessionctl.Meta) error {
	var b strings.Builder
	fmt.Fprintf(&b, "multiple active aide sessions match %s (%d candidates); disambiguate with --pid, --pane, or --rex-block:", criteria, len(matches))
	for _, m := range matches {
		b.WriteByte('\n')
		b.WriteString("  - ")
		b.WriteString(FormatCandidateSummary(m))
	}
	return fmt.Errorf("%s", b.String())
}

// FormatCandidateSummary formats a candidate session with its PID, harness, CWD,
// and all non-empty multiplexer pane identifiers.
func FormatCandidateSummary(m sessionctl.Meta) string {
	panes := NonEmptyPanes(m.Panes)
	paneStr := "none"
	if len(panes) > 0 {
		paneStr = strings.Join(panes, ", ")
	}
	return fmt.Sprintf("pid=%d harness=%s cwd=%q panes=[%s]", m.PID, m.Harness, m.CWD, paneStr)
}

// NonEmptyPanes returns "<field>=<value>" entries for every non-empty pane ID on p.
func NonEmptyPanes(p sessionctl.Panes) []string {
	var out []string
	if p.RexBlock != "" {
		out = append(out, "rex_block="+p.RexBlock)
	}
	if p.HerdrPane != "" {
		out = append(out, "herdr_pane="+p.HerdrPane)
	}
	if p.TmuxPane != "" {
		out = append(out, "tmux_pane="+p.TmuxPane)
	}
	if p.WeztermPane != "" {
		out = append(out, "wezterm_pane="+p.WeztermPane)
	}
	if p.ZellijPane != "" {
		out = append(out, "zellij_pane="+p.ZellijPane)
	}
	if p.KittyWindow != "" {
		out = append(out, "kitty_window="+p.KittyWindow)
	}
	return out
}
