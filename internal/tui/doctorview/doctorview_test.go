package doctorview_test

import (
	"bytes"
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/doctorview"
)

var (
	sgrColorRE = regexp.MustCompile(`\x1b\[[0-9;]*(?:3[0-7]|4[0-7]|9[0-7]|10[0-7]|(?:38|48);[0-9;]+)m`)
	ansiSeqRE  = regexp.MustCompile(`\x1b\[[0-9;]*(?:[A-Za-z]|z)`)
)

func stripANSI(s string) string {
	return ansiSeqRE.ReplaceAllString(s, "")
}

func sampleReport(insideSandbox bool) doctor.Report {
	dir := &doctor.Directory{
		CWD:         "/Users/dev/src/acme/api",
		Profile:     "work",
		MatchReason: "path ~/src/acme/*",
		Agent:       "claude",
		SecretStore: "work",
		Capabilities: []doctor.DirCapability{
			{Name: "go", Variants: []string{"1.27"}},
		},
		Guards:  []string{"base", "aws"},
		Network: "outbound",
		ProjectConfig: []doctor.ProjectFile{
			{Layer: "local", Path: "/Users/dev/src/acme/api/.aide.yaml", State: "trusted"},
		},
		Detected: []string{"go", "docker"},
	}
	findings := []doctor.Finding{
		{
			ID:         "project.parse-failed",
			Subject:    ".aide.yaml",
			Profile:    "work",
			Severity:   doctor.SeverityError,
			EditorFile: "/Users/dev/src/acme/api/.aide.yaml",
			EditorLine: 12,
			Message:    "failed parsing project .aide.yaml: yaml: line 12: bad indentation",
			Fix:        doctor.Fix{Steps: []string{"Open .aide.yaml and fix line 12"}},
		},
		{
			ID:       "sandbox.redundant-allow",
			Subject:  "~/src/acme/api/sub",
			Profile:  "work",
			Severity: doctor.SeverityWarning,
			Message:  "redundant allow ~/src/acme/api/sub already covered by ~/src/acme/api",
			Fix: doctor.Fix{
				Argv:        []string{"aide", "sandbox", "allow", "--rm", "~/src/acme/api/sub"},
				SideEffects: []string{"removes redundant rule from work profile"},
			},
		},
		{
			ID:           "capability.suggested",
			Subject:      "docker",
			Profile:      "work",
			Severity:     doctor.SeverityTip,
			WidensAccess: true,
			Message:      "Dockerfile found, but the docker capability is not enabled",
			Fix: doctor.Fix{
				Argv:        []string{"aide", "cap", "enable", "docker"},
				SideEffects: []string{"opens /var/run/docker.sock"},
			},
		},
		{
			ID:       "config.no-match-rules",
			Subject:  "legacy",
			Profile:  "legacy",
			Severity: doctor.SeverityWarning,
			Message:  "profile legacy has no match rules and is not default",
			Fix:      doctor.Fix{Steps: []string{"Add match rules or delete profile legacy"}},
		},
	}
	rep := doctor.NewReport("dev", dir, findings)
	rep.InsideSandbox = insideSandbox
	return rep
}

func sampleDiagnose() *status.DiagnoseSummary {
	return &status.DiagnoseSummary{
		Path:           "/Users/dev/.cache/aide/diagnose/2026-12-10.md",
		Timestamp:      time.Now().Add(-10 * time.Minute),
		Classification: "sandbox EPERM",
		Summary:        "blocked write to /etc/hosts",
		Excerpt:        "open /etc/hosts: operation not permitted",
	}
}

func TestDoctorView_BatchFixSkipsWidensAccess(t *testing.T) {
	t.Parallel()
	rep := sampleReport(false)
	noColor := true
	theme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	var ranIDs []string
	m := doctorview.New(doctorview.Config{
		Mode:   doctorview.ModeStandalone,
		Theme:  theme,
		Report: rep,
		RunFix: func(_ context.Context, f doctor.Finding) (string, int, error) {
			ranIDs = append(ranIDs, f.ID)
			return "ok", 0, nil
		},
		Reload: func(_ context.Context) (doctor.Report, error) {
			return rep, nil
		},
	})
	m.SetSize(120, 34)

	// Press 'F' to prompt fix-all-safe, then 'y' to confirm.
	m, cmd := m.Update(tea.KeyPressMsg{Code: 'F', Text: "F"})
	if !m.IsCapturingInput() {
		t.Fatal("expected confirmation prompt after F")
	}
	if cmd != nil {
		m, _ = m.Update(cmd())
	}
	m, cmd = m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	if cmd == nil {
		t.Fatal("expected RunFix batch command after y")
	}
	m, _ = m.Update(cmd())

	if len(ranIDs) != 1 || ranIDs[0] != "sandbox.redundant-allow" {
		t.Fatalf("ranIDs = %v, want only [sandbox.redundant-allow] (must skip WidensAccess capability.suggested)", ranIDs)
	}
}

func TestDoctorView_InsideSandboxBlocksFixesAndEnter(t *testing.T) {
	t.Parallel()
	rep := sampleReport(true)
	noColor := true
	theme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	var ranFix, openedEditor, openedRoute bool
	m := doctorview.New(doctorview.Config{
		Mode:   doctorview.ModeStandalone,
		Theme:  theme,
		Report: rep,
		RunFix: func(_ context.Context, _ doctor.Finding) (string, int, error) {
			ranFix = true
			return "", 0, nil
		},
		OnOpenEditor: func(_ string, _ int) tea.Cmd {
			openedEditor = true
			return nil
		},
		OnOpenRoute: func(_ doctor.Finding) tea.Cmd {
			openedRoute = true
			return nil
		},
	})
	m.SetSize(120, 34)

	plain := stripANSI(m.View(120, 34))
	if !strings.Contains(plain, "sandbox") {
		t.Fatalf("expected inside-sandbox notice in view:\n%s", plain)
	}

	for _, key := range []tea.KeyPressMsg{
		{Code: tea.KeyEnter},
		{Code: 'f', Text: "f"},
		{Code: 'F', Text: "F"},
		{Code: 'j', Text: "j"},
		{Code: 'f', Text: "f"},
		{Code: tea.KeyEnter},
	} {
		var cmd tea.Cmd
		m, cmd = m.Update(key)
		if cmd != nil {
			m, _ = m.Update(cmd())
		}
	}
	if ranFix || openedEditor || openedRoute {
		t.Fatalf("inside sandbox must block f/F/Enter: ranFix=%v openedEditor=%v openedRoute=%v", ranFix, openedEditor, openedRoute)
	}
}

func TestDoctorView_EnterInvokesEditorOrRouteAndScopeMatchesIsHere(t *testing.T) {
	t.Parallel()
	rep := sampleReport(false)
	noColor := true
	theme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	var gotFile string
	var gotLine int
	var gotRouteID string

	m := doctorview.New(doctorview.Config{
		Mode:   doctorview.ModeStandalone,
		Theme:  theme,
		Report: rep,
		OnOpenEditor: func(file string, line int) tea.Cmd {
			gotFile = file
			gotLine = line
			return func() tea.Msg { return nil }
		},
		OnOpenRoute: func(f doctor.Finding) tea.Cmd {
			gotRouteID = f.ID
			return func() tea.Msg { return nil }
		},
	})
	m.SetSize(120, 34)

	// Default scope is ScopeHere: first item is project.parse-failed (EditorFile != "").
	viewHere := stripANSI(m.View(120, 34))
	if strings.Contains(viewHere, "profile legacy has no match rules") {
		t.Fatalf("ScopeHere must exclude Other profiles findings:\n%s", viewHere)
	}
	if !strings.Contains(viewHere, "failed parsing project .aide.yaml") {
		t.Fatalf("ScopeHere missing local finding:\n%s", viewHere)
	}

	// Enter on EditorFile finding invokes OnOpenEditor.
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("expected Enter on EditorFile finding to return cmd")
	}
	if gotFile != "/Users/dev/src/acme/api/.aide.yaml" || gotLine != 12 {
		t.Fatalf("OnOpenEditor got (%q, %d), want (%q, 12)", gotFile, gotLine, "/Users/dev/src/acme/api/.aide.yaml")
	}

	// Move down to sandbox.redundant-allow (no EditorFile) -> Enter invokes OnOpenRoute.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil || gotRouteID != "sandbox.redundant-allow" {
		t.Fatalf("OnOpenRoute got %q (cmd=%v), want sandbox.redundant-allow", gotRouteID, cmd)
	}

	// Switch to ScopeOther via ']' -> shows only Other profiles.
	m, _ = m.Update(tea.KeyPressMsg{Code: ']', Text: "]"})
	if m.Scope() != doctorview.ScopeOther {
		t.Fatalf("scope = %v, want ScopeOther", m.Scope())
	}
	viewOther := stripANSI(m.View(120, 34))
	if !strings.Contains(viewOther, "profile legacy has no match rules") {
		t.Fatalf("ScopeOther missing other-profile finding:\n%s", viewOther)
	}
	if strings.Contains(viewOther, "redundant allow") {
		t.Fatalf("ScopeOther unexpectedly showed This Directory finding:\n%s", viewOther)
	}

	// Switch to ScopeAll via ']' -> shows both.
	m, _ = m.Update(tea.KeyPressMsg{Code: ']', Text: "]"})
	if m.Scope() != doctorview.ScopeAll {
		t.Fatalf("scope = %v, want ScopeAll", m.Scope())
	}
	viewAll := stripANSI(m.View(120, 34))
	if !strings.Contains(viewAll, "profile legacy has no match rules") || !strings.Contains(viewAll, "redundant allow") {
		t.Fatalf("ScopeAll missing findings:\n%s", viewAll)
	}
}

func TestDoctorView_RenderStaticAndVisualInvariants(t *testing.T) {
	t.Parallel()
	rep := sampleReport(false)
	recent := sampleDiagnose()

	noColorTrue := true
	asciiTheme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColorTrue})
	var staticBuf bytes.Buffer
	if err := doctorview.RenderStatic(&staticBuf, rep, recent, asciiTheme, 100); err != nil {
		t.Fatalf("RenderStatic: %v", err)
	}
	staticOut := staticBuf.String()
	if strings.Contains(staticOut, "\x1b[") {
		t.Fatalf("RenderStatic with NoColor emitted ANSI escape: %q", staticOut)
	}
	for _, want := range []string{
		"1 error, 2 warnings, 1 tip",
		"work (path ~/src/acme/*)",
		"claude",
		"This directory",
		"Other profiles",
		"failed parsing project .aide.yaml",
		"aide sandbox allow --rm",
		"Open .aide.yaml and fix line 12",
		"blocked write to /etc/hosts",
	} {
		if !strings.Contains(staticOut, want) {
			t.Errorf("RenderStatic missing %q:\n%s", want, staticOut)
		}
	}

	widths := [][2]int{{40, 12}, {80, 24}, {120, 34}, {180, 45}}
	for _, noColor := range []bool{false, true} {
		nc := noColor
		theme := tui.NewTheme(tui.ThemeOptions{NoColor: &nc})
		for _, sz := range widths {
			m := doctorview.New(doctorview.Config{
				Mode:           doctorview.ModeStandalone,
				Theme:          theme,
				Report:         rep,
				RecentDiagnose: recent,
			})
			m.SetSize(sz[0], sz[1])
			raw := m.View(sz[0], sz[1])
			plain := stripANSI(raw)

			if noColor {
				if sgrColorRE.MatchString(raw) {
					t.Fatalf("nocolor %dx%d emitted SGR color codes:\n%q", sz[0], sz[1], raw)
				}
			} else if strings.Contains(raw, "48;5;4") || strings.Contains(raw, "48;5;0") {
				t.Fatalf("color %dx%d emitted solid bg fill:\n%q", sz[0], sz[1], raw)
			}

			lines := strings.Split(plain, "\n")
			if len(lines) > sz[1] {
				t.Fatalf("%dx%d exceeded height %d (%d lines)", sz[0], sz[1], sz[1], len(lines))
			}
			cursorCount := 0
			for i, l := range lines {
				if w := lipgloss.Width(l); w > sz[0] {
					t.Fatalf("%dx%d line %d width %d > %d: %q", sz[0], sz[1], i, w, sz[0], l)
				}
				if strings.Contains(l, "│ ╭─") || strings.Contains(l, "│╭─") || strings.Contains(l, "╭─") {
					t.Fatalf("%dx%d line %d contains nested rounded box: %q", sz[0], sz[1], i, l)
				}
				if strings.Contains(l, "▸ ") {
					cursorCount++
				}
				if i == 0 || strings.HasPrefix(l, "▎ ") {
					if strings.Contains(l, "...") {
						t.Fatalf("%dx%d heading/subheading truncated: %q", sz[0], sz[1], l)
					}
				}
			}
			if cursorCount > 1 {
				t.Fatalf("%dx%d rendered %d cursors:\n%s", sz[0], sz[1], cursorCount, plain)
			}

			if sz[0] >= 64 && sz[0] < 96 {
				div0 := findDividerRow(lines)
				if div0 < 0 {
					t.Fatalf("%dx%d expected horizontal divider separating list and preview:\n%s", sz[0], sz[1], plain)
				}
				m2, _ := m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
				div1 := findDividerRow(strings.Split(stripANSI(m2.View(sz[0], sz[1])), "\n"))
				if div1 != div0 {
					t.Fatalf("%dx%d divider moved on j (%d -> %d)", sz[0], sz[1], div0, div1)
				}
			}

			if sz[0] < 64 && !strings.Contains(plain, "↓ ") && !strings.Contains(plain, "↑") {
				t.Fatalf("%dx%d expected scroll badge on compact view:\n%s", sz[0], sz[1], plain)
			}
		}
	}
}

func findDividerRow(lines []string) int {
	rule := strings.Repeat("─", 20)
	for i := 2; i < len(lines); i++ {
		if strings.Contains(lines[i], rule) {
			return i
		}
	}
	return -1
}

func TestDoctorView_SingleFixWidensModalStagingAndCrashPreview(t *testing.T) {
	t.Parallel()
	rep := sampleReport(false)
	noColor := true
	theme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	// 1. Single fix 'f' on WidensAccess finding prompts with WIDENS ACCESS warning and runs when confirmed.
	var singleRan string
	m := doctorview.New(doctorview.Config{
		Mode:           doctorview.ModeStandalone,
		Theme:          theme,
		Report:         rep,
		RecentDiagnose: sampleDiagnose(),
		RunFix: func(_ context.Context, f doctor.Finding) (string, int, error) {
			singleRan = f.ID
			return "enabled", 0, nil
		},
	})
	m.SetSize(120, 34)

	// Open crash preview with 'v' and close with HandleEsc.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'v', Text: "v"})
	if !m.IsCapturingInput() || !strings.Contains(stripANSI(m.View(120, 34)), "Recent Crash Report") {
		t.Fatalf("expected crash report preview after 'v':\n%s", stripANSI(m.View(120, 34)))
	}
	if !m.HandleEsc() || m.IsCapturingInput() {
		t.Fatal("expected HandleEsc to close crash preview")
	}

	// Move to capability.suggested (index 2 in ScopeHere) and press 'f'.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	m, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	m, _ = m.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
	confirmView := stripANSI(m.View(120, 34))
	if !strings.Contains(confirmView, "WIDENS ACCESS") {
		t.Fatalf("expected WIDENS ACCESS warning on single-fix confirm:\n%s", confirmView)
	}
	var cmd tea.Cmd
	m, cmd = m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	if cmd == nil {
		t.Fatal("expected RunFix cmd after y")
	}
	m, _ = m.Update(cmd())
	if singleRan != "capability.suggested" {
		t.Fatalf("singleRan = %q, want capability.suggested", singleRan)
	}

	// 2. CanRunDiskFix blocks fixes when parent has unsaved edits.
	mBlocked := doctorview.New(doctorview.Config{
		Mode:   doctorview.ModeEmbeddedDashboard,
		Theme:  theme,
		Report: rep,
		CanRunDiskFix: func() error {
			return context.Canceled
		},
		RunFix: func(_ context.Context, _ doctor.Finding) (string, int, error) {
			t.Fatal("RunFix must not be called when CanRunDiskFix errors")
			return "", 0, nil
		},
	})
	mBlocked.SetSize(100, 30)
	mBlocked, _ = mBlocked.Update(tea.KeyPressMsg{Code: 'F', Text: "F"})
	if mBlocked.IsCapturingInput() {
		t.Fatal("CanRunDiskFix refusal must prevent fix confirmation")
	}

	// 3. ModeEmbeddedModal stages fix via OnStageModalFix on 'f'.
	var stagedID string
	mModal := doctorview.New(doctorview.Config{
		Mode:   doctorview.ModeEmbeddedModal,
		Theme:  theme,
		Report: rep,
		OnStageModalFix: func(f doctor.Finding) (bool, tea.Cmd) {
			stagedID = f.ID
			return true, nil
		},
	})
	mModal.SetSize(100, 30)
	mModal, _ = mModal.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	mModal, _ = mModal.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	mModal, _ = mModal.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
	if stagedID != "capability.suggested" {
		t.Fatalf("stagedID = %q, want capability.suggested", stagedID)
	}
}

func isQuitCmd(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	_, ok := cmd().(tea.QuitMsg)
	return ok
}

func TestDoctorView_CtrlCQuitsStandaloneAcrossOverlays(t *testing.T) {
	t.Parallel()
	rep := sampleReport(false)
	noColor := true
	theme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})
	ctrlC := tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}

	m := doctorview.New(doctorview.Config{
		Mode:           doctorview.ModeStandalone,
		Theme:          theme,
		Report:         rep,
		RecentDiagnose: sampleDiagnose(),
		RunFix: func(_ context.Context, _ doctor.Finding) (string, int, error) {
			return "", 0, nil
		},
	})
	m.SetSize(100, 30)

	// Idle
	_, cmd := m.Update(ctrlC)
	if !isQuitCmd(cmd) {
		t.Fatal("expected Ctrl+C in ModeStandalone to emit tea.QuitMsg")
	}

	// Confirm overlay
	mConf, _ := m.Update(tea.KeyPressMsg{Code: 'F', Text: "F"})
	if !mConf.IsCapturingInput() {
		t.Fatal("expected confirm overlay active")
	}
	_, cmd = mConf.Update(ctrlC)
	if !isQuitCmd(cmd) {
		t.Fatal("expected Ctrl+C during confirmation in ModeStandalone to emit tea.QuitMsg")
	}

	// Crash preview overlay
	mDiag, _ := m.Update(tea.KeyPressMsg{Code: 'v', Text: "v"})
	if !mDiag.IsCapturingInput() {
		t.Fatal("expected diagnose preview active")
	}
	_, cmd = mDiag.Update(ctrlC)
	if !isQuitCmd(cmd) {
		t.Fatal("expected Ctrl+C during crash preview in ModeStandalone to emit tea.QuitMsg")
	}

	// Filter input
	mFilt, _ := m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	_, cmd = mFilt.Update(ctrlC)
	if !isQuitCmd(cmd) {
		t.Fatal("expected Ctrl+C during '/' filter in ModeStandalone to emit tea.QuitMsg")
	}

	// Embedded mode must not emit tea.QuitMsg.
	mEmb := doctorview.New(doctorview.Config{
		Mode:   doctorview.ModeEmbeddedDashboard,
		Theme:  theme,
		Report: rep,
	})
	mEmb.SetSize(100, 30)
	_, cmd = mEmb.Update(ctrlC)
	if isQuitCmd(cmd) {
		t.Fatal("ModeEmbeddedDashboard must not emit tea.QuitMsg on Ctrl+C")
	}
}

func TestDoctorView_NarrowDetailScrollPersistedScrollAndPinnedOverlays(t *testing.T) {
	t.Parallel()
	noColor := true
	theme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	// Build a report with 12 safe fixes and a 15-line crash excerpt.
	dir := &doctor.Directory{CWD: "/Users/dev/src/acme/api", Profile: "work", Agent: "claude"}
	var findings []doctor.Finding
	for i := range 12 {
		findings = append(findings, doctor.Finding{
			ID:       "sandbox.redundant-allow",
			Subject:  "/Users/dev/src/acme/api/pkg-" + string(rune('a'+i)),
			Profile:  "work",
			Severity: doctor.SeverityWarning,
			Message:  "redundant allow rule #" + string(rune('A'+i)) + " already covered by parent workspace",
			Fix: doctor.Fix{
				Argv:        []string{"aide", "sandbox", "allow", "--rm", "pkg-" + string(rune('a'+i))},
				SideEffects: []string{"removes rule " + string(rune('a'+i))},
			},
		})
	}
	rep := doctor.NewReport("dev", dir, findings)

	var excerptLines []string
	for i := range 15 {
		excerptLines = append(excerptLines, "trace line "+string(rune('A'+i))+": operation not permitted")
	}
	recent := &status.DiagnoseSummary{
		Path:           "/Users/dev/.cache/aide/diagnose/crash.md",
		Timestamp:      time.Now(),
		Classification: "sandbox EPERM",
		Summary:        "blocked write",
		Excerpt:        strings.Join(excerptLines, "\n"),
	}

	// 1. At width < 64 (40x12), PgDn scrolls past the list into the detail pane.
	mNarrow := doctorview.New(doctorview.Config{
		Mode:           doctorview.ModeStandalone,
		Theme:          theme,
		Report:         rep,
		RecentDiagnose: recent,
		RunFix: func(_ context.Context, _ doctor.Finding) (string, int, error) {
			return "ok", 0, nil
		},
	})
	mNarrow.SetSize(40, 12)
	reachedDet := false
	for range 12 {
		mNarrow, _ = mNarrow.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
		if strings.Contains(stripANSI(mNarrow.View(40, 12)), "Auto-Fix (f)") {
			reachedDet = true
			break
		}
	}
	if !reachedDet {
		t.Fatalf("PgDn at 40x12 never reached finding detail:\n%s", stripANSI(mNarrow.View(40, 12)))
	}

	// 2. Persisted listScroll at 80x16: move down 7 times, then up 1 time; item #A must stay scrolled off-screen.
	mMid := doctorview.New(doctorview.Config{
		Mode:   doctorview.ModeStandalone,
		Theme:  theme,
		Report: rep,
		RunFix: func(_ context.Context, _ doctor.Finding) (string, int, error) {
			return "ok", 0, nil
		},
	})
	mMid.SetSize(80, 16)
	for range 7 {
		mMid, _ = mMid.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	}
	mMid, _ = mMid.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	midView := stripANSI(mMid.View(80, 16))
	if strings.Contains(midView, "redundant allow rule #A") {
		t.Fatalf("expected persisted listScroll to keep rule #A scrolled off-screen after single 'k':\n%s", midView)
	}

	// 3. Pinned prompts in confirm ('F') and crash preview ('v') at 40x12 and 80x24.
	for _, sz := range [][2]int{{40, 12}, {80, 24}} {
		mOv := doctorview.New(doctorview.Config{
			Mode:           doctorview.ModeStandalone,
			Theme:          theme,
			Report:         rep,
			RecentDiagnose: recent,
			RunFix: func(_ context.Context, _ doctor.Finding) (string, int, error) {
				return "ok", 0, nil
			},
		})
		mOv.SetSize(sz[0], sz[1])

		mConf, _ := mOv.Update(tea.KeyPressMsg{Code: 'F', Text: "F"})
		confView := stripANSI(mConf.View(sz[0], sz[1]))
		confLines := strings.Split(confView, "\n")
		if len(confLines) > sz[1] {
			t.Fatalf("confirm %dx%d exceeded height %d (%d)", sz[0], sz[1], sz[1], len(confLines))
		}
		if !strings.Contains(confView, "Apply all safe fixes? [y/n]") {
			t.Fatalf("confirm %dx%d clipped action prompt:\n%s", sz[0], sz[1], confView)
		}

		mDiag, _ := mOv.Update(tea.KeyPressMsg{Code: 'v', Text: "v"})
		diagView := stripANSI(mDiag.View(sz[0], sz[1]))
		diagLines := strings.Split(diagView, "\n")
		if len(diagLines) > sz[1] {
			t.Fatalf("diagnose %dx%d exceeded height %d (%d)", sz[0], sz[1], sz[1], len(diagLines))
		}
		if !strings.Contains(diagView, "Press Esc or v to close preview") {
			t.Fatalf("diagnose %dx%d clipped close prompt:\n%s", sz[0], sz[1], diagView)
		}
	}
}

func TestDoctorView_SanitizesWideHeaderAndRecentCrash(t *testing.T) {
	theme := tui.DefaultTheme()
	theme.NoColor = true

	rep := sampleReport(false)
	rep.Directory.CWD = "/tmp/evil\x1b]0;INJECTED\x07\x1b[2Jpath"
	recent := &status.DiagnoseSummary{
		Classification: "panic\x1b[2J",
		Summary:        "boom\x1b]0;INJECTED\x07",
		Path:           "/tmp/diag.txt",
	}

	m := doctorview.New(doctorview.Config{
		Mode:           doctorview.ModeStandalone,
		Theme:          theme,
		Report:         rep,
		RecentDiagnose: recent,
	})
	m.SetSize(120, 30)
	out := m.View(120, 30)
	if strings.Contains(out, "\x1b]0;INJECTED") {
		t.Fatalf("raw OSC escape leaked into doctorview output:\n%q", out)
	}
	if strings.Contains(out, "\x1b[2J") {
		t.Fatalf("raw CSI clear escape leaked into doctorview output:\n%q", out)
	}
	if !strings.Contains(out, "/tmp/evil") {
		t.Fatalf("expected sanitized CWD in wide header:\n%s", out)
	}
}

func TestDoctorView_StandaloneLogoResponsiveAndEmbeddedHidden(t *testing.T) {
	rep := sampleReport(false)
	noColorFalse := false
	noColorTrue := true

	standalone := doctorview.New(doctorview.Config{
		Mode:   doctorview.ModeStandalone,
		Report: rep,
		Theme:  tui.NewTheme(tui.ThemeOptions{NoColor: &noColorFalse}),
	})
	if out := standalone.View(80, 24); !strings.Contains(out, "▄▀█ █ █▀▄ █▀▀") || !strings.Contains(out, "Doctor") {
		t.Fatalf("standalone 80x24 missing logo:\n%s", out)
	}
	if out := standalone.View(40, 12); strings.Contains(out, "▄▀█") {
		t.Fatalf("standalone 40x12 unexpectedly rendered logo:\n%s", out)
	}

	nc := doctorview.New(doctorview.Config{
		Mode:   doctorview.ModeStandalone,
		Report: rep,
		Theme:  tui.NewTheme(tui.ThemeOptions{NoColor: &noColorTrue}),
	})
	outNC := nc.View(80, 24)
	if sgrColorRE.MatchString(outNC) {
		t.Fatalf("standalone NO_COLOR 80x24 emitted SGR color escapes: %q", outNC)
	}
	if !strings.Contains(outNC, `/__\ | (_| (/_`) || strings.Contains(outNC, "▄▀█") {
		t.Fatalf("standalone NO_COLOR 80x24 unexpected logo:\n%s", outNC)
	}

	embedded := doctorview.New(doctorview.Config{
		Mode:   doctorview.ModeEmbeddedDashboard,
		Report: rep,
		Theme:  tui.NewTheme(tui.ThemeOptions{NoColor: &noColorFalse}),
	})
	if out := embedded.View(120, 34); strings.Contains(out, "▄▀█") {
		t.Fatalf("embedded doctorview unexpectedly rendered logo:\n%s", out)
	}
}
