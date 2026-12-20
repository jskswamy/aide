package dashboard_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/dashboard"
	"github.com/jskswamy/aide/internal/tui/permchat"
	zone "github.com/lrstanley/bubblezone/v2"
)

func writeTestConfigWithLayout(t *testing.T, configDir, layout string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(configDir, "profiles"), 0o750); err != nil {
		t.Fatal(err)
	}
	cfgYAML := "default_profile: default\nagents:\n  claude:\n    binary: claude\n"
	if layout != "" {
		cfgYAML += fmt.Sprintf("preferences:\n  launchpad_layout: %s\n", layout)
	}
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	profYAML := "agent: claude\n"
	if err := os.WriteFile(filepath.Join(configDir, "profiles", "default.yaml"), []byte(profYAML), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestChatCardThreeWidthVisualInvariants(t *testing.T) {
	t.Parallel()

	sizes := [][2]int{{40, 12}, {80, 24}, {120, 36}}
	layouts := []struct {
		cfgLayout    string
		wantCentered bool
	}{
		{cfgLayout: config.LaunchpadLayoutCentered, wantCentered: true},
		{cfgLayout: config.LaunchpadLayoutInline, wantCentered: true}, // dashboard runs in AltScreen
		{cfgLayout: config.LaunchpadLayoutFullscreen, wantCentered: false},
	}

	for _, lc := range layouts {
		for _, sz := range sizes {
			termW, termH := sz[0], sz[1]
			t.Run(fmt.Sprintf("%s_%dx%d", lc.cfgLayout, termW, termH), func(t *testing.T) {
				t.Parallel()
				noColor := true
				home := t.TempDir()
				cfgDir := filepath.Join(home, "cfg")
				projDir := filepath.Join(home, "proj")
				if err := os.MkdirAll(projDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(projDir, "go.mod"), []byte("module example.com/proj\n\ngo 1.24\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				writeTestConfigWithLayout(t, cfgDir, lc.cfgLayout)

				m := dashboard.NewModel(dashboard.Config{
					ConfigDir:   cfgDir,
					CWD:         projDir,
					ProjectRoot: projDir,
					HomeDir:     home,
					Cols:        termW,
					Rows:        termH,
					NoColor:     &noColor,
					Output:      io.Discard,
					Deps:        testStubDeps(),
				})
				if m.ActiveRoute() != dashboard.RouteProfileChat {
					t.Fatalf("ActiveRoute() = %q, want %q", m.ActiveRoute(), dashboard.RouteProfileChat)
				}

				raw := m.View().Content
				plain := stripDashboardANSI(raw)
				lines := strings.Split(plain, "\n")

				if len(lines) != termH {
					t.Fatalf("lines = %d, want %d:\n%s", len(lines), termH, plain)
				}
				for i, ln := range lines {
					if lw := lipgloss.Width(ln); lw > termW {
						t.Fatalf("line %d width = %d > %d: %q", i, lw, termW, ln)
					}
				}

				if lc.wantCentered {
					cardW, cardH := tui.CardInnerSize(tui.CardLayoutCentered, termW, termH)
					if !strings.Contains(plain, "╭") || !strings.Contains(plain, "╯") {
						t.Fatalf("centered chat view missing rounded border:\n%s", plain)
					}
					var cardLines []string
					for _, ln := range lines {
						trimmed := strings.TrimSpace(ln)
						if trimmed != "" {
							cardLines = append(cardLines, trimmed)
						}
					}
					if len(cardLines) != cardH+2 {
						t.Fatalf("centered card outer height = %d, want %d:\n%s", len(cardLines), cardH+2, plain)
					}
					if gotW := lipgloss.Width(cardLines[0]); gotW != cardW+4 {
						t.Fatalf("centered card outer width = %d, want %d:\n%s", gotW, cardW+4, cardLines[0])
					}
					// Bottom divider (───) must sit immediately above the status bar inside the card.
					dividerRow := cardLines[len(cardLines)-3]
					wantDivider := strings.Repeat("─", cardW)
					if !strings.Contains(dividerRow, wantDivider) {
						t.Fatalf("missing bottom divider of width %d above status bar; got row %q", cardW, dividerRow)
					}
				} else {
					if strings.HasPrefix(strings.TrimSpace(lines[0]), "╭") {
						t.Fatalf("fullscreen chat view must not wrap in rounded border:\n%s", lines[0])
					}
					dividerRow := lines[len(lines)-2]
					wantDivider := strings.Repeat("─", termW)
					if dividerRow != wantDivider {
						t.Fatalf("fullscreen bottom divider = %q, want %d '─' chars", dividerRow, termW)
					}
				}
			})
		}
	}
}

func TestChatCardShiftORestoresFullscreenManualSettings(t *testing.T) {
	t.Parallel()

	for _, sz := range [][2]int{{40, 12}, {80, 24}, {120, 36}} {
		termW, termH := sz[0], sz[1]
		t.Run(fmt.Sprintf("%dx%d", termW, termH), func(t *testing.T) {
			t.Parallel()
			noColor := true
			home := t.TempDir()
			cfgDir := filepath.Join(home, "cfg")
			projDir := filepath.Join(home, "proj")
			if err := os.MkdirAll(projDir, 0o755); err != nil {
				t.Fatal(err)
			}
			writeTestConfigWithLayout(t, cfgDir, config.LaunchpadLayoutCentered)

			var cur tea.Model = dashboard.NewModel(dashboard.Config{
				ConfigDir:   cfgDir,
				CWD:         projDir,
				ProjectRoot: projDir,
				HomeDir:     home,
				Cols:        termW,
				Rows:        termH,
				NoColor:     &noColor,
				Output:      io.Discard,
				Deps:        testStubDeps(),
			})

			// Initially centered card on RouteProfileChat.
			chatPlain := stripDashboardANSI(cur.View().Content)
			if !strings.Contains(chatPlain, "╭") {
				t.Fatalf("expected centered card border on chat route:\n%s", chatPlain)
			}

			// Shift+O switches to full-screen manual settings.
			cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'O', Text: "O"})
			if mustDashboardModel(t, cur).ActiveRoute() != dashboard.RouteProfileOverview {
				t.Fatalf("after Shift+O route = %q, want %q", mustDashboardModel(t, cur).ActiveRoute(), dashboard.RouteProfileOverview)
			}

			manualPlain := stripDashboardANSI(cur.View().Content)
			lines := strings.Split(manualPlain, "\n")
			if len(lines) > termH {
				t.Fatalf("manual lines = %d > %d", len(lines), termH)
			}
			for i, ln := range lines {
				if lw := lipgloss.Width(ln); lw > termW {
					t.Fatalf("manual line %d width = %d > %d", i, lw, termW)
				}
			}
			// Manual top bar starts immediately on line 0 (not vertically centered inside a card).
			if !strings.Contains(lines[0], "aide") {
				t.Fatalf("expected full-screen manual top bar on line 0, got %q", lines[0])
			}
			if termW >= 96 && !strings.Contains(manualPlain, "ALL PROFILES") {
				t.Fatalf("expected full-screen sidebar at %dx%d:\n%s", termW, termH, manualPlain)
			}
		})
	}
}

func TestChatCardLiveLaunchpadLayoutPropagation(t *testing.T) {
	t.Parallel()
	noColor := true
	home := t.TempDir()
	cfgDir := filepath.Join(home, "cfg")
	projDir := filepath.Join(home, "proj")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestConfigWithLayout(t, cfgDir, config.LaunchpadLayoutCentered)

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   cfgDir,
		CWD:         projDir,
		ProjectRoot: projDir,
		HomeDir:     home,
		Cols:        120,
		Rows:        36,
		NoColor:     &noColor,
		Output:      io.Discard,
		Deps:        testStubDeps(),
	})

	// Starts centered.
	before := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(before, "╭") {
		t.Fatalf("expected initial centered card border:\n%s", before)
	}

	// Open manual settings, navigate sidebar to System Health & Prefs.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'O', Text: "O"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc}) // focus sidebar
	for mustDashboardModel(t, cur).ActiveRoute() != dashboard.RouteSystemHealth {
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter}) // focus canvas

	// Switch to Preferences & Mux subtab via ']' twice (Health -> Sync -> Preferences & Mux).
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"})
	// Move down to "Launchpad Layout" and cycle twice (centered -> inline -> fullscreen).
	for i := 0; i < 20; i++ {
		if strings.Contains(stripDashboardANSI(cur.View().Content), "▸ Launchpad Layout:") {
			break
		}
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyRight}) // centered -> inline
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyRight}) // inline -> fullscreen

	healthPlain := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(healthPlain, "fullscreen") {
		t.Fatalf("expected Launchpad Layout cycled to fullscreen in System Health:\n%s", healthPlain)
	}

	// Return to RouteProfileChat without any WindowSizeMsg; layout and size must propagate immediately.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: '?', Text: "?"})
	if mustDashboardModel(t, cur).ActiveRoute() != dashboard.RouteProfileChat {
		t.Fatalf("after '?' route = %q, want %q", mustDashboardModel(t, cur).ActiveRoute(), dashboard.RouteProfileChat)
	}

	after := stripDashboardANSI(cur.View().Content)
	lines := strings.Split(after, "\n")
	if len(lines) != 36 {
		t.Fatalf("fullscreen chat lines = %d, want 36", len(lines))
	}
	if strings.HasPrefix(strings.TrimSpace(lines[0]), "╭") {
		t.Fatalf("live layout change to fullscreen still rendered centered border:\n%s", lines[0])
	}
	if lines[len(lines)-2] != strings.Repeat("─", 120) {
		t.Fatalf("live layout change to fullscreen did not resize bottom divider to 120 cols: %q", lines[len(lines)-2])
	}
}

func TestChatCardExactHeightClampingWithBannersAt40x12(t *testing.T) {
	t.Parallel()
	noColor := true
	home := t.TempDir()
	cfgDir := filepath.Join(home, "cfg")
	writeTestConfigWithLayout(t, cfgDir, config.LaunchpadLayoutCentered)

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir: cfgDir,
		CWD:       home, // neutral dir
		HomeDir:   home,
		Cols:      40,
		Rows:      12,
		NoColor:   &noColor,
		Output:    io.Discard,
		Deps:      testStubDeps(),
	})

	// Trigger a multi-line error banner by attempting ScopeProject in neutral dir.
	cur, _ = cur.Update(permchat.ConfirmMsg{
		Result: permchat.ConfirmResult{
			Scope: session.ScopeProject,
			Selected: []session.ValidatedProposalItem{
				{Kind: session.ProposalKindCapability, Value: "go", Status: session.SelectableChecked},
			},
		},
	})

	plain := stripDashboardANSI(cur.View().Content)
	lines := strings.Split(plain, "\n")
	if len(lines) != 12 {
		t.Fatalf("40x12 with banner lines = %d, want exact 12:\n%s", len(lines), plain)
	}
	for i, ln := range lines {
		if lw := lipgloss.Width(ln); lw > 40 {
			t.Fatalf("40x12 with banner line %d width = %d > 40: %q", i, lw, ln)
		}
	}
	if !strings.HasPrefix(lines[0], "╭") || !strings.HasPrefix(lines[11], "╰") {
		t.Fatalf("40x12 with banner broke card border framing:\n%s", plain)
	}
	if !strings.Contains(plain, "neutral directory") {
		t.Fatalf("expected error banner text in 40x12 view:\n%s", plain)
	}
	// Footer (divider + status bar) stays bottom-pinned inside the card (lines 9 and 10).
	cardW, _ := tui.CardInnerSize(tui.CardLayoutCentered, 40, 12)
	if !strings.Contains(lines[9], strings.Repeat("─", cardW)) {
		t.Fatalf("40x12 with banner did not bottom-pin divider on line 9: %q\nfull:\n%s", lines[9], plain)
	}
}

func TestChatCardBubblezoneManualSettingsClickHit(t *testing.T) {
	// Not parallel: reads global bubblezone DefaultManager coordinates.
	noColor := true
	home := t.TempDir()
	cfgDir := filepath.Join(home, "cfg")
	projDir := filepath.Join(home, "proj")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestConfigWithLayout(t, cfgDir, config.LaunchpadLayoutCentered)

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   cfgDir,
		CWD:         projDir,
		ProjectRoot: projDir,
		HomeDir:     home,
		Cols:        120,
		Rows:        36,
		NoColor:     &noColor,
		Output:      io.Discard,
		Deps:        testStubDeps(),
	})

	_ = cur.View()
	dashboard.WaitZoneForTest(t, "spa-manual-settings")
	z := zone.Get("spa-manual-settings")
	if z == nil || z.IsZero() {
		t.Fatal("expected non-zero bubblezone for spa-manual-settings inside centered card")
	}

	cur, _ = cur.Update(tea.MouseClickMsg{X: z.StartX, Y: z.StartY, Button: tea.MouseLeft})
	if got := mustDashboardModel(t, cur).ActiveRoute(); got != dashboard.RouteProfileOverview {
		t.Fatalf("clicking [Shift+O: Manual Settings] inside centered card routed to %q, want %q", got, dashboard.RouteProfileOverview)
	}
}

func TestDashboard_PermChatYubiKeyForwardingCaptureAndProfileReset(t *testing.T) {
	cfgDir := t.TempDir()
	home := t.TempDir()
	proj := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: work\nagents:\n  claude:\n    binary: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"work", "personal"} {
		if err := os.WriteFile(filepath.Join(cfgDir, "profiles", p+".yaml"), []byte("agent: claude\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var resetProfiles []string
	unlockStarted := make(chan struct{}, 1)
	unlockRelease := make(chan struct{})
	errLocked := errors.New("locked")

	deps := testStubDeps()
	deps.OnProfileSwitch = func(profile string) {
		resetProfiles = append(resetProfiles, profile)
	}
	deps.ExtractLockedStore = func(err error) (permchat.LockedStoreInfo, bool) {
		if errors.Is(err, errLocked) {
			return permchat.LockedStoreInfo{StoreName: "work", StorePath: filepath.Join(cfgDir, "secrets", "work.enc.yaml"), Unplugged: true, Err: err}, true
		}
		return permchat.LockedStoreInfo{}, false
	}
	deps.UnlockStore = func(ctx context.Context, _ string) error {
		select {
		case unlockStarted <- struct{}{}:
		default:
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-unlockRelease:
			return errors.New("no YubiKey found")
		}
	}
	scratchBase := t.TempDir()
	deps.AgentQuery = func(_ *config.Config, profileName, projectRoot, _ string, posture agentquery.PostureSnapshot) (*agentquery.Session, error) {
		return agentquery.NewSession(agentquery.SessionConfig{
			Role:           agentquery.RolePermissionAdvisor,
			Harness:        posture.Harness,
			ProfileName:    profileName,
			ProjectRoot:    projectRoot,
			ScratchBaseDir: scratchBase,
			Spawner:        stubLockedSpawner{err: errLocked},
		}), nil
	}

	noColor := true
	m := dashboard.NewModel(dashboard.Config{
		ConfigDir:   cfgDir,
		HomeDir:     home,
		CWD:         proj,
		ProjectRoot: proj,
		Cols:        100,
		Rows:        30,
		NoColor:     &noColor,
		Output:      io.Discard,
		Deps:        deps,
	})
	var cur tea.Model = m

	// 1. Trigger profile switch via dashboard shortcut 'p' -> Up/Enter switches from "work" to "personal"
	// and calls OnProfileSwitch; switch back to "work" for the chat unlock check.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if len(resetProfiles) == 0 || resetProfiles[0] != "personal" {
		t.Fatalf("expected OnProfileSwitch(personal) on profile switch, got %v", resetProfiles)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if resetProfiles[len(resetProfiles)-1] != "work" {
		t.Fatalf("expected OnProfileSwitch(work), got %v", resetProfiles)
	}

	// Focus chat prompt and submit a query returning errLocked.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'i', Text: "i"})
	for _, r := range "allow docker" {
		cur, _ = cur.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	cur, askCmd := cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if askCmd == nil {
		t.Fatal("expected ask command from dashboard chat")
	}
	var ykWaitCmd tea.Cmd
	if batch, ok := askCmd().(tea.BatchMsg); ok {
		for _, sub := range batch {
			if sub == nil {
				continue
			}
			msg := sub()
			if permchat.IsAsyncMsg(msg) {
				var next tea.Cmd
				cur, next = cur.Update(msg)
				if next != nil {
					ykWaitCmd = next
				}
			}
		}
	}
	if ykWaitCmd == nil {
		t.Fatalf("expected inline YubiKey unlock WaitCmd; view=%s", cur.View().Content)
	}
	<-unlockStarted

	// While inline YubiKey modal is active, Shift+O must NOT leave chat route.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'O', Text: "O", Mod: tea.ModShift})
	if got := mustDashboardModel(t, cur).ActiveRoute(); got != dashboard.RouteProfileChat {
		t.Fatalf("Shift+O bypassed active YubiKey modal and routed to %q", got)
	}

	// Unmatched yubikey.DoneMsg routes to permChat and enters retry state.
	close(unlockRelease)
	ykDone := ykWaitCmd()
	cur, _ = cur.Update(ykDone)
	if !strings.Contains(cur.View().Content, "no YubiKey found") {
		t.Fatalf("expected dashboard to forward DoneMsg to permChat and render retry error, got:\n%s", cur.View().Content)
	}

	// Dismiss retry state with Esc stays on RouteProfileChat.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if got := mustDashboardModel(t, cur).ActiveRoute(); got != dashboard.RouteProfileChat {
		t.Fatalf("Esc dismissing retry state should keep RouteProfileChat, got %q", got)
	}
}

type stubLockedSpawner struct {
	err error
}

func (s stubLockedSpawner) Prepare(context.Context, agentquery.SpawnRequest) (*agentquery.SpawnSpec, error) {
	return nil, s.err
}
