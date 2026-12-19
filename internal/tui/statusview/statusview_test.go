package statusview_test

import (
	"bytes"
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"filippo.io/age/plugin"
	"github.com/jskswamy/aide/internal/provision"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/statusview"
	"github.com/jskswamy/aide/internal/ui"
)

var (
	sgrColorRE = regexp.MustCompile(`\x1b\[[0-9;]*(?:3[0-7]|4[0-7]|9[0-7]|10[0-7]|(?:38|48);[0-9;]+)m`)
	ansiSeqRE  = regexp.MustCompile(`\x1b\[[0-9;]*(?:[A-Za-z]|z)`)
)

func stripANSI(s string) string {
	return ansiSeqRE.ReplaceAllString(s, "")
}

func sampleSnapshot() *status.Snapshot {
	return &status.Snapshot{
		CWD:              "/Users/dev/src/github.com/acme/payments",
		ProjectRoot:      "/Users/dev/src/github.com/acme/payments",
		Profile:          "work",
		MatchReason:      "path ~/src/github.com/acme/*",
		ProfileSource:    "match",
		Agent:            "claude",
		AgentBinaryPath:  "/usr/local/bin/claude",
		Harness:          "claude",
		HarnessSource:    "profile",
		HarnessConfigDir: "~/.claude-work",
		AvailableHarnesses: []ui.HarnessOption{
			{Name: "codex", ConfigDir: "~/.codex-work"},
		},
		AuthMode:            "api",
		CredentialSource:    "profile",
		CredentialSelection: []string{"anthropic"},
		Credentials: []ui.CredentialInfo{
			{Name: "anthropic", Env: []string{"ANTHROPIC_API_KEY"}, Store: "work", Key: "anthropic_key"},
		},
		SecretStore:    "work",
		SecretKeyCount: 2,
		ProjectLayerStatuses: []status.ProjectLayerStatus{
			{Layer: "local", Path: "/Users/dev/src/github.com/acme/payments/.aide.yaml", State: "trusted"},
		},
		InheritedGrants: []ui.InheritedGrant{
			{Kind: "writable", Value: "~/shared-cache", Source: "../main/.aide.yaml"},
		},
		IsolationTier: &sandbox.IsolationTier{
			Tier:    sandbox.TierPrimary,
			Backend: sandbox.BackendSeatbelt,
		},
		NetworkMode: "outbound",
		AllowPorts:  []int{443, 8443},
		ActiveGuards: []ui.GuardDisplay{
			{Name: "base", Protected: []string{"~/.ssh"}},
			{Name: "aws", Protected: []string{"~/.aws"}, Readable: []string{"~/.aws/config"}},
		},
		SkippedGuards: []ui.GuardDisplay{
			{Name: "kube", Reason: "~/.kube not found"},
		},
		OptInGuardsOff: []string{"docker-socket"},
		ExtraWritable:  []string{"~/tmp/build"},
		ExtraReadable:  []string{"~/docs/api"},
		ExtraDenied:    []string{"~/secrets"},
		NeverAllowPaths: []string{
			"~/.ssh/id_ed25519",
		},
		Capabilities: []ui.CapabilityDisplay{
			{
				Name:          "go",
				Variants:      []string{"1.27"},
				ProvenanceTag: "detected",
				Source:        "context config",
				WritablePaths: []string{"~/go/pkg/mod"},
			},
			{
				Name:          "aws",
				Source:        "--with",
				EnvVars:       []string{"AWS_PROFILE"},
				FreshGrant:    true,
				ReadablePaths: []string{"~/.aws"},
			},
		},
		SuggestedCaps: []ui.CapabilityDisplay{
			{Name: "docker", Suggested: true, DetectionHint: "Dockerfile"},
		},
		EnvItems: []ui.EnvItem{
			{Key: "ANTHROPIC_API_KEY", Badge: "🔐", Annotation: "← secrets.anthropic_key"},
			{Key: "AWS_PROFILE", Badge: "🔧", Annotation: "= prod", CredWarning: true},
			{Key: "CORP_SECRET", Badge: "⊘", Annotation: "never-allow", Blocked: true},
		},
		AutoApprove:    true,
		ProvisionDrift: provision.DriftConfigChanged,
		ProvisionDriftMsg: "work provisioning drifted from config",
		PreLaunchNotices: []string{
			"using worktree inherited grant from main checkout",
		},
		PostureAlerts: []status.PostureAlert{
			{
				Severity: "warning",
				Code:     "auto_approve",
				Message:  "auto-approve (--auto-approve) is enabled",
				NextStep: "Pass --no-auto-approve or set yolo: false",
			},
			{
				Severity: "warning",
				Code:     "provision.drift",
				Message:  "work provisioning drifted from config",
				NextStep: "Run: aide sync",
			},
		},
		LiveSessions: []status.LiveSessionInfo{
			{
				PID:           4242,
				AideSessionID: "sess-1234",
				Profile:       "work",
				Harness:       "claude",
				CWD:           "/Users/dev/src/github.com/acme/payments",
				StartTime:     time.Now().Add(-15 * time.Minute).Unix(),
				Current:       true,
				Generation:    2,
			},
		},
		RecentDiagnose: &status.DiagnoseSummary{
			Path:           "/Users/dev/.cache/aide/diagnose/2026-12-10.md",
			Timestamp:      time.Now().Add(-30 * time.Minute),
			Classification: "sandbox EPERM",
			Summary:        "blocked write to /etc/hosts",
			Excerpt:        "open /etc/hosts: operation not permitted",
		},
	}
}

func TestStatusView_RenderCompactAndStaticParity(t *testing.T) {
	t.Parallel()
	snap := sampleSnapshot()

	noColorTrue := true
	asciiTheme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColorTrue})

	var compactBuf bytes.Buffer
	if err := statusview.RenderCompact(&compactBuf, snap, asciiTheme, 100); err != nil {
		t.Fatalf("RenderCompact: %v", err)
	}
	compactOut := compactBuf.String()
	if strings.Contains(compactOut, "\x1b[") {
		t.Fatalf("RenderCompact with NoColor emitted ANSI escape: %q", compactOut)
	}
	for _, want := range []string{
		"aide · work",
		"claude",
		"~/.claude-work",
		"Matched",
		"Provider",
		"Sandbox",
		"Tools",
		"auto-approve",
		"→ Pass --no-auto-approve or set yolo: false",
		"→ Run: aide sync",
	} {
		if !strings.Contains(compactOut, want) {
			t.Errorf("RenderCompact missing %q:\n%s", want, compactOut)
		}
	}

	var staticBuf bytes.Buffer
	if err := statusview.RenderStatic(&staticBuf, snap, asciiTheme, 100); err != nil {
		t.Fatalf("RenderStatic: %v", err)
	}
	staticOut := staticBuf.String()
	if strings.Contains(staticOut, "\x1b[") {
		t.Fatalf("RenderStatic with NoColor emitted ANSI escape: %q", staticOut)
	}
	for _, want := range []string{
		"Posture Alerts",
		"Routing & Identity",
		"Project & Worktree",
		"Isolation & Guards",
		"Tools & Capabilities",
		"Environment & Secrets",
		"Live Sessions",
		"Recent Crash",
		"ANTHROPIC_API_KEY",
		"CORP_SECRET",
		"sess-1234",
		"blocked write to /etc/hosts",
		"ON (--auto-approve)",
		"Pass --no-auto-approve or set yolo: false",
	} {
		if !strings.Contains(staticOut, want) {
			t.Errorf("RenderStatic missing %q:\n%s", want, staticOut)
		}
	}
}

func TestStatusView_InteractiveFilterOpenAndDoctorCallbacks(t *testing.T) {
	t.Parallel()
	snap := sampleSnapshot()
	noColor := true
	theme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	var openedSection statusview.TargetSection
	var openedDoctor bool
	m := statusview.New(statusview.Config{
		Mode:     statusview.ModeStandalone,
		Theme:    theme,
		Snapshot: snap,
		OnOpenSection: func(sec statusview.TargetSection) tea.Cmd {
			openedSection = sec
			return nil
		},
		OnOpenDoctor: func() tea.Cmd {
			openedDoctor = true
			return nil
		},
		OnResolveSecrets: func(_ context.Context, _ *plugin.ClientUI) (*status.Snapshot, error) {
			return snap, nil
		},
	})
	m.SetSize(120, 34)

	// '/' enters filter mode, typing 'aws' narrows list to Tools & Capabilities / Isolation, Enter exits filter, Enter opens section.
	m, _ = m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	if !m.IsCapturingInput() {
		t.Fatal("expected IsCapturingInput() == true while filtering")
	}
	for _, ch := range "ANTHROPIC_API_KEY" {
		m, _ = m.Update(tea.KeyPressMsg{Code: ch, Text: string(ch)})
	}
	// Exit filter input with Enter, keeping narrowed selection.
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.IsCapturingInput() {
		t.Fatal("expected IsCapturingInput() == false after Enter exits filter")
	}
	filteredView := stripANSI(m.View(120, 34))
	if !strings.Contains(filteredView, "Environment & Secrets") {
		t.Fatalf("expected filter 'ANTHROPIC_API_KEY' to match Environment & Secrets:\n%s", filteredView)
	}

	// Enter on focused item invokes OnOpenSection.
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if openedSection != statusview.SectionProviders {
		t.Fatalf("openedSection = %q, want %q", openedSection, statusview.SectionProviders)
	}

	// Esc clears filter, then 'd' calls OnOpenDoctor.
	if !m.HandleEsc() {
		t.Fatal("expected HandleEsc to clear active filter query")
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	if !openedDoctor {
		t.Fatal("expected 'd' to invoke OnOpenDoctor")
	}
}

func TestStatusView_VisualInvariantsFourWidths(t *testing.T) {
	t.Parallel()
	snap := sampleSnapshot()
	widths := [][2]int{{40, 12}, {80, 24}, {120, 34}, {180, 45}}

	for _, noColor := range []bool{false, true} {
		nc := noColor
		theme := tui.NewTheme(tui.ThemeOptions{NoColor: &nc})
		for _, sz := range widths {
			m := statusview.New(statusview.Config{
				Mode:     statusview.ModeStandalone,
				Theme:    theme,
				Snapshot: snap,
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

			// At 64 <= width < 96, divider Y-position must stay stable across j/k.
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

			// At width < 64, scroll badge must appear when content overflows.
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

func TestStatusView_ResolveSecretsViaYubiKeyAndModeQuit(t *testing.T) {
	t.Parallel()
	snap := sampleSnapshot()
	noColor := true
	theme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	resolved := sampleSnapshot()
	resolved.SecretKeys = []string{"anthropic_key", "openai_key"}
	resolved.EnvItems[0].ResolvedValue = "sk-a••••••••"

	m := statusview.New(statusview.Config{
		Mode:     statusview.ModeEmbedded,
		Theme:    theme,
		Snapshot: snap,
		OnResolveSecrets: func(_ context.Context, ui *plugin.ClientUI) (*status.Snapshot, error) {
			if ui != nil && ui.DisplayMessage != nil {
				_ = ui.DisplayMessage("yubikey", "Touch YubiKey")
			}
			return resolved, nil
		},
	})
	m.SetSize(100, 30)

	// ModeEmbedded must not quit on q or esc.
	var cmd tea.Cmd
	m, cmd = m.Update(tea.KeyPressMsg{Code: 'q', Text: "q"})
	if cmd != nil {
		t.Fatalf("ModeEmbedded 'q' returned non-nil cmd: %v", cmd)
	}

	// 'r' starts yubikey.Session and resolves snapshot.
	m, cmd = m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	if cmd == nil {
		t.Fatal("expected 'r' to start resolve session")
	}
	for step := 0; step < 5 && cmd != nil; step++ {
		msg := cmd()
		m, cmd = m.Update(msg)
	}
	if m.IsCapturingInput() {
		t.Fatal("expected yubikey modal closed after DoneMsg")
	}
	if len(m.Snapshot().SecretKeys) != 2 {
		t.Fatalf("SecretKeys = %v, want 2 resolved keys", m.Snapshot().SecretKeys)
	}
	// Navigate to Environment & Secrets and verify the redacted value is rendered.
	for range 5 {
		m, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	}
	if !strings.Contains(stripANSI(m.View(100, 30)), "sk-a") {
		t.Fatalf("expected resolved redacted value in Environment & Secrets view:\n%s", stripANSI(m.View(100, 30)))
	}
}

func isQuitCmd(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	_, ok := cmd().(tea.QuitMsg)
	return ok
}

func TestStatusView_CtrlCQuitsStandaloneAndCancelsYubiKey(t *testing.T) {
	t.Parallel()
	snap := sampleSnapshot()
	noColor := true
	theme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})
	ctrlC := tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}

	// 1. Standalone Ctrl+C quits from idle and from '/' filter.
	m := statusview.New(statusview.Config{
		Mode:     statusview.ModeStandalone,
		Theme:    theme,
		Snapshot: snap,
	})
	m.SetSize(100, 30)
	_, cmd := m.Update(ctrlC)
	if !isQuitCmd(cmd) {
		t.Fatal("expected Ctrl+C in ModeStandalone to emit tea.QuitMsg")
	}

	m, _ = m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	if !m.IsCapturingInput() {
		t.Fatal("expected filtering active")
	}
	_, cmd = m.Update(ctrlC)
	if !isQuitCmd(cmd) {
		t.Fatal("expected Ctrl+C during '/' filter in ModeStandalone to emit tea.QuitMsg")
	}

	// 2. Standalone Ctrl+C during active YubiKey session cancels session and quits.
	cancelled := make(chan struct{})
	mYK := statusview.New(statusview.Config{
		Mode:     statusview.ModeStandalone,
		Theme:    theme,
		Snapshot: snap,
		OnResolveSecrets: func(ctx context.Context, _ *plugin.ClientUI) (*status.Snapshot, error) {
			<-ctx.Done()
			close(cancelled)
			return nil, ctx.Err()
		},
	})
	mYK.SetSize(100, 30)
	mYK, _ = mYK.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	if !mYK.IsCapturingInput() {
		t.Fatal("expected yubikey modal active after 'r'")
	}
	mYK, cmd = mYK.Update(ctrlC)
	if !isQuitCmd(cmd) {
		t.Fatal("expected Ctrl+C during YubiKey prompt in ModeStandalone to emit tea.QuitMsg")
	}
	if mYK.IsCapturingInput() {
		t.Fatal("expected yubikey modal dismissed after Ctrl+C")
	}
	select {
	case <-cancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for YubiKey session context cancellation on Ctrl+C")
	}

	// 3. Embedded Ctrl+C does not quit statusview itself.
	mEmb := statusview.New(statusview.Config{
		Mode:     statusview.ModeEmbedded,
		Theme:    theme,
		Snapshot: snap,
	})
	mEmb.SetSize(100, 30)
	_, cmd = mEmb.Update(ctrlC)
	if isQuitCmd(cmd) {
		t.Fatal("ModeEmbedded must not emit tea.QuitMsg on Ctrl+C")
	}
}

func TestStatusView_NarrowDetailScrollAndPersistedListScroll(t *testing.T) {
	t.Parallel()
	snap := sampleSnapshot()
	noColor := true
	theme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	// 1. At width < 64 (40x12), PgDn scrolls past the 8-item list into the detail pane.
	m := statusview.New(statusview.Config{
		Mode:     statusview.ModeStandalone,
		Theme:    theme,
		Snapshot: snap,
	})
	m.SetSize(40, 12)
	initial := stripANSI(m.View(40, 12))
	if strings.Contains(initial, "⚠ auto-approve") {
		t.Fatalf("expected detail section initially below the fold at 40x12:\n%s", initial)
	}
	reachedDetail := false
	for range 5 {
		m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
		cur := stripANSI(m.View(40, 12))
		if strings.Contains(cur, "▎ Posture Alerts") || strings.Contains(cur, "Pass --no-yolo") {
			reachedDetail = true
			break
		}
	}
	if !reachedDetail {
		t.Fatalf("PgDn at 40x12 never reached detail lines:\n%s", stripANSI(m.View(40, 12)))
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	if !strings.Contains(stripANSI(m.View(40, 12)), "Posture Alerts") {
		t.Fatalf("PgUp at 40x12 did not scroll back to top list:\n%s", stripANSI(m.View(40, 12)))
	}

	// 2. Persisted listScroll: moving down past visH and stepping back up 1 row keeps scroll window steady.
	// At 80x14, availH = 14 - 2 (heading) - 1 (footer) = 11, detailH = 5, listH = 5 (8 items total).
	mMid := statusview.New(statusview.Config{
		Mode:     statusview.ModeStandalone,
		Theme:    theme,
		Snapshot: snap,
	})
	mMid.SetSize(80, 14)
	for range 6 {
		mMid, _ = mMid.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	}
	afterDown := stripANSI(mMid.View(80, 14))
	if strings.Contains(afterDown, "Posture Alerts") || strings.Contains(afterDown, "Routing & Identity") {
		t.Fatalf("expected items 0-1 scrolled out after 6 j steps:\n%s", afterDown)
	}
	// Stepping up 1 row ('k') moves cursor from index 6 to 5 (still within [2..6]); window must NOT snap back to items 0-1.
	mMid, _ = mMid.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	afterUpOne := stripANSI(mMid.View(80, 14))
	if strings.Contains(afterUpOne, "Posture Alerts") || strings.Contains(afterUpOne, "Routing & Identity") {
		t.Fatalf("expected persisted listScroll window to remain scrolled past items 0-1 on single 'k':\n%s", afterUpOne)
	}
}

func TestStatusView_StandaloneLogoResponsiveAndEmbeddedHidden(t *testing.T) {
	snap := sampleSnapshot()
	snap.ProjectRoot = "/Users/alice/source/github.com/acme/aide"

	noColorFalse := false
	noColorTrue := true

	standalone := statusview.New(statusview.Config{
		Mode:     statusview.ModeStandalone,
		Snapshot: snap,
		Theme:    tui.NewTheme(tui.ThemeOptions{NoColor: &noColorFalse}),
	})
	if out := stripANSI(standalone.View(80, 24)); !strings.Contains(out, "▄▀█ █ █▀▄ █▀▀") || !strings.Contains(out, "acme/aide") {
		t.Fatalf("standalone 80x24 missing logo or subtitle:\n%s", out)
	}
	if out := stripANSI(standalone.View(40, 12)); strings.Contains(out, "▄▀█") {
		t.Fatalf("standalone 40x12 unexpectedly rendered logo:\n%s", out)
	}

	nc := statusview.New(statusview.Config{
		Mode:     statusview.ModeStandalone,
		Snapshot: snap,
		Theme:    tui.NewTheme(tui.ThemeOptions{NoColor: &noColorTrue}),
	})
	outNC := nc.View(80, 24)
	if sgrColorRE.MatchString(outNC) {
		t.Fatalf("standalone NO_COLOR 80x24 emitted SGR color escapes: %q", outNC)
	}
	if !strings.Contains(outNC, `/__\ | (_| (/_`) || strings.Contains(outNC, "▄▀█") {
		t.Fatalf("standalone NO_COLOR 80x24 unexpected logo:\n%s", outNC)
	}

	embedded := statusview.New(statusview.Config{
		Mode:     statusview.ModeEmbedded,
		Snapshot: snap,
		Theme:    tui.NewTheme(tui.ThemeOptions{NoColor: &noColorFalse}),
	})
	if out := stripANSI(embedded.View(120, 34)); strings.Contains(out, "▄▀█") {
		t.Fatalf("embedded statusview unexpectedly rendered logo:\n%s", out)
	}
}

func TestStatusView_CompactAlertAndPostureClutterCleanup(t *testing.T) {
	t.Parallel()
	noColor := true
	theme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	snap := &status.Snapshot{
		MatchReason: "project override on top of path glob match: ~/src/*",
		Capabilities: []ui.CapabilityDisplay{
			{Name: "nix", Variants: []string{"nix"}},
			{Name: "go", Variants: []string{"1.24"}},
		},
		PreLaunchNotices: []string{
			"skipped: ~/.aws (not found)",
			"skipped: ~/.kube (not found)",
			"real launch notice",
		},
	}

	posture := strings.Join(statusview.CompactPostureLines(snap, theme, 100), "\n")
	if strings.Contains(posture, "Provider") || strings.Contains(posture, "none configured") {
		t.Errorf("CompactPostureLines should omit Provider when none configured:\n%s", posture)
	}
	if !strings.Contains(posture, "This folder (+ ~/src/*)") {
		t.Errorf("CompactPostureLines should shorten match reason:\n%s", posture)
	}
	if strings.Contains(posture, "nix (nix)") || !strings.Contains(posture, "nix") || !strings.Contains(posture, "go (1.24)") {
		t.Errorf("CompactPostureLines should deduplicate nix (nix) while keeping go (1.24):\n%s", posture)
	}

	snapProf := &status.Snapshot{MatchReason: "project override on top of --profile work"}
	postureProf := strings.Join(statusview.CompactPostureLines(snapProf, theme, 100), "\n")
	if !strings.Contains(postureProf, "This folder (+ profile work)") {
		t.Errorf("CompactPostureLines should shorten --profile override reason:\n%s", postureProf)
	}

	alerts := statusview.CompactAlertLines(snap, theme, 100)
	joined := strings.Join(alerts, "\n")
	if strings.Contains(joined, "skipped: ~/.aws") || strings.Contains(joined, "skipped: ~/.kube") {
		t.Errorf("CompactAlertLines should collapse skipped: notices:\n%s", joined)
	}
	if !strings.Contains(joined, "⚠ real launch notice") {
		t.Errorf("CompactAlertLines should keep real launch notice:\n%s", joined)
	}
	if !strings.Contains(joined, "○ 2 optional paths skipped (not found) — Shift+O › Health") {
		t.Errorf("CompactAlertLines missing collapsed skipped summary:\n%s", joined)
	}

	// Single skipped path uses singular wording.
	single := strings.Join(statusview.CompactAlertLines(&status.Snapshot{
		PreLaunchNotices: []string{"skipped: ~/.aws (not found)"},
	}, theme, 100), "\n")
	if !strings.Contains(single, "○ 1 optional path skipped (not found)") {
		t.Errorf("CompactAlertLines single skipped unexpected:\n%s", single)
	}
}
