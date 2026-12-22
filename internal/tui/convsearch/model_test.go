package convsearch

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	zone "github.com/lrstanley/bubblezone/v2"

	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/mux"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/yubikey"
	"github.com/jskswamy/aide/internal/ui"
	"github.com/jskswamy/aide/pkg/conversation"
)

var (
	sgrColorRE   = regexp.MustCompile(`\x1b\[[0-9;]*(?:3[0-9]|4[0-9]|9[0-7]|10[0-7]|(?:38|48);[0-9;]+)m`)
	sgrSolidBGRE = regexp.MustCompile(`\x1b\[[0-9;]*(?:4[0-7]|10[0-7]|48;[0-9;]+)m`)
)

func pumpCmd(m Model, cmd tea.Cmd) Model {
	if cmd == nil {
		return m
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, c := range batch {
			m = pumpCmd(m, c)
		}
		return m
	}
	m, _ = m.Update(msg)
	return m
}

func sampleSessions() []conversation.Session {
	now := time.Now()
	return []conversation.Session{
		{
			Harness:          "claude",
			SessionID:        "sess-claude-1",
			Workspace:        "/work/billing",
			Title:            "Fix Stripe webhook retry loop",
			FirstUserSnippet: "webhooks are retrying forever",
			LastTurnSnippet:  "Added idempotency key check",
			UpdatedAt:        now.Add(-10 * time.Minute),
		},
		{
			Harness:          "codex",
			SessionID:        "sess-codex-2",
			Workspace:        "/work/auth",
			Title:            "Migrate OAuth PKCE flow",
			FirstUserSnippet: "upgrade oauth client",
			LastTurnSnippet:  "All PKCE tests pass",
			UpdatedAt:        now.Add(-2 * time.Hour),
		},
	}
}

func sampleSnapshot(agentName string, alerts []status.PostureAlert) *status.Snapshot {
	return &status.Snapshot{
		Profile:       "work",
		MatchReason:   "git remote acme/billing",
		Agent:         agentName,
		SandboxDisabled: false,
		IsolationTier: &sandbox.IsolationTier{Tier: sandbox.TierPrimary, Backend: sandbox.BackendSeatbelt},
		NetworkMode:   "default",
		Capabilities:  []ui.CapabilityDisplay{{Name: "gh"}, {Name: "aws"}},
		PostureAlerts: alerts,
	}
}

func findLineContaining(view, substr string) (idx int, line string) {
	for i, l := range strings.Split(tui.StripANSI(zone.Scan(view)), "\n") {
		if strings.Contains(l, substr) {
			return i, l
		}
	}
	return -1, ""
}

var zoneSyncSeq atomic.Uint64

func waitZone(t *testing.T, id string) *zone.ZoneInfo {
	t.Helper()
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if z := zone.Get(id); !z.IsZero() {
			return z
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for BubbleZone %q", id)
	return nil
}

func scanAndWaitZone(t *testing.T, rawView, id string) (string, *zone.ZoneInfo) {
	t.Helper()
	tui.EnsureZoneManager()
	sentinel := "cs-sync-" + string(rune('a'+int(zoneSyncSeq.Add(1)%26))) + "-" + time.Now().Format("150405.000000000")
	_ = zone.Scan(zone.Mark(sentinel, "x"))
	_ = waitZone(t, sentinel)
	zone.Clear(sentinel)
	zone.Clear(id)
	scanned := zone.Scan(rawView)
	return scanned, waitZone(t, id)
}

func TestConvSearch_Gear0FilterAndProvenanceWarnings(t *testing.T) {
	now := time.Now()
	sessions := append(sampleSessions(), conversation.Session{
		Harness:   "opencode",
		SessionID: "ses_abc123",
		Workspace: "/work/gateway",
		Title:     "OpenCode rate limiter refactor",
		UpdatedAt: now.Add(-5 * time.Minute),
	})
	m := New(Config{
		Theme:       tui.NewTheme(tui.ThemeOptions{}),
		ProfileName: "work",
		CurrentCWD:  "/work/billing",
		HomeDir:     "/home/alice",
		Standalone:  true,
		Width:       120,
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{
				Sessions:         sessions,
				ScannedProviders: 3,
				SkippedProviders: map[string]string{"agy": "default profile only"},
				Warnings:         map[string]string{"opencode": "schema mismatch"},
				Truncated:        true,
			}
		},
	})

	loadCmd := m.EnsureLoaded()
	if !m.Loaded() || !m.localPending {
		t.Fatal("expected loaded with pending session discovery")
	}
	if loadCmd == nil {
		t.Fatal("expected non-nil load cmd")
	}
	m, _ = m.Update(loadCmd())
	if m.localPending {
		t.Fatal("expected localPending=false after load completes")
	}
	// Default Folder filter is [This folder] (/work/billing).
	if len(m.rows) != 1 || m.rows[0].id != "claude\x00sess-claude-1" {
		t.Fatalf("expected default [This folder] to show 1 billing session, got %+v", m.rows)
	}
	if !strings.Contains(m.View(), "skipped agy: default profile only") {
		t.Fatalf("expected skipped agy provenance badge:\n%s", m.View())
	}
	if !strings.Contains(m.View(), "opencode: schema mismatch") {
		t.Fatalf("expected provider warning provenance badge:\n%s", m.View())
	}
	if !strings.Contains(m.View(), "capped at 400") {
		t.Fatalf("expected truncation badge:\n%s", m.View())
	}
	if len(m.allSessions) != 3 {
		t.Fatalf("expected 3 loaded sessions, got %d", len(m.allSessions))
	}

	// Toggle Folder (f) to [All] so cross-folder PKCE session is visible.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
	if len(m.rows) != 3 {
		t.Fatalf("expected 3 sessions after toggling Folder to [All], got %d", len(m.rows))
	}

	// Filter with '/' for "PKCE".
	m, _ = m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	if !m.IsCapturingInput() {
		t.Fatal("expected IsCapturingInput true in modeFilter")
	}
	for _, r := range "PKCE" {
		m, _ = m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if len(m.rows) != 1 || m.rows[0].id != "codex\x00sess-codex-2" {
		t.Fatalf("expected 1 filtered item (codex PKCE), got %+v", m.rows)
	}

	// Enter opens match directly in 1 Enter on standalone cross-dir native resume (no peer collision).
	var selCmd tea.Cmd
	m, selCmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.mode == modeConfirm || selCmd == nil {
		t.Fatalf("expected 1-Enter standalone cross-dir native resume from modeFilter, got mode=%v cmd=%v", m.mode, selCmd != nil)
	}
	sm, ok := selCmd().(SelectMsg)
	if !ok || sm.SameDir || sm.Action.Kind != LaunchResume || sm.Action.Workspace != "/work/auth" {
		t.Fatalf("unexpected SelectMsg from 1-Enter cross-dir resume: %+v (ok=%v)", sm, ok)
	}
	if m.IsCapturingInput() {
		t.Fatal("expected IsCapturingInput false after Enter exits modeFilter")
	}

	// Esc clears active filter and restores all 3 items.
	if !m.HandleEsc() {
		t.Fatal("expected Esc to clear active filter")
	}
	if len(m.rows) != 3 {
		t.Fatalf("expected all 3 items restored after clearing filter, got %d", len(m.rows))
	}
}

func TestConvSearch_Gear1RankingAndPeerCollisionConfirm(t *testing.T) {
	var seenTarget string
	m := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:        "work",
		CurrentCWD:         "/work/billing",
		HomeDir:            "/home/alice",
		DefaultHarness:     "claude",
		AvailableHarnesses: []string{"claude", "codex"},
		Standalone:         true,
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{
				Sessions:         sampleSessions(),
				ScannedProviders: 2,
			}
		},
		DiscoverPeers: func() ([]sessionctl.Meta, error) {
			return []sessionctl.Meta{
				{PID: 4242, Profile: "work", Harness: "codex", ProjectRoot: "/work/auth", HarnessSessionID: "sess-codex-2"},
			}, nil
		},
		AskFunc: func(_ context.Context, targetHarness, _ string, _ []conversation.Session, _ bool) (agentquery.AskResult, error) {
			seenTarget = targetHarness
			return agentquery.AskResult{
				Matches: []agentquery.ConversationMatch{
					{Harness: "codex", SessionID: "sess-codex-2", Reason: "OAuth PKCE migration"},
				},
			}, nil
		},
	})
	m = pumpCmd(m, m.EnsureLoaded())

	// Switch target assistant to codex, then press '?' -> type query -> Enter.
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	if m.TargetHarness() != "codex" {
		t.Fatalf("expected target codex after right arrow, got %q", m.TargetHarness())
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	if !m.IsCapturingInput() {
		t.Fatal("expected IsCapturingInput true in modeAsk")
	}
	m.askInput.SetValue("where did I migrate oauth?")
	m, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.InFlight() || cmd == nil {
		t.Fatal("expected in-flight search")
	}
	// Focus returns immediately to list while '?' streams!
	if m.IsCapturingInput() {
		t.Fatal("expected focus immediately returned to list while '?' streams")
	}

	var doneMsg tea.Msg
	if batch, ok := cmd().(tea.BatchMsg); ok {
		for _, c := range batch {
			if c == nil {
				continue
			}
			if res := c(); res != nil {
				if _, isDone := res.(askDoneMsg); isDone {
					doneMsg = res
				}
			}
		}
	}
	m, _ = m.Update(doneMsg)
	if seenTarget != "codex" {
		t.Fatalf("expected AskFunc targetHarness=codex, got %q", seenTarget)
	}
	// Ranked match outside This folder auto-widens Folder to [All] and hoists to top.
	if len(m.rows) < 1 || m.rows[0].id != "codex\x00sess-codex-2" {
		t.Fatalf("expected ranked codex session hoisted to top, got %+v", m.rows)
	}

	// Press Enter -> opens confirmation panel with live peer collision warning & cross-dir note.
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.mode != modeConfirm {
		t.Fatalf("expected modeConfirm, got %v", m.mode)
	}
	view := zone.Scan(m.View())
	if !strings.Contains(view, "Active in another window: PID 4242") {
		t.Fatalf("expected live peer collision warning in confirm view:\n%s", view)
	}
	if !strings.Contains(view, "Cross-directory") {
		t.Fatalf("expected Cross-directory warning in confirm view:\n%s", view)
	}

	// Press Enter -> emits SelectMsg with SameDir=false and populated LaunchAction.
	_, selCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if selCmd == nil {
		t.Fatal("expected SelectMsg cmd")
	}
	sm, ok := selCmd().(SelectMsg)
	if !ok {
		t.Fatalf("expected SelectMsg, got %T", selCmd())
	}
	if sm.SameDir || sm.Entry.Harness != "codex" || sm.Entry.SessionID != "sess-codex-2" {
		t.Fatalf("unexpected SelectMsg: %+v", sm)
	}
	if sm.Action.Kind != LaunchResume || sm.Action.TargetHarness != "codex" || sm.Action.SourceHarness != "codex" || sm.Action.SessionID != "sess-codex-2" {
		t.Fatalf("unexpected LaunchAction: %+v", sm.Action)
	}
}

func TestConvSearch_InitCancelAndValidation(t *testing.T) {
	// 1. Init() via BubbleTea value-receiver pattern schedules LoadSessions.
	m := New(Config{
		Theme:       tui.NewTheme(tui.ThemeOptions{}),
		ProfileName: "work",
		CurrentCWD:  "/work/billing",
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{
				Sessions: []conversation.Session{
					{Harness: "claude", SessionID: "../bad-id", Workspace: "/work/a", Title: "Bad ID"},
					{Harness: "agy", SessionID: "12345678-1234-1234-1234-1234567890ab", Workspace: "/work/b", Title: "Ineligible Agy"},
				},
				ScannedProviders: 2,
			}
		},
	})
	initCmd := m.Init()
	if initCmd == nil {
		t.Fatal("expected non-nil Init cmd")
	}
	m, loadCmd := m.Update(initCmd())
	if !m.Loaded() || !m.localPending || loadCmd == nil {
		t.Fatalf("expected live model scheduled via Init()->Update(): loaded=%v localPending=%v", m.Loaded(), m.localPending)
	}
	// Cancel drops stale LoadSessions result.
	stale := loadCmd()
	m.Cancel()
	m, _ = m.Update(stale)
	if len(m.allSessions) != 0 {
		t.Fatalf("expected stale load msg dropped after Cancel(), got %d sessions", len(m.allSessions))
	}
	// Re-run cleanly on a fresh model for Enter validation assertions.
	m = New(Config{
		Theme:       tui.NewTheme(tui.ThemeOptions{}),
		ProfileName: "work",
		CurrentCWD:  "/work/billing",
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{
				Sessions: []conversation.Session{
					{Harness: "claude", SessionID: "../bad-id", Workspace: "/work/a", Title: "Bad ID"},
					{Harness: "agy", SessionID: "12345678-1234-1234-1234-1234567890ab", Workspace: "/work/b", Title: "Ineligible Agy"},
				},
				ScannedProviders: 2,
			}
		},
	})
	m, _ = m.Update(m.EnsureLoaded()())

	// 2. Invalid SessionID is rejected on Enter.
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.mode == modeConfirm || !strings.Contains(m.errMsg, "invalid session ID") {
		t.Fatalf("expected invalid session ID rejection, got mode=%v err=%q", m.mode, m.errMsg)
	}

	// 3. Ineligible harness (agy on non-default profile 'work') is rejected on Enter.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.mode == modeConfirm || !strings.Contains(m.errMsg, "not eligible") {
		t.Fatalf("expected ineligible harness rejection, got mode=%v err=%q", m.mode, m.errMsg)
	}
}

func TestConvSearch_LaunchpadRowsCurrentHandoffAndInitialCursor(t *testing.T) {
	// Bare aide Launchpad: ShowNewRow + InitialCursor=0.
	mNew := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:        "work",
		CurrentCWD:         "/work/billing",
		ShowNewRow:         true,
		InitialCursor:      0,
		AvailableHarnesses: []string{"claude", "pi", "codex"},
		DefaultHarness:     "claude",
		Standalone:         true,
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{Sessions: sampleSessions(), ScannedProviders: 2}
		},
	})
	mNew = pumpCmd(mNew, mNew.EnsureLoaded())
	if mNew.cursor != 0 || mNew.rows[0].kind != rowNew {
		t.Fatalf("expected cursor on Row 0 (+ New conversation), got cursor=%d kind=%v", mNew.cursor, mNew.rows[0].kind)
	}
	// Right arrow switches to pi; Enter emits LaunchNew for pi.
	mNew, _ = mNew.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	_, cmd := mNew.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	sm, ok := cmd().(SelectMsg)
	if !ok || sm.Action.Kind != LaunchNew || sm.Action.TargetHarness != "pi" || !sm.Action.SameDir {
		t.Fatalf("unexpected LaunchNew action: %+v (ok=%v)", sm.Action, ok)
	}

	// aide resume: ShowNewRow + InitialCursor=1 lands on most recent session after async load.
	mRes := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:        "work",
		CurrentCWD:         "/work/billing",
		ShowNewRow:         true,
		InitialCursor:      1,
		AvailableHarnesses: []string{"claude", "pi"},
		DefaultHarness:     "claude",
		Standalone:         true,
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{Sessions: sampleSessions(), ScannedProviders: 2}
		},
	})
	mRes = pumpCmd(mRes, mRes.EnsureLoaded())
	if mRes.cursor != 1 || mRes.rows[1].kind != rowSession {
		t.Fatalf("expected aide resume cursor on Row 1 (first session), got cursor=%d rows=%d", mRes.cursor, len(mRes.rows))
	}

	// Ctrl+] 2 Switch: ShowNewRow + CurrentSession pinned as Row 1 -> ←/→ + Enter emits LaunchHandoff.
	mSw := New(Config{
		Theme:       tui.NewTheme(tui.ThemeOptions{}),
		ProfileName: "work",
		CurrentCWD:  "/work/billing",
		Embedded:    true,
		ShowNewRow:  true,
		CurrentSession: &CurrentSessionEntry{
			Harness:   "claude",
			SessionID: "curr-123",
			Workspace: "/work/billing",
			Title:     "Refactor webhook retry",
		},
		AvailableHarnesses: []string{"claude", "opencode"},
		DefaultHarness:     "claude",
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{Sessions: sampleSessions(), ScannedProviders: 2}
		},
	})
	mSw = pumpCmd(mSw, mSw.EnsureLoaded())
	if len(mSw.rows) < 2 || mSw.rows[0].kind != rowNew || mSw.rows[1].kind != rowCurrent {
		t.Fatalf("expected Row 0=new, Row 1=current, got %+v", mSw.rows)
	}
	mSw, _ = mSw.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if mSw.cursor != 1 {
		t.Fatalf("expected cursor at Row 1, got %d", mSw.cursor)
	}
	// Same assistant shows helpful hint instead of emitting handoff.
	mSw, sameCmd := mSw.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if sameCmd != nil || mSw.infoMsg == "" {
		t.Fatalf("expected hint when pressing Enter on current session with same assistant, cmd=%v info=%q", sameCmd, mSw.infoMsg)
	}
	// Switch target assistant to opencode -> Enter emits LaunchHandoff!
	mSw, _ = mSw.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	_, hoCmd := mSw.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if hoCmd == nil {
		t.Fatal("expected LaunchHandoff SelectMsg cmd")
	}
	ho, ok := hoCmd().(SelectMsg)
	if !ok || ho.Action.Kind != LaunchHandoff || ho.Action.SourceHarness != "claude" || ho.Action.TargetHarness != "opencode" || ho.Action.SessionID != "curr-123" {
		t.Fatalf("unexpected LaunchHandoff action: %+v (ok=%v)", ho.Action, ok)
	}
}

func TestConvSearch_TargetAssistantZeroHorizontalShift(t *testing.T) {
	harnesses := []string{"claude", "pi", "opencode", "codex"}
	m := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:        "work",
		CurrentCWD:         "/work/billing",
		ShowNewRow:         true,
		AvailableHarnesses: harnesses,
		DefaultHarness:     "claude",
		Width:              100,
		Height:             30,
	})

	var baselinePositions []int
	var baselineWidth int
	for step := range len(harnesses) {
		_, line := findLineContaining(m.View(), "Assistant (←/→):")
		if line == "" {
			t.Fatalf("step %d: target bar missing:\n%s", step, m.View())
		}
		if step == 0 {
			baselineWidth = lipgloss.Width(line)
			for _, h := range harnesses {
				pos := strings.Index(line, h)
				if pos < 0 {
					t.Fatalf("missing harness %q in target bar %q", h, line)
				}
				baselinePositions = append(baselinePositions, pos)
			}
			// Star marks default assistant.
			if !strings.Contains(line, "[claude*]") {
				t.Fatalf("expected [claude*] on default assistant, got %q", line)
			}
		} else {
			if got := lipgloss.Width(line); got != baselineWidth {
				t.Fatalf("step %d (%s): target bar width shifted %d -> %d (%q)", step, m.TargetHarness(), baselineWidth, got, line)
			}
			for i, h := range harnesses {
				pos := strings.Index(line, h)
				if pos != baselinePositions[i] {
					t.Fatalf("step %d (%s): slot %q shifted horizontally X=%d -> %d (%q)", step, m.TargetHarness(), h, baselinePositions[i], pos, line)
				}
			}
		}
		m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	}
}

func TestConvSearch_ToggleZeroHorizontalShiftAndAutoWiden(t *testing.T) {
	m := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:        "work",
		CurrentCWD:         "/work/empty",
		AvailableHarnesses: []string{"claude", "opencode", "pi"},
		DefaultHarness:     "claude",
		Width:              100,
		Height:             30,
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{Sessions: sampleSessions(), ScannedProviders: 2}
		},
	})
	m = pumpCmd(m, m.EnsureLoaded())

	// Auto-widen Folder to [All] when /work/empty has 0 conversations.
	if m.folderScope != folderAll || len(m.allSessions) != 2 || len(m.rows) != 2 {
		t.Fatalf("expected Folder auto-widened to [All] with 2 sessions, got scope=%v rows=%d", m.folderScope, len(m.rows))
	}

	// Capture X-position of "From (a):" and line width across f toggle and All<->harness bracket-swap.
	_, line0 := findLineContaining(m.View(), "Folder (f):")
	baseW := lipgloss.Width(line0)
	baseFilterX := strings.Index(line0, "From (a):")
	if baseFilterX < 0 {
		t.Fatalf("missing From (a): toggle in %q", line0)
	}
	if strings.Contains(line0, "   ·") {
		t.Fatalf("unexpected excess padding gap in From (a): toggle: %q", line0)
	}

	// Toggle f: width and From (a): X must stay identical.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
	_, lineAfterF := findLineContaining(m.View(), "Folder (f):")
	if gotW := lipgloss.Width(lineAfterF); gotW != baseW {
		t.Fatalf("f toggle: width shifted %d -> %d (%q)", baseW, gotW, lineAfterF)
	}
	if gotX := strings.Index(lineAfterF, "From (a):"); gotX != baseFilterX {
		t.Fatalf("f toggle: From (a): X shifted %d -> %d (%q)", baseFilterX, gotX, lineAfterF)
	}

	// Toggle a from All -> claude (same displayH): zero-shift bracket-swap!
	m, _ = m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	_, lineAfterA := findLineContaining(m.View(), "Folder (f):")
	if gotW := lipgloss.Width(lineAfterA); gotW != baseW {
		t.Fatalf("a bracket-swap: width shifted %d -> %d (%q)", baseW, gotW, lineAfterA)
	}
	if gotX := strings.Index(lineAfterA, "From (a):"); gotX != baseFilterX {
		t.Fatalf("a bracket-swap: From (a): X shifted %d -> %d (%q)", baseFilterX, gotX, lineAfterA)
	}

	// Cycle remaining harnesses to verify no excess padding gap on short names like "pi".
	for range 3 {
		m, _ = m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
		_, line := findLineContaining(m.View(), "Folder (f):")
		if strings.Contains(line, "   ·") {
			t.Fatalf("unexpected excess padding gap in From (a): toggle: %q", line)
		}
	}
}

func TestConvSearch_NonBlockingListDuringInFlightAskAndEscRestore(t *testing.T) {
	started := make(chan string, 1)
	cancelledCh := make(chan struct{})
	m := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:        "work",
		CurrentCWD:         "/work/billing",
		ShowNewRow:         true,
		InitialCursor:      0,
		AvailableHarnesses: []string{"claude", "codex"},
		DefaultHarness:     "claude",
		Standalone:         true,
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{Sessions: sampleSessions(), ScannedProviders: 2}
		},
		AskFunc: func(ctx context.Context, targetHarness, _ string, _ []conversation.Session, _ bool) (agentquery.AskResult, error) {
			started <- targetHarness
			<-ctx.Done()
			close(cancelledCh)
			return agentquery.AskResult{}, ctx.Err()
		},
	})
	m = pumpCmd(m, m.EnsureLoaded())

	// Submit '?' query -> immediately returns focus to list while inFlight.
	m, _ = m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	m.askInput.SetValue("retry webhook loop")
	m, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.InFlight() || m.IsCapturingInput() {
		t.Fatalf("expected InFlight=true and IsCapturingInput=false (live list), got inFlight=%v cap=%v", m.InFlight(), m.IsCapturingInput())
	}

	// Start the ask cmd in background.
	go func() {
		if batch, ok := cmd().(tea.BatchMsg); ok {
			for _, c := range batch {
				if c != nil {
					_ = c()
				}
			}
		}
	}()
	select {
	case got := <-started:
		if got != "claude" {
			t.Fatalf("expected AskFunc targetHarness=claude, got %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for AskFunc start")
	}

	// Navigate list while '?' is still in flight!
	m, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	if m.cursor != 1 {
		t.Fatalf("expected cursor to move to 1 while '?' streams, got %d", m.cursor)
	}

	// Esc cancels '?' AND restores query text into askInput!
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.InFlight() {
		t.Fatal("expected InFlight=false after Esc")
	}
	if m.askInput.Value() != "retry webhook loop" {
		t.Fatalf("expected Esc to restore query text into askInput, got %q", m.askInput.Value())
	}
	select {
	case <-cancelledCh:
	case <-time.After(time.Second):
		t.Fatal("expected Esc to cancel in-flight AskFunc context")
	}

	// Re-submit and press Enter directly on a row while in-flight to verify launch isn't blocked.
	m, _ = m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	m, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.InFlight() {
		t.Fatal("expected second search inFlight")
	}
	// Move to Row 1 (same-dir claude session) and press Enter -> launches immediately!
	m.setCursor(1)
	m, launchCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.InFlight() {
		t.Fatal("expected Enter launch to cancel in-flight search")
	}
	if launchCmd == nil {
		t.Fatal("expected Enter launch cmd while '?' was in flight")
	}
	sm, ok := launchCmd().(SelectMsg)
	if !ok || sm.Action.Kind != LaunchResume || sm.Action.SessionID != "sess-claude-1" {
		t.Fatalf("unexpected SelectMsg launched while '?' streaming: %+v", sm)
	}
	_ = cmd
}

func TestConvSearch_FailClosedValidateWorkspace(t *testing.T) {
	// Simulate TOCTOU defense-in-depth: workspace is allowed during initial load,
	// then ValidateWorkspace rejects when the user presses Enter.
	var reject bool
	m := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:        "work",
		CurrentCWD:         "/work/billing",
		AvailableHarnesses: []string{"claude"},
		DefaultHarness:     "claude",
		Standalone:         true,
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{Sessions: sampleSessions(), ScannedProviders: 2}
		},
		ValidateWorkspace: func(ws string) (string, error) {
			if reject {
				return "", errors.New("folder belongs to profile 'personal', not 'work'")
			}
			return ws, nil
		},
	})
	m = pumpCmd(m, m.EnsureLoaded())
	reject = true

	m, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd != nil {
		t.Fatal("expected NO SelectMsg emitted when ValidateWorkspace fails")
	}
	if m.mode != modeList {
		t.Fatalf("expected TUI to stay open in modeList, got %v", m.mode)
	}
	if !strings.Contains(m.errMsg, "personal") {
		t.Fatalf("expected inline error banner, got %q", m.errMsg)
	}
	if !strings.Contains(tui.StripANSI(m.View()), "personal") {
		t.Fatalf("expected error banner rendered in View():\n%s", m.View())
	}
}

func TestConvSearch_FiltersDisallowedWorkspacesOnLoad(t *testing.T) {
	m := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:        "default",
		CurrentCWD:         "/work/billing",
		AvailableHarnesses: []string{"claude"},
		DefaultHarness:     "claude",
		Standalone:         true,
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{
				Sessions: []conversation.Session{
					{Harness: "claude", SessionID: "allowed-1", Workspace: "/work/billing", Title: "Allowed chat"},
					{Harness: "claude", SessionID: "blocked-1", Workspace: "/Users/test/nixos-config", Title: "Blocked guard chat"},
				},
				ScannedProviders: 1,
			}
		},
		ValidateWorkspace: func(ws string) (string, error) {
			if strings.Contains(ws, "nixos-config") {
				return "", errors.New("protected by the immutable 'aide-control' guard")
			}
			return ws, nil
		},
	})
	m = pumpCmd(m, m.EnsureLoaded())
	if len(m.allSessions) != 2 {
		t.Fatalf("expected pre-filtered LoadSessions results retained, got %+v", m.allSessions)
	}
	// Toggle Folder (f) to [All] so blocked-1 is visible, then Enter must reject it.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.mode == modeConfirm || !strings.Contains(m.errMsg, "aide-control") {
		t.Fatalf("expected blocked workspace rejected on Enter, got mode=%v err=%q", m.mode, m.errMsg)
	}
}

func TestConvSearch_HappyPathSingleEnterAllowEscLaunchAndSettings(t *testing.T) {
	m := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:        "work",
		CurrentCWD:         "/work/billing",
		ShowNewRow:         true,
		InitialCursor:      0,
		AvailableHarnesses: []string{"claude", "codex"},
		DefaultHarness:     "claude",
		Standalone:         true,
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{Sessions: sampleSessions(), ScannedProviders: 2}
		},
	})
	m = pumpCmd(m, m.EnsureLoaded())

	// Row 1 (same-dir, same-assistant, no live peer, standalone) launches on single Enter!
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("expected immediate SelectMsg on single Enter for happy path")
	}
	sm, ok := cmd().(SelectMsg)
	if !ok || sm.Action.Kind != LaunchResume || !sm.SameDir || sm.Entry.SessionID != "sess-claude-1" {
		t.Fatalf("unexpected happy-path SelectMsg: %+v (ok=%v)", sm, ok)
	}

	// Esc at the root list ALWAYS exits cleanly (CloseMsg, never LaunchNew) — even directly from Row 1!
	_, escFromRow1 := m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if escFromRow1 == nil {
		t.Fatal("expected single Esc on Row 1 at root list to emit CloseMsg directly")
	}
	if _, ok := escFromRow1().(CloseMsg); !ok {
		t.Fatalf("expected CloseMsg on Esc from Row 1, got %T", escFromRow1())
	}
	m.setCursor(0)
	_, escFromRow0 := m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if escFromRow0 == nil {
		t.Fatal("expected Esc on Row 0 at root list to emit CloseMsg")
	}
	if _, ok := escFromRow0().(CloseMsg); !ok {
		t.Fatalf("expected CloseMsg on Esc from Row 0, got %T", escFromRow0())
	}

	plainFooter := tui.StripANSI(zone.Scan(m.View()))
	if !strings.Contains(plainFooter, "enter:new") || !strings.Contains(plainFooter, "esc:quit") {
		t.Fatalf("expected 'enter:new' and 'esc:quit' in Row 0 footer:\n%s", plainFooter)
	}
	if strings.Contains(plainFooter, "enter/esc:new") || strings.Contains(plainFooter, "ctrl+c:quit") {
		t.Fatalf("footer must omit 'enter/esc:new' and redundant 'ctrl+c:quit':\n%s", plainFooter)
	}

	// Shift+O emits LaunchSettings.
	_, setCmd := m.Update(tea.KeyPressMsg{Code: 'O', Text: "O", Mod: tea.ModShift})
	if setCmd == nil {
		t.Fatal("expected Shift+O to emit LaunchSettings")
	}
	smSet, ok := setCmd().(SelectMsg)
	if !ok || smSet.Action.Kind != LaunchSettings {
		t.Fatalf("expected LaunchSettings, got %+v (ok=%v)", smSet.Action, ok)
	}
}

func TestConvSearch_FilterOmniboxLiveNavAndMouseClick(t *testing.T) {
	m := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:        "work",
		CurrentCWD:         "/work/billing",
		ShowNewRow:         true,
		AvailableHarnesses: []string{"claude", "codex"},
		DefaultHarness:     "claude",
		Width:              100,
		Height:             30,
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{Sessions: sampleSessions(), ScannedProviders: 2}
		},
	})
	m = pumpCmd(m, m.EnsureLoaded())

	// Focus '/' filter and navigate live with Ctrl+N / Up without leaving modeFilter.
	m, _ = m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	m, _ = m.Update(tea.KeyPressMsg{Code: 'n', Mod: tea.ModCtrl})
	if m.mode != modeFilter || m.cursor != 1 {
		t.Fatalf("expected Ctrl+N in modeFilter to move cursor live to 1, got mode=%v cursor=%d", m.mode, m.cursor)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl})
	if m.mode != modeFilter || m.cursor != 0 {
		t.Fatalf("expected Ctrl+P in modeFilter to move cursor live to 0, got mode=%v cursor=%d", m.mode, m.cursor)
	}

	// Exit filter and verify mouse click on target assistant zone switches target.
	m.HandleEsc()
	_, z := scanAndWaitZone(t, m.View(), targetZoneID(1))
	m, _ = m.Update(tea.MouseClickMsg{Button: tea.MouseLeft, X: z.StartX, Y: z.StartY})
	if m.TargetHarness() != "codex" {
		t.Fatalf("expected mouse click on slot 1 to select codex, got %q", m.TargetHarness())
	}
}

func TestConvSearch_FourWidthVisualInvariantsAndNoColor(t *testing.T) {
	tiers := [][2]int{
		{40, 12},
		{80, 24},
		{100, 30},
		{120, 34},
		{180, 45},
	}
	jargon := []string{"LLM", "MCP", "transcripts", "posture", "SOPS", "handoff.Build"}
	for _, noColor := range []bool{false, true} {
		for _, sz := range tiers {
			nc := noColor
			m := New(Config{
				Theme:              tui.NewTheme(tui.ThemeOptions{NoColor: &nc}),
				ProfileName:        "work",
				CurrentCWD:         "/work/billing",
				HomeDir:            "/home/alice",
				Standalone:         true,
				ShowNewRow:         true,
				AvailableHarnesses: []string{"claude", "codex"},
				DefaultHarness:     "claude",
				LaunchPreview: func(target string) *status.Snapshot {
					return sampleSnapshot(target, []status.PostureAlert{
						{Severity: "warning", Message: "Sandbox guard hint"},
					})
				},
				Width:  sz[0],
				Height: sz[1],
				LoadSessions: func(_ context.Context) conversation.ListResult {
					return conversation.ListResult{
						Sessions:         sampleSessions(),
						ScannedProviders: 2,
						SkippedProviders: map[string]string{"agy": "default profile only"},
					}
				},
			})
			m = pumpCmd(m, m.EnsureLoaded())
			raw := m.View()
			view := zone.Scan(raw)
			plain := tui.StripANSI(view)
			if noColor && sgrColorRE.MatchString(view) {
				t.Errorf("NO_COLOR=1 view at %dx%d emitted SGR color: %q", sz[0], sz[1], view)
			}
			if bg := sgrSolidBGRE.FindString(view); bg != "" {
				t.Errorf("view at %dx%d (noColor=%v) emitted solid ANSI background %q", sz[0], sz[1], noColor, bg)
			}
			if strings.Contains(plain, "│ ╭─") {
				t.Errorf("view at %dx%d has nested rounded border:\n%s", sz[0], sz[1], plain)
			}
			if strings.Contains(plain, " │ ") {
				t.Errorf("view at %dx%d unexpectedly rendered permanent split-pane divider:\n%s", sz[0], sz[1], plain)
			}
			for _, term := range jargon {
				if strings.Contains(plain, term) {
					t.Errorf("view at %dx%d leaked jargon %q:\n%s", sz[0], sz[1], term, plain)
				}
			}
			if strings.Contains(plain, "...") {
				t.Errorf("view at %dx%d emitted three-dot '...' instead of single '…':\n%s", sz[0], sz[1], plain)
			}
			lines := strings.Split(view, "\n")
			if len(lines) > sz[1] {
				t.Errorf("view at %dx%d (noColor=%v) overflows height: %d > %d", sz[0], sz[1], noColor, len(lines), sz[1])
			}
			for idx, line := range lines {
				if w := lipgloss.Width(line); w > sz[0] {
					t.Errorf("line %d at %dx%d (noColor=%v) overflows width: %d > %d (%q)", idx, sz[0], sz[1], noColor, w, sz[0], line)
				}
			}
			// Pinned Row 0 sits above the "─ Recent conversations ─" divider, followed by Option 1B cards.
			row0Idx, row0Line := findLineContaining(view, "+ Start new conversation")
			divIdx, _ := findLineContaining(view, "─ Recent")
			cardIdx, _ := findLineContaining(view, "[claude]")
			if row0Idx < 0 || divIdx <= row0Idx {
				t.Errorf("view at %dx%d expected pinned Row 0 above Recent divider (row0=%d div=%d):\n%s", sz[0], sz[1], row0Idx, divIdx, plain)
			}
			if cardIdx >= 0 && cardIdx <= divIdx {
				t.Errorf("view at %dx%d expected [claude] card below Recent divider (div=%d card=%d):\n%s", sz[0], sz[1], divIdx, cardIdx, plain)
			}
			if !strings.Contains(row0Line, "[Enter ↵]") {
				t.Errorf("view at %dx%d expected [Enter ↵] on active Row 0, got %q", sz[0], sz[1], row0Line)
			}

			// Verify zero j/k vertical jump across Row 0 <-> Card 1 and [Enter ↵] hidden on inactive Row 0.
			mDown, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
			viewDown := zone.Scan(mDown.View())
			row0After, row0LineAfter := findLineContaining(viewDown, "+ Start new conversation")
			divAfter, _ := findLineContaining(viewDown, "─ Recent")
			cardAfter, _ := findLineContaining(viewDown, "[claude]")
			if row0After != row0Idx || divAfter != divIdx || cardAfter != cardIdx {
				t.Errorf("view at %dx%d (noColor=%v) vertically jumped on ↓: row0 %d->%d div %d->%d card %d->%d",
					sz[0], sz[1], noColor, row0Idx, row0After, divIdx, divAfter, cardIdx, cardAfter)
			}
			if strings.Contains(row0LineAfter, "[Enter ↵]") {
				t.Errorf("view at %dx%d expected [Enter ↵] omitted on inactive Row 0, got %q", sz[0], sz[1], row0LineAfter)
			}
		}
	}
}

func TestConvSearch_EmbeddedSuppressesStandaloneHeaderAndTogglesStatusDrawer(t *testing.T) {
	m := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:        "work",
		CurrentCWD:         "/work/billing",
		Standalone:         true,
		Embedded:           true,
		ShowNewRow:         true,
		AvailableHarnesses: []string{"claude", "pi"},
		DefaultHarness:     "claude",
		LaunchPreview: func(target string) *status.Snapshot {
			return sampleSnapshot(target, []status.PostureAlert{
				{Severity: "warning", Message: "auto-approve is enabled"},
			})
		},
		Width:  180,
		Height: 45,
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{Sessions: sampleSessions(), ScannedProviders: 2}
		},
	})
	m = pumpCmd(m, m.EnsureLoaded())

	plain := tui.StripANSI(zone.Scan(m.View()))
	if strings.Contains(plain, "[Shift+O: Settings]") {
		t.Fatalf("Embedded=true must suppress standalone header/settings badge:\n%s", plain)
	}
	if strings.Contains(plain, "enter:new") || strings.Contains(plain, "esc:close") || strings.Contains(plain, "esc:quit") {
		t.Fatalf("Embedded=true must omit convsearch bottom footer to avoid double stacked footers in modal:\n%s", plain)
	}
	if !strings.Contains(plain, "⚠ 1 alert (i:status)") {
		t.Fatalf("expected concise status pill with '(i:status)' on Assistant bar:\n%s", plain)
	}
	// Even at 180x45, CompactPostureLines are hidden by default (no permanent right split pane).
	if strings.Contains(plain, "Session Status Preview") || strings.Contains(plain, "Matched") {
		t.Fatalf("status drawer must be hidden by default until i is pressed:\n%s", plain)
	}

	// Press 'i' -> opens full-width Status drawer.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'i', Text: "i"})
	if !m.showStatus {
		t.Fatal("expected showStatus=true after pressing 'i'")
	}
	statusPlain := tui.StripANSI(zone.Scan(m.View()))
	for _, want := range []string{
		"▎ Session Status Preview (press i or Esc to return)",
		"Assistant claude",
		"Matched",
		"Sandbox",
		"auto-approve is enabled",
	} {
		if !strings.Contains(statusPlain, want) {
			t.Fatalf("Status drawer missing %q:\n%s", want, statusPlain)
		}
	}

	// Pressing 'l' / Right arrow inside Status drawer switches target assistant live and updates preview!
	m, _ = m.Update(tea.KeyPressMsg{Code: 'l', Text: "l"})
	if !m.showStatus || m.TargetHarness() != "pi" {
		t.Fatalf("expected 'l' to switch target to pi while keeping showStatus=true, got show=%v target=%q", m.showStatus, m.TargetHarness())
	}
	statusPiPlain := tui.StripANSI(zone.Scan(m.View()))
	if !strings.Contains(statusPiPlain, "Assistant pi") {
		t.Fatalf("expected Status drawer updated live for pi:\n%s", statusPiPlain)
	}

	// Pressing Esc closes Status drawer back to feed WITHOUT launching Row 0 or quitting!
	m, escCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if escCmd != nil || m.showStatus {
		t.Fatalf("expected Esc to close Status drawer without emitting LaunchNew/CloseMsg, show=%v cmd=%v", m.showStatus, escCmd != nil)
	}
	if !strings.Contains(tui.StripANSI(zone.Scan(m.View())), "[claude]") {
		t.Fatalf("expected return to conversation card feed after Esc closes Status drawer")
	}

	// Clicking zone "cs-status" toggles Status drawer open; Enter closes Status back to feed (never blindly launching!).
	_, zStatus := scanAndWaitZone(t, m.View(), "cs-status")
	m, _ = m.Update(tea.MouseClickMsg{Button: tea.MouseLeft, X: zStatus.StartX + 1, Y: zStatus.StartY})
	if !m.showStatus {
		t.Fatal("expected clicking cs-status zone to open Status drawer")
	}
	m, closeStatusCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if closeStatusCmd != nil || m.showStatus {
		t.Fatalf("expected Enter while Status drawer is open to close Status without launching, show=%v cmd=%v", m.showStatus, closeStatusCmd != nil)
	}
	_, launchCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if launchCmd == nil {
		t.Fatal("expected Enter after closing Status drawer to launch Row 0")
	}
	sm, ok := launchCmd().(SelectMsg)
	if !ok || sm.Action.Kind != LaunchNew || sm.Action.TargetHarness != "pi" {
		t.Fatalf("unexpected LaunchNew after Status drawer closed: %+v (ok=%v)", sm.Action, ok)
	}

	// Verify Status drawer scrolls cleanly when taller than availLines on a short viewport.
	manyAlerts := make([]status.PostureAlert, 0, 10)
	for i := 1; i <= 10; i++ {
		manyAlerts = append(manyAlerts, status.PostureAlert{
			Severity: "warning",
			Message:  "Alert notice item number " + string(rune('A'+i-1)),
		})
	}
	mShort := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:        "work",
		CurrentCWD:         "/work/billing",
		Embedded:           true,
		ShowNewRow:         true,
		AvailableHarnesses: []string{"claude"},
		DefaultHarness:     "claude",
		LaunchPreview: func(target string) *status.Snapshot {
			return sampleSnapshot(target, manyAlerts)
		},
		Width:  72,
		Height: 12,
	})
	mShort, _ = mShort.Update(tea.KeyPressMsg{Code: 'i', Text: "i"})
	topStatus := tui.StripANSI(zone.Scan(mShort.View()))
	if !strings.Contains(topStatus, "┃") || !strings.Contains(topStatus, "┊") {
		t.Fatalf("expected thumb '┃' and dotted track '┊' scrollbar in overflowing Status drawer:\n%s", topStatus)
	}
	mShort, _ = mShort.Update(tea.KeyPressMsg{Code: 'G', Text: "G"})
	if mShort.statusScrollY <= 0 {
		t.Fatalf("expected 'G' in overflowing Status drawer to advance statusScrollY, got %d", mShort.statusScrollY)
	}
	botStatus := tui.StripANSI(zone.Scan(mShort.View()))
	if !strings.Contains(botStatus, "Alert notice item number J") {
		t.Fatalf("expected bottom alert visible after scrolling Status drawer:\n%s", botStatus)
	}
}

func TestConvSearch_AsyncCancellableLocalLoadDoesNotBlockUI(t *testing.T) {
	var loadCalled atomic.Bool
	var ctxCancelled atomic.Bool
	started := make(chan struct{})

	m := New(Config{
		Theme:       tui.NewTheme(tui.ThemeOptions{}),
		ProfileName: "work",
		CurrentCWD:  "/work/billing",
		Standalone:  true,
		LoadSessions: func(ctx context.Context) conversation.ListResult {
			loadCalled.Store(true)
			close(started)
			if ctx.Done() == nil {
				return conversation.ListResult{Sessions: sampleSessions(), ScannedProviders: 1}
			}
			<-ctx.Done()
			ctxCancelled.Store(true)
			return conversation.ListResult{Sessions: sampleSessions(), ScannedProviders: 1}
		},
	})

	cmd := m.EnsureLoaded()
	if loadCalled.Load() {
		t.Fatal("EnsureLoaded ran LoadLocal synchronously on the UI thread instead of returning an async tea.Cmd")
	}
	if cmd == nil {
		t.Fatal("expected EnsureLoaded to return non-nil async tea.Cmd")
	}
	if !strings.Contains(m.View(), "Loading recent chats…") {
		t.Fatalf("expected 'Loading recent chats…' provenance while scan is pending:\n%s", m.View())
	}
	if strings.Contains(m.View(), "0 assistants (0 convs)") {
		t.Fatalf("must never show '0 assistants (0 convs)' while loading:\n%s", m.View())
	}

	msgCh := make(chan tea.Msg, 1)
	go func() {
		msgCh <- cmd()
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for async LoadLocal cmd to start")
	}

	// Pressing Esc to close while local scan is running cancels the scan context and drops stale results.
	m, closeCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if closeCmd == nil {
		t.Fatal("expected CloseMsg cmd on Esc")
	}
	var staleMsg tea.Msg
	select {
	case staleMsg = <-msgCh:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for cancelled LoadLocal cmd to unblock")
	}
	if !ctxCancelled.Load() {
		t.Fatal("expected Esc/Cancel to cancel LoadLocal context")
	}
	m, _ = m.Update(staleMsg)
	if len(m.allSessions) != 0 {
		t.Fatalf("stale localLoadedMsg after Cancel populated %d sessions, want 0", len(m.allSessions))
	}
}

func TestConvSearch_AskSubmittedWhileLocalPendingWaitsForSessions(t *testing.T) {
	var seenCount int
	m := New(Config{
		Theme:       tui.NewTheme(tui.ThemeOptions{}),
		ProfileName: "work",
		CurrentCWD:  "/work/billing",
		Harness:     "claude",
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{Sessions: sampleSessions(), ScannedProviders: 2}
		},
		AskFunc: func(_ context.Context, _, _ string, entries []conversation.Session, _ bool) (agentquery.AskResult, error) {
			seenCount = len(entries)
			return agentquery.AskResult{}, nil
		},
	})
	localCmd := m.EnsureLoaded()
	if !m.localPending || localCmd == nil {
		t.Fatal("expected pending local scan")
	}

	// User opens '?' and presses Enter BEFORE localCmd finishes.
	m, _ = m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	m.askInput.SetValue("oauth")
	m, earlyAskCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.InFlight() {
		t.Fatal("expected InFlight=true while waiting for local scan")
	}
	if seenCount != 0 {
		t.Fatalf("AskFunc ran prematurely before localLoadedMsg with %d entries", seenCount)
	}
	_ = earlyAskCmd

	// Now localCmd finishes -> queued Ask must automatically run against the loaded sessions!
	var askCmd tea.Cmd
	m, askCmd = m.Update(localCmd())
	m = pumpCmd(m, askCmd)
	if seenCount != 2 {
		t.Fatalf("AskFunc saw %d sessions, want 2 loaded sessions", seenCount)
	}
}

func TestConvSearch_CancelPendingLocalLoadAllowsReloadOnReturn(t *testing.T) {
	calls := 0
	m := New(Config{
		Theme:       tui.NewTheme(tui.ThemeOptions{}),
		ProfileName: "work",
		CurrentCWD:  "/work/billing",
		Harness:     "claude",
		LoadSessions: func(ctx context.Context) conversation.ListResult {
			calls++
			if calls == 1 {
				// Simulate slow scan cancelled when user switches to Settings.
				<-ctx.Done()
				return conversation.ListResult{}
			}
			return conversation.ListResult{Sessions: sampleSessions(), ScannedProviders: 2}
		},
	})
	firstCmd := m.EnsureLoaded()
	if !m.Loaded() || !m.localPending || firstCmd == nil {
		t.Fatalf("expected pending initial scan, got loaded=%v pending=%v cmd=%v", m.Loaded(), m.localPending, firstCmd != nil)
	}

	// User navigates to Settings before first scan completes.
	m.Cancel()
	if m.Loaded() {
		t.Fatal("Cancel while localPending must reset loaded=false so returning to History reloads")
	}
	// Late cancelled result is ignored.
	m, _ = m.Update(firstCmd())
	if len(m.allSessions) != 0 {
		t.Fatalf("expected cancelled scan result ignored, got %d sessions", len(m.allSessions))
	}

	// User returns to History -> EnsureLoaded restarts the scan and populates sessions.
	retryCmd := m.EnsureLoaded()
	if retryCmd == nil {
		t.Fatal("expected EnsureLoaded on return to schedule a new local scan")
	}
	m, _ = m.Update(retryCmd())
	if calls != 2 || len(m.allSessions) != 2 {
		t.Fatalf("expected reload on return: calls=%d sessions=%d (want 2, 2)", calls, len(m.allSessions))
	}
}

func TestConvSearch_AskFuncAirGapConsentAndResultPassthrough(t *testing.T) {
	var seenConsent []bool
	m := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:        "work",
		CurrentCWD:         "/work/billing",
		Harness:            "claude",
		AvailableHarnesses: []string{"claude"},
		DefaultHarness:     "claude",
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{Sessions: sampleSessions(), ScannedProviders: 2}
		},
		AskFunc: func(_ context.Context, _, _ string, _ []conversation.Session, airGapConsented bool) (agentquery.AskResult, error) {
			seenConsent = append(seenConsent, airGapConsented)
			if !airGapConsented {
				return agentquery.AskResult{
					NeedsAirGapConsent: true,
					AirGapTarget:       "api.anthropic.com",
					Diag:               &agentquery.HelperDiag{Harness: "claude", ExitCode: 0},
				}, nil
			}
			return agentquery.AskResult{
				Matches: []agentquery.ConversationMatch{{Harness: "claude", SessionID: "sess-claude-1", Reason: "matched"}},
				Diag:    &agentquery.HelperDiag{Harness: "claude", ExitCode: 0},
			}, nil
		},
	})
	m = pumpCmd(m, m.EnsureLoaded())

	m, _ = m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	m.askInput.SetValue("billing")
	m, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = pumpAskCmd(m, cmd)
	if m.mode != modeAirGapConfirm || m.airGapTarget != "api.anthropic.com" {
		t.Fatalf("expected modeAirGapConfirm for api.anthropic.com, got mode=%v target=%q", m.mode, m.airGapTarget)
	}
	if m.lastDiag == nil || m.lastDiag.Harness != "claude" {
		t.Fatalf("expected Diagnostics preserved from AskFunc, got %+v", m.lastDiag)
	}

	// Confirm air-gap override with 'y' -> retries AskFunc with airGapConsented=true.
	m, cmd = m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	m = pumpAskCmd(m, cmd)
	if len(seenConsent) != 2 || seenConsent[0] || !seenConsent[1] {
		t.Fatalf("seenConsent = %v, want [false true]", seenConsent)
	}
	if m.mode != modeList || len(m.rankedMatches) != 1 {
		t.Fatalf("expected modeList with 1 match after consent, got mode=%v matches=%d", m.mode, len(m.rankedMatches))
	}
}

func TestConvSearch_MouseGatedDuringConfirmModes(t *testing.T) {
	m := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:        "work",
		CurrentCWD:         "/work/billing",
		Harness:            "claude",
		AvailableHarnesses: []string{"claude", "codex"},
		DefaultHarness:     "claude",
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{Sessions: sampleSessions(), ScannedProviders: 2}
		},
	})
	m = pumpCmd(m, m.EnsureLoaded())
	m.folderScope = folderAll
	m.rebuildList()
	if len(m.rows) < 2 {
		t.Fatalf("expected at least 2 rows, got %d", len(m.rows))
	}

	for _, mode := range []viewMode{modeConfirm, modeAirGapConfirm} {
		m.mode = mode
		m.cursor = 0
		m, _ = m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
		if m.cursor != 0 {
			t.Fatalf("mode %v: MouseWheelDown moved cursor to %d, want 0", mode, m.cursor)
		}
		m, clickCmd := m.Update(tea.MouseClickMsg{Button: tea.MouseLeft, X: 1, Y: 1})
		if clickCmd != nil || m.cursor != 0 {
			t.Fatalf("mode %v: MouseClickMsg acted (cmd=%v cursor=%d)", mode, clickCmd != nil, m.cursor)
		}
	}
}

func TestConvSearch_ClutterFreeChromeRowsAndCleaning(t *testing.T) {
	now := time.Now()
	// 1. countUniqueAlerts ignores skipped: notices.
	snap := sampleSnapshot("claude", []status.PostureAlert{
		{Severity: "warning", Message: "auto-approve is enabled"},
	})
	snap.PreLaunchNotices = []string{
		"skipped: /Users/dev/.aws (not found)",
		"skipped: /Users/dev/.kube (not found)",
		"worktree grant inherited",
	}
	count, hasErr := countUniqueAlerts(snap)
	if count != 2 || hasErr {
		t.Fatalf("countUniqueAlerts = (%d, %v), want (2, false)", count, hasErr)
	}

	// 2. cleanConversationText & displaySessionTitle.
	if got := cleanConversationText("<local-command-caveat>Caveat: ignore</local-command-caveat><command-name>/clear</command-name><command-message>clear</command-message>"); got != "/clear" {
		t.Fatalf("cleanConversationText command-name = %q, want %q", got, "/clear")
	}
	if got := cleanConversationText("<command-message>commit</command-message>"); got != "/commit" {
		t.Fatalf("cleanConversationText command-message = %q, want %q", got, "/commit")
	}
	if got := cleanConversationText(`<skill name="tdd" path="/x">Run tests</skill><system-reminder>secret</system-reminder>`); got != "/skill:tdd" {
		t.Fatalf("cleanConversationText skill = %q, want %q", got, "/skill:tdd")
	}
	if got := cleanConversationText(`<skill name="brainstorming">unclosed skill markdown dump`); got != "/skill:brainstorming" {
		t.Fatalf("cleanConversationText unclosed skill = %q, want %q", got, "/skill:brainstorming")
	}
	if got := cleanConversationText("<user_request>### Heading\nCheck <id> and <name> in [cli.md](https://example.com/a) with **bold**, `code`, and ```go\nfmt.Println(1)\n```</user_request>"); got != "Heading Check <id> and <name> in cli.md with bold, code, and fmt.Println(1)" {
		t.Fatalf("cleanConversationText targeted xml + markdown = %q", got)
	}
	if got := displaySessionTitle("12345678-1234-1234-1234-1234567890ab", "Added retries", "first", "12345678-1234-1234-1234-1234567890ab"); got != "Added retries" {
		t.Fatalf("displaySessionTitle uuid promote = %q, want %q", got, "Added retries")
	}
	if got := displaySessionTitle("12345678-1234-1234-1234-1234567890ab", "", "", "12345678-1234-1234-1234-1234567890ab"); got != "Untitled · 12345678" {
		t.Fatalf("displaySessionTitle uuid fallback = %q, want %q", got, "Untitled · 12345678")
	}
	if got := displaySessionTitle("refactor-auth-of-12345678-1234-1234-1234-1234567890ab", "", "", "id1"); got != "refactor-auth" {
		t.Fatalf("displaySessionTitle strip -of-uuid = %q, want %q", got, "refactor-auth")
	}

	// 3. folderThis omits "here" badge and repeated CWD; folderAll keeps both.
	m := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:        "work",
		CurrentCWD:         "/work/billing",
		HomeDir:            "/home/alice",
		Standalone:         true,
		ShowNewRow:         true,
		AvailableHarnesses: []string{"claude", "pi"},
		DefaultHarness:     "claude",
		LaunchPreview: func(_ string) *status.Snapshot {
			return snap
		},
		Width:  120,
		Height: 34,
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{
				Sessions: []conversation.Session{
					{
						Harness:          "pi",
						SessionID:        "12345678-1234-1234-1234-1234567890ab",
						Workspace:        "/work/billing",
						Title:            "12345678-1234-1234-1234-1234567890ab",
						FirstUserSnippet: "<command-name>/fix</command-name>",
						LastTurnSnippet:  "<system-reminder>noise</system-reminder>Cleaned snippet",
						UpdatedAt:        now.Add(-2 * time.Hour),
					},
					{
						Harness:          "claude",
						SessionID:        "sess-empty",
						Workspace:        "/work/billing",
						Title:            "Empty preview chat",
						FirstUserSnippet: "Initial prompt",
						LastTurnSnippet:  "Follow-up user question",
						LastTurnRole:     "user",
						UpdatedAt:        now.Add(-3 * time.Hour),
					},
				},
				ScannedProviders: 2,
			}
		},
	})
	// Inline loading row below pinned Row 0 + symmetric breathing room around Recent divider while localPending.
	loadCmd := m.EnsureLoaded()
	loadingPlain := tui.StripANSI(zone.Scan(m.View()))
	if !strings.Contains(loadingPlain, "Loading recent chats…") {
		t.Fatalf("expected inline/footer loading message:\n%s", loadingPlain)
	}
	if divIdx, _ := findLineContaining(m.View(), "─ Recent conversations"); divIdx >= 0 {
		lines := strings.Split(loadingPlain, "\n")
		if divIdx == 0 || strings.TrimSpace(lines[divIdx-1]) != "" {
			t.Fatalf("expected 1 blank breathing row ABOVE Recent divider at 120x34:\n%s", loadingPlain)
		}
		if divIdx+3 >= len(lines) || !strings.Contains(lines[divIdx+1], "Folder (f):") || strings.TrimSpace(lines[divIdx+2]) != "" || !strings.Contains(lines[divIdx+3], "Loading recent chats…") {
			t.Fatalf("expected attached filter strip and blank breathing row BELOW Recent divider followed by inline loading row:\n%s", loadingPlain)
		}
	}

	m = pumpCmd(m, loadCmd)
	plainThis := tui.StripANSI(zone.Scan(m.View()))
	// Combined top chrome: Assistant row carries Sandboxed posture summary + (i:status); omnibox + toggles share 1 row at w >= 88.
	_, targetLine := findLineContaining(m.View(), "Assistant (←/→):")
	if !strings.Contains(targetLine, "Sandboxed") || !strings.Contains(targetLine, "⚠ 2 alerts (i:status)") {
		t.Fatalf("expected right-aligned posture summary with '(i:status)' on Assistant row, got %q", targetLine)
	}
	_, omniLine := findLineContaining(m.View(), "/ filter")
	if !strings.Contains(omniLine, "Folder (f):") || !strings.Contains(omniLine, "From (a):") {
		t.Fatalf("expected omnibox and toggles combined on 1 row at w=120, got %q", omniLine)
	}
	// Pinned Row 0 shows "+ Start new conversation in claude · clean-slate session" + right-aligned "[Enter ↵]" on 1 crisp line.
	_, row0Line := findLineContaining(m.View(), "+ Start new conversation in claude")
	if !strings.Contains(row0Line, "· clean-slate session") || !strings.Contains(row0Line, "[Enter ↵]") || lipgloss.Width(row0Line) != 120 {
		t.Fatalf("expected Row 0 clean-slate suffix + flush-right '[Enter ↵]' at width 120, got w=%d (%q)", lipgloss.Width(row0Line), row0Line)
	}
	if strings.Contains(plainThis, "Fresh session in") {
		t.Fatalf("expected duplicate Row 0 CWD subtitle line removed:\n%s", plainThis)
	}
	_, divLine := findLineContaining(m.View(), "─ Recent conversations ")
	if divLine == "" || lipgloss.Width(divLine) != 120 || !strings.HasSuffix(divLine, " 2 chats") {
		t.Fatalf("expected full-width 120-col '─ Recent conversations ... 2 chats' divider with flush-right count, got w=%d (%q)", lipgloss.Width(divLine), divLine)
	}
	// Option 1B cards show [pi] and [claude] top labels, relative age "ago", You:, <harness>:, and Latest (you): when LastTurnRole=="user".
	for _, want := range []string{"[pi] · 2h ago", "You: /fix", "pi: Cleaned snippet", "[claude] · 3h ago", "You: Initial prompt", "Latest (you): Follow-up user question"} {
		if !strings.Contains(plainThis, want) {
			t.Fatalf("Option 1B feed missing %q:\n%s", want, plainThis)
		}
	}
	if strings.Contains(plainThis, "· billing") || strings.Contains(plainThis, "[billing]") || strings.Contains(plainThis, "here") {
		t.Fatalf("folderThis must omit redundant folder/here badge for exact current folder:\n%s", plainThis)
	}
	// Footer has hairline divider right above it, i:status, and simplified right-aligned provenance "2 chats" (no "2 assistants · ").
	footerLines := strings.Split(plainThis, "\n")
	footer := footerLines[len(footerLines)-1]
	aboveFooter := footerLines[len(footerLines)-2]
	if aboveFooter != strings.Repeat("─", 120) {
		t.Fatalf("expected full-width hairline divider above footer, got %q", aboveFooter)
	}
	if !strings.Contains(footer, "i:status") || !strings.HasSuffix(footer, "2 chats") || strings.Contains(footer, "assistants ·") {
		t.Fatalf("expected i:status and simplified '2 chats' provenance on footer, got %q", footer)
	}
	if strings.Contains(footer, "Shift+O:settings") {
		t.Fatalf("footer must omit duplicate Shift+O:settings when header shows [Shift+O: Settings], got %q", footer)
	}

	// Move down to row 1 (pi session): safe native-resume default selects pi ("Resume in pi [Enter ↵]"); ←/→ opts into explicit handoff!
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	plainRow1 := tui.StripANSI(zone.Scan(m.View()))
	_, card1Line := findLineContaining(m.View(), "▎ [pi] · 2h ago")
	if !strings.Contains(card1Line, "Resume in pi [Enter ↵]") {
		t.Fatalf("expected selected pi card to default to native 'Resume in pi [Enter ↵]', got %q", card1Line)
	}
	_, divRow1 := findLineContaining(m.View(), "─ Recent conversations ")
	if !strings.HasSuffix(divRow1, " 1/2") {
		t.Fatalf("expected divider position indicator '1/2' on row 1, got %q", divRow1)
	}
	row1Footer := strings.Split(plainRow1, "\n")[len(strings.Split(plainRow1, "\n"))-1]
	if !strings.Contains(row1Footer, "a:from") || !strings.Contains(row1Footer, "i:status") {
		t.Fatalf("expected a:from and i:status on row 1 footer, got %q", row1Footer)
	}

	// Pressing ← on pi card switches target to claude -> high-contrast "⇄ Hand off pi → claude [Enter ↵]"!
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
	_, card1Handoff := findLineContaining(m.View(), "▎ [pi] · 2h ago")
	if !strings.Contains(card1Handoff, "⇄ Hand off pi → claude [Enter ↵]") {
		t.Fatalf("expected explicit ←/→ handoff badge '⇄ Hand off pi → claude [Enter ↵]', got %q", card1Handoff)
	}

	// Move down to row 2 (claude session) -> resets cardOverrideIdx so row 2 defaults to native "Resume in claude [Enter ↵]" and divider updates to 2/2.
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	_, card2Line := findLineContaining(m.View(), "▎ [claude] · 3h ago")
	if !strings.Contains(card2Line, "Resume in claude [Enter ↵]") {
		t.Fatalf("expected selected claude card to show 'Resume in claude [Enter ↵]', got %q", card2Line)
	}
	_, divRow2 := findLineContaining(m.View(), "─ Recent conversations ")
	if !strings.HasSuffix(divRow2, " 2/2") {
		t.Fatalf("expected divider position indicator '2/2' on row 2, got %q", divRow2)
	}

	// Toggle to folderAll -> muted "· billing" folder label appears on cards (never bright-green [billing])!
	m, _ = m.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
	rawAll := zone.Scan(m.View())
	plainAll := tui.StripANSI(rawAll)
	if !strings.Contains(plainAll, "[pi] · billing · 2h ago") {
		t.Fatalf("folderAll should render muted '· billing' folder label on cards:\n%s", plainAll)
	}
	if strings.Contains(rawAll, m.theme.StatusOK.Render("· billing")) {
		t.Fatalf("folder label must be styled in Muted, never StatusOK")
	}
}

func TestConvSearch_WorktreeAwareSameWorkspaceAndCleanEllipsis(t *testing.T) {
	// 1. truncateCleanEllipsis uses single "…" with zero leading space and zero "...".
	if got := truncateCleanEllipsis("Fix Stripe webhook", 12); got != "Fix Stripe…" {
		t.Fatalf("truncateCleanEllipsis trimmed trailing space before ellipsis = %q, want %q", got, "Fix Stripe…")
	}
	if got := truncateCleanEllipsis("Short title", 20); got != "Short title" {
		t.Fatalf("truncateCleanEllipsis unchanged = %q, want %q", got, "Short title")
	}

	// 2. workspaceRepoRoot normalizes /.worktrees/<slug> (including nested subdirs) to parent repo,
	// and production sameWorkspaceCWD / sameDirCWD distinguish sibling worktrees from exact dir match.
	if got := workspaceRepoRoot("/Users/alice/source/aide/.worktrees/feat-resume/internal/tui"); got != "/Users/alice/source/aide" {
		t.Fatalf("workspaceRepoRoot = %q, want /Users/alice/source/aide", got)
	}
	wtCheck := New(Config{
		Theme:      tui.NewTheme(tui.ThemeOptions{}),
		CurrentCWD: "/Users/alice/source/aide/.worktrees/feat-a",
	})
	if !wtCheck.sameWorkspaceCWD("/Users/alice/source/aide") {
		t.Fatal("expected worktree and parent repo to match sameWorkspaceCWD")
	}
	if !wtCheck.sameWorkspaceCWD("/Users/alice/source/aide/.worktrees/feat-b") {
		t.Fatal("expected sibling worktrees to match sameWorkspaceCWD")
	}
	if wtCheck.sameDirCWD("/Users/alice/source/aide") {
		t.Fatal("sameDirCWD must stay false across worktree and parent repo so SelectMsg.SameDir triggers chdir")
	}

	// 3. Inside a worktree, [This folder] includes parent repo + sibling worktrees (without auto-widening to [All]),
	// while selecting a parent-repo session still sets SameDir=false for cross-directory chdir.
	now := time.Now()
	wtCur := "/Users/alice/source/aide/.worktrees/feat-resume"
	repoRoot := "/Users/alice/source/aide"
	wtSibling := "/Users/alice/source/aide/.worktrees/fix-sandbox"
	otherRepo := "/Users/alice/source/other-project"
	longTitle := "Refactor Launchpad conversation history view to use full-width tabular columns and clean single-character ellipsis truncation across terminals"

	m := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:        "default",
		CurrentCWD:         wtCur,
		HomeDir:            "/Users/alice",
		Standalone:         true,
		ShowNewRow:         true,
		AvailableHarnesses: []string{"claude", "codex"},
		DefaultHarness:     "claude",
		Width:              100,
		Height:             16,
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{
				Sessions: []conversation.Session{
					{Harness: "claude", SessionID: "s-parent", Workspace: repoRoot, Title: longTitle, FirstUserSnippet: "parent prompt", UpdatedAt: now.Add(-5 * time.Minute)},
					{Harness: "claude", SessionID: "s-wt-cur", Workspace: wtCur, Title: "Current worktree task", UpdatedAt: now.Add(-15 * time.Minute)},
					{Harness: "codex", SessionID: "s-wt-sib", Workspace: wtSibling, Title: "Sibling worktree fix", UpdatedAt: now.Add(-40 * time.Minute)},
					{Harness: "claude", SessionID: "s-other", Workspace: otherRepo, Title: "Unrelated repo chat", UpdatedAt: now.Add(-2 * time.Minute)},
				},
				ScannedProviders: 2,
			}
		},
	})
	m = pumpCmd(m, m.EnsureLoaded())

	if m.folderScope != folderThis {
		t.Fatalf("expected folderScope to remain folderThis inside worktree, got %v", m.folderScope)
	}
	// Expect Row 0 (+ New conversation) + 3 aide/worktree sessions (excluding s-other).
	if len(m.rows) != 4 {
		t.Fatalf("expected 4 rows (new + 3 repo/worktree sessions), got %d: %+v", len(m.rows), m.rows)
	}

	view := zone.Scan(m.View())
	plain := tui.StripANSI(view)
	if strings.Contains(plain, "Unrelated repo chat") {
		t.Fatalf("folderThis leaked unrelated repo session:\n%s", plain)
	}
	// Inside a worktree, parent-checkout session shows muted "· main", sibling worktree shows "· wt:fix-sandbox", and current worktree omits folder tag.
	if !strings.Contains(plain, "[claude] · main") {
		t.Fatalf("expected parent-checkout session to show '· main' folder label when in worktree:\n%s", plain)
	}
	if !strings.Contains(plain, "[codex] · wt:fix-sandbox") {
		t.Fatalf("expected sibling-worktree session to show '· wt:fix-sandbox' folder label:\n%s", plain)
	}
	if strings.Contains(plain, "feat-resume") {
		t.Fatalf("current worktree card must omit redundant folder badge in folderThis:\n%s", plain)
	}
	if strings.Contains(plain, "...") {
		t.Fatalf("expected zero three-dot '...':\n%s", plain)
	}

	// Verify folderAll shows "· aide", "· aide/feat-resume", "· aide/fix-sandbox", and "· other-project".
	mAll := m
	mAll, _ = mAll.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
	mAll.SetSize(100, 28)
	plainAllWT := tui.StripANSI(zone.Scan(mAll.View()))
	for _, wantTag := range []string{"[claude] · aide ", "[claude] · aide/feat-resume ", "[codex] · aide/fix-sandbox ", "[claude] · other-project "} {
		if !strings.Contains(plainAllWT, wantTag) {
			t.Fatalf("folderAll missing worktree-aware tag %q:\n%s", wantTag, plainAllWT)
		}
	}

	// Row 1 is s-parent (repoRoot != wtCur): standalone native resume shows destination folder and launches in 1 Enter with SameDir=false!
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	_, parentCardLine := findLineContaining(m.View(), "▎ [claude] · main")
	if !strings.Contains(parentCardLine, "Resume in claude · ~/source/aide [Enter ↵]") {
		t.Fatalf("expected cross-dir destination folder in selected card action hint, got %q", parentCardLine)
	}
	m, selParentCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.mode == modeConfirm || selParentCmd == nil {
		t.Fatalf("expected standalone native resume on parent-repo session to launch in 1 Enter, mode=%v cmd=%v", m.mode, selParentCmd != nil)
	}
	smParent, ok := selParentCmd().(SelectMsg)
	if !ok || smParent.SameDir || smParent.Action.SameDir || smParent.Action.Workspace != repoRoot {
		t.Fatalf("expected SameDir=false and Workspace=%q for parent-repo session, got %+v", repoRoot, smParent)
	}

	// Cross-assistant handoff on s-parent (→ selects codex) STILL opens modeConfirm!
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	m, hoPreCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if hoPreCmd != nil || m.mode != modeConfirm {
		t.Fatalf("expected cross-assistant handoff to open modeConfirm, mode=%v cmd=%v", m.mode, hoPreCmd != nil)
	}
	m.HandleEsc()

	// Row 2 is s-wt-cur (exactSameDir == true): pressing Enter launches immediately with SameDir=true!
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	_, selCurCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if selCurCmd == nil {
		t.Fatal("expected immediate SelectMsg on exact same worktree session")
	}
	smCur, ok := selCurCmd().(SelectMsg)
	if !ok || !smCur.SameDir || !smCur.Action.SameDir || smCur.Action.Workspace != wtCur {
		t.Fatalf("expected SameDir=true and Workspace=%q for current-worktree session, got %+v", wtCur, smCur)
	}
}

func TestConvSearch_Option1BMultiLineWrappingAndCardClickHitbox(t *testing.T) {
	now := time.Now()
	longUser := "We are seeing duplicate Stripe invoice.payment_succeeded webhook deliveries during database failovers when the worker transaction times out right before committing the idempotency ledger entry."
	longReply := "I traced the retry storm to BillingWebhookHandler.ProcessEvent: the idempotency key was only written inside the inner ledger transaction, and deadlocks rolled it back without recording in-flight state. I split reservation into an atomic upsert with lease expiry and added a race test."

	m := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:        "work",
		CurrentCWD:         "/work/billing",
		HomeDir:            "/home/alice",
		Standalone:         true,
		ShowNewRow:         true,
		AvailableHarnesses: []string{"claude", "codex"},
		DefaultHarness:     "claude",
		Width:              80,
		Height:             24,
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{
				Sessions: []conversation.Session{
					{
						Harness:          "claude",
						SessionID:        "sess-multi-1",
						Workspace:        "/work/billing",
						Title:            "Webhook retry storm",
						FirstUserSnippet: longUser,
						LastTurnSnippet:  longReply,
						UpdatedAt:        now.Add(-12 * time.Minute),
					},
				},
				ScannedProviders: 1,
			}
		},
	})
	m = pumpCmd(m, m.EnsureLoaded())

	view, zCard1 := scanAndWaitZone(t, m.View(), rowZoneID(1))
	plain := tui.StripANSI(view)
	lines := strings.Split(plain, "\n")

	youIdx := -1
	replyIdx := -1
	for i, l := range lines {
		if strings.Contains(l, "You: ") {
			youIdx = i
		}
		if strings.Contains(l, "claude: ") {
			replyIdx = i
		}
	}
	if youIdx < 0 || replyIdx < 0 {
		t.Fatalf("expected both 'You: ' and 'claude: ' lines in Option 1B card:\n%s", plain)
	}
	// Verify You: wrapped onto >1 line (2 lines before claude: starts).
	if replyIdx-youIdx < 2 {
		t.Fatalf("expected multi-line wrapped You: content (>1 line), youIdx=%d replyIdx=%d:\n%s", youIdx, replyIdx, plain)
	}
	// Verify claude: wrapped onto >1 line (at least 2 non-empty lines starting at replyIdx).
	if replyIdx+1 >= len(lines) || strings.TrimSpace(lines[replyIdx+1]) == "" {
		t.Fatalf("expected multi-line wrapped claude: reply (>1 line) after line %d:\n%s", replyIdx, plain)
	}

	// Clicking on a lower wrapped line of card 1 selects it (with zero vertical card shift!), and clicking again activates it!
	if zCard1.EndY <= zCard1.StartY {
		t.Fatalf("expected multi-line BubbleZone for card 1, got %+v", zCard1)
	}
	clickX, clickY := zCard1.StartX+40, zCard1.EndY
	m, click1Cmd := m.Update(tea.MouseClickMsg{Button: tea.MouseLeft, X: clickX, Y: clickY})
	if click1Cmd != nil || m.cursor != 1 {
		t.Fatalf("expected first click on lower line of card 1 to select cursor=1, got cursor=%d cmd=%v", m.cursor, click1Cmd != nil)
	}
	_, zCard1After := scanAndWaitZone(t, m.View(), rowZoneID(1))
	if zCard1After.StartY != zCard1.StartY || zCard1After.EndY != zCard1.EndY {
		t.Fatalf("card 1 shifted vertically on selection: before=%+v after=%+v", zCard1, zCard1After)
	}
	_, click2Cmd := m.Update(tea.MouseClickMsg{Button: tea.MouseLeft, X: clickX, Y: clickY})
	if click2Cmd == nil {
		t.Fatal("expected second click on selected card 1 to activate resume")
	}
	sm, ok := click2Cmd().(SelectMsg)
	if !ok || sm.Action.SessionID != "sess-multi-1" {
		t.Fatalf("unexpected SelectMsg from card click: %+v", sm)
	}
}

func TestConvSearch_LineAccurateScrollingScrollbarAndPositionIndicator(t *testing.T) {
	now := time.Now()
	sessions := make([]conversation.Session, 0, 14)
	for i := 1; i <= 14; i++ {
		sessions = append(sessions, conversation.Session{
			Harness:          "claude",
			SessionID:        "sess-scroll-" + string(rune('a'+i-1)),
			Workspace:        "/work/billing",
			FirstUserSnippet: "Investigate intermittent latency spike across worker pool shard and inspect connection pool metrics for item",
			LastTurnSnippet:  "Adjusted max idle connections and verified p99 latency dropped from 420ms to 18ms under load test.",
			UpdatedAt:        now.Add(-time.Duration(i) * time.Hour),
		})
	}

	m := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:        "work",
		CurrentCWD:         "/work/billing",
		HomeDir:            "/home/alice",
		Standalone:         true,
		ShowNewRow:         true,
		AvailableHarnesses: []string{"claude"},
		DefaultHarness:     "claude",
		Width:              80,
		Height:             22,
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{Sessions: sessions, ScannedProviders: 1}
		},
	})
	m = pumpCmd(m, m.EnsureLoaded())

	plainTop := tui.StripANSI(zone.Scan(m.View()))
	_, topDiv := findLineContaining(m.View(), "─ Recent conversations ")
	if !strings.HasSuffix(topDiv, " 14 chats") {
		t.Fatalf("expected flush-right '14 chats' count on Recent divider when cursor=0, got %q:\n%s", topDiv, plainTop)
	}
	if !strings.Contains(plainTop, "  ┃") || !strings.Contains(plainTop, "  ┊") {
		t.Fatalf("expected 1-col scrollbar ('┃' thumb and dotted '┊' track) with 2-col gutter when feed overflows:\n%s", plainTop)
	}

	// MouseWheelDown scrolls 3 lines per tick WITHOUT mutating m.cursor!
	m, _ = m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	if m.scrollY != 3 || m.cursor != 0 {
		t.Fatalf("expected MouseWheelDown to scroll 3 lines (scrollY=3) keeping cursor=0, got scrollY=%d cursor=%d", m.scrollY, m.cursor)
	}
	_, wheelDiv := findLineContaining(m.View(), "─ Recent conversations ")
	if !strings.Contains(wheelDiv, "14 chats · ") || !strings.HasSuffix(wheelDiv, "%") {
		t.Fatalf("expected '14 chats · <pct>%%' on Recent divider when mouse-wheeled on Row 0, got %q", wheelDiv)
	}

	// Wheel further down while cursor=0, then press ↓: cursor must jump to first visible card in the scrolled window!
	m, _ = m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	m, _ = m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	if m.cursor != 0 || m.scrollY != 9 {
		t.Fatalf("expected cursor=0 scrollY=9 after 3 wheel ticks, got cursor=%d scrollY=%d", m.cursor, m.scrollY)
	}
	mJump := m
	mJump, _ = mJump.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if mJump.cursor <= 1 {
		t.Fatalf("expected ↓ after mouse-wheeling to scrollY=9 to jump directly to first visible card (>1), got cursor=%d", mJump.cursor)
	}

	for range 3 {
		m, _ = m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})
	}
	if m.scrollY != 0 {
		t.Fatalf("expected MouseWheelUp to return scrollY to 0, got %d", m.scrollY)
	}

	// PgDown / ctrl+d advances viewport and cursor; PgUp returns cleanly.
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	if m.scrollY <= 0 || m.cursor < 1 {
		t.Fatalf("expected PgDown to advance scrollY (%d) and cursor (%d)", m.scrollY, m.cursor)
	}
	afterPgDn := m.scrollY
	m, _ = m.Update(tea.KeyPressMsg{Code: 'd', Mod: tea.ModCtrl})
	if m.scrollY <= afterPgDn {
		t.Fatalf("expected ctrl+d to scroll further down (%d -> %d)", afterPgDn, m.scrollY)
	}

	// End ('G') jumps to final card (14/14 · 100%) and ensures its entire card range is visible; Home ('g') returns to 0.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'G', Text: "G"})
	if m.cursor != 14 {
		t.Fatalf("expected 'G' to select last row 14, got %d", m.cursor)
	}
	plainEnd := tui.StripANSI(zone.Scan(m.View()))
	_, endDiv := findLineContaining(m.View(), "─ Recent conversations ")
	if !strings.HasSuffix(endDiv, " 14/14 · 100%") {
		t.Fatalf("expected flush-right '14/14 · 100%%' at bottom of feed, got %q:\n%s", endDiv, plainEnd)
	}
	// Pinned Row 0 must STILL be visible at the top even when scrolled to 100%!
	if !strings.Contains(plainEnd, "+ Start new conversation in claude") {
		t.Fatalf("pinned Row 0 scrolled out of sight at bottom of feed:\n%s", plainEnd)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: 'g', Text: "g"})
	if m.cursor != 0 || m.scrollY != 0 {
		t.Fatalf("expected 'g' to reset cursor=0 and scrollY=0, got cursor=%d scrollY=%d", m.cursor, m.scrollY)
	}
}

func TestConvSearch_AskNotesMarkdownRenderedInFeedAndClearedOnEsc(t *testing.T) {
	mdNotes := "### Summary of Auth Migrations\n\n1. **OAuth PKCE Flow** — migrated token exchange in `internal/auth/pkce.go`.\n2. **Session Cookie Rotation** — hardened SameSite flags."
	var returnMatches bool

	m := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:        "work",
		CurrentCWD:         "/work/billing",
		HomeDir:            "/home/alice",
		Standalone:         true,
		ShowNewRow:         true,
		AvailableHarnesses: []string{"claude"},
		DefaultHarness:     "claude",
		Width:              100,
		Height:             28,
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{Sessions: sampleSessions(), ScannedProviders: 2}
		},
		AskFunc: func(_ context.Context, _, _ string, _ []conversation.Session, _ bool) (agentquery.AskResult, error) {
			if returnMatches {
				return agentquery.AskResult{
					Text: mdNotes,
					Matches: []agentquery.ConversationMatch{
						{Harness: "claude", SessionID: "sess-claude-1", Reason: "Discussed webhook auth header"},
					},
				}, nil
			}
			return agentquery.AskResult{Text: mdNotes}, nil
		},
	})
	m = pumpCmd(m, m.EnsureLoaded())

	// 1. No exact matches + multi-line Markdown notes -> rendered inside feed (NOT dumped into top chrome infoMsg!).
	m, _ = m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	m.askInput.SetValue("summarize auth work")
	m, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = pumpAskCmd(m, cmd)

	if strings.Contains(m.infoMsg, "Summary of Auth Migrations") || strings.Contains(m.infoMsg, "\n") {
		t.Fatalf("multi-line res.Text must NEVER be dumped into top chrome infoMsg: %q", m.infoMsg)
	}
	topLines, _, _ := m.computeChrome(100, 28)
	if len(topLines) > 8 {
		t.Fatalf("top chrome bloated to %d lines (expected compact chrome <= 8 lines)", len(topLines))
	}
	rawView := zone.Scan(m.View())
	if bg := sgrSolidBGRE.FindString(rawView); bg != "" {
		t.Fatalf("RenderMarkdown in feed emitted solid ANSI background %q", bg)
	}
	plain := tui.StripANSI(rawView)
	for _, want := range []string{"── Assistant Notes", "Summary of Auth Migrations", "OAuth PKCE Flow", "internal/auth/pkce.go"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected Markdown assistant notes %q inside scrollable feed:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "### Summary") || strings.Contains(plain, "**OAuth") {
		t.Fatalf("expected raw markdown syntax formatted via tui.RenderMarkdown, got raw markers:\n%s", plain)
	}

	// Esc clears Assistant Notes and restores normal feed.
	m, escCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if escCmd != nil || m.askNotes != "" {
		t.Fatalf("expected Esc to clear askNotes without closing, askNotes=%q cmd=%v", m.askNotes, escCmd != nil)
	}
	if strings.Contains(tui.StripANSI(zone.Scan(m.View())), "── Assistant Notes") {
		t.Fatal("expected Assistant Notes section removed after Esc")
	}

	// 2. Ranked matches + Markdown notes -> Match card rendered first, followed by Assistant Notes!
	returnMatches = true
	m, _ = m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	m.askInput.SetValue("webhook auth")
	m, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = pumpAskCmd(m, cmd)

	matchPlain := tui.StripANSI(zone.Scan(m.View()))
	matchIdx, _ := findLineContaining(m.View(), "Match: Discussed webhook auth header")
	notesIdx, _ := findLineContaining(m.View(), "── Assistant Notes")
	if matchIdx < 0 || notesIdx <= matchIdx {
		t.Fatalf("expected ranked Match card (line %d) before Assistant Notes (line %d):\n%s", matchIdx, notesIdx, matchPlain)
	}
}

func pumpAskCmd(m Model, cmd tea.Cmd) Model {
	if cmd == nil {
		return m
	}
	if batch, ok := cmd().(tea.BatchMsg); ok {
		for _, c := range batch {
			if c == nil {
				continue
			}
			if res := c(); res != nil {
				if _, isDone := res.(askDoneMsg); isDone {
					m, _ = m.Update(res)
				}
			}
		}
	}
	return m
}

func TestConvSearch_SafeNativeResumeExplicitHandoffAndPinTargetHarness(t *testing.T) {
	now := time.Now()
	sessions := []conversation.Session{
		{
			Harness:          "claude",
			SessionID:        "sess-c1",
			Workspace:        "/work/billing",
			FirstUserSnippet: "fix webhook retry",
			LastTurnSnippet:  "done",
			UpdatedAt:        now.Add(-5 * time.Minute),
		},
		{
			Harness:          "codex",
			SessionID:        "sess-x2",
			Workspace:        "/work/billing",
			FirstUserSnippet: "audit sandbox policy",
			LastTurnSnippet:  "verified",
			UpdatedAt:        now.Add(-20 * time.Minute),
		},
	}

	// 1. Unpinned (default): Row 0 tracks newTargetIdx independently; cards default to native resume!
	m := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:        "work",
		CurrentCWD:         "/work/billing",
		Standalone:         true,
		ShowNewRow:         true,
		AvailableHarnesses: []string{"claude", "pi", "codex"},
		DefaultHarness:     "claude",
		Width:              100,
		Height:             28,
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{Sessions: sessions, ScannedProviders: 2}
		},
	})
	m = pumpCmd(m, m.EnsureLoaded())

	// Switch Row 0 target to pi ("+ Start new conversation in pi").
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	if m.TargetHarness() != "pi" {
		t.Fatalf("Row 0 target = %q, want pi", m.TargetHarness())
	}

	// Move ↓ to Card 1 ([claude]): must default safely to native resume in claude (NOT pi!).
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if m.TargetHarness() != "claude" {
		t.Fatalf("Card 1 ([claude]) target = %q, want claude (native resume)", m.TargetHarness())
	}
	_, c1Line := findLineContaining(m.View(), "▎ [claude]")
	if !strings.Contains(c1Line, "Resume in claude [Enter ↵]") {
		t.Fatalf("expected 'Resume in claude [Enter ↵]', got %q", c1Line)
	}

	// Press → on Card 1 ([claude]) -> opts into explicit handoff claude -> pi!
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	if m.TargetHarness() != "pi" {
		t.Fatalf("Card 1 after → target = %q, want pi", m.TargetHarness())
	}
	_, c1Handoff := findLineContaining(m.View(), "▎ [claude]")
	if !strings.Contains(c1Handoff, "⇄ Hand off claude → pi [Enter ↵]") {
		t.Fatalf("expected '⇄ Hand off claude → pi [Enter ↵]', got %q", c1Handoff)
	}

	// Move ↓ to Card 2 ([codex]) -> resets cardOverrideIdx so Card 2 defaults safely to codex!
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if m.TargetHarness() != "codex" {
		t.Fatalf("Card 2 ([codex]) target = %q, want codex", m.TargetHarness())
	}

	// Move ↑↑ back to Row 0 -> preserves Row 0's newTargetIdx ("pi")!
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	if m.cursor != 0 || m.TargetHarness() != "pi" {
		t.Fatalf("Row 0 after returning: cursor=%d target=%q, want 0 and pi", m.cursor, m.TargetHarness())
	}

	// 2. PinTargetHarness=true (e.g. `aide resume --agent pi`): cards stay pinned to pi across j/k!
	mPinned := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:        "work",
		CurrentCWD:         "/work/billing",
		Standalone:         true,
		ShowNewRow:         false,
		AvailableHarnesses: []string{"claude", "pi", "codex"},
		DefaultHarness:     "pi",
		PinTargetHarness:   true,
		Width:              100,
		Height:             24,
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{Sessions: sessions, ScannedProviders: 2}
		},
	})
	mPinned = pumpCmd(mPinned, mPinned.EnsureLoaded())
	if mPinned.TargetHarness() != "pi" {
		t.Fatalf("pinned Card 0 target = %q, want pi", mPinned.TargetHarness())
	}
	_, p0Line := findLineContaining(mPinned.View(), "▎ [claude]")
	if !strings.Contains(p0Line, "⇄ Hand off claude → pi [Enter ↵]") {
		t.Fatalf("expected pinned handoff label on Card 0, got %q", p0Line)
	}
	mPinned, _ = mPinned.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if mPinned.TargetHarness() != "pi" {
		t.Fatalf("pinned Card 1 target after ↓ = %q, want pi", mPinned.TargetHarness())
	}
}

func TestConvSearch_FilterAutoAdvanceTabEscKeepFilterAndZeroJumpWideOmnibox(t *testing.T) {
	m := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:        "work",
		CurrentCWD:         "/work/billing",
		Standalone:         true,
		ShowNewRow:         true,
		AvailableHarnesses: []string{"claude", "codex"},
		DefaultHarness:     "claude",
		Width:              100,
		Height:             28,
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{Sessions: sampleSessions(), ScannedProviders: 2}
		},
		AskFunc: func(_ context.Context, _, _ string, _ []conversation.Session, _ bool) (agentquery.AskResult, error) {
			return agentquery.AskResult{}, nil
		},
	})
	m = pumpCmd(m, m.EnsureLoaded())
	// Widen to All so both sessions are searchable.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})

	baseTop, _, _ := m.computeChrome(100, 28)

	// Press '/' -> omnibox stays combined with toggles on 1 line (zero chrome jump at w >= 88!).
	m, _ = m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	filterTop, _, _ := m.computeChrome(100, 28)
	if len(filterTop) != len(baseTop) {
		t.Fatalf("top chrome jumped on /: idle=%d modeFilter=%d", len(baseTop), len(filterTop))
	}

	// Typing non-empty filter while cursor==0 (rowNew) auto-advances cursor to Row 1 (first matching session)!
	for _, r := range "webhook" {
		m, _ = m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if m.cursor != 1 || m.rows[m.cursor].entry.SessionID != "sess-claude-1" {
		t.Fatalf("expected typing filter on Row 0 to auto-advance cursor to Row 1 match, got cursor=%d rows=%+v", m.cursor, m.rows)
	}

	// Tab blurs modeFilter -> modeList KEEPING the active filter!
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.mode != modeList || m.filterInput.Value() != "webhook" {
		t.Fatalf("expected Tab to blur to modeList keeping filter 'webhook', got mode=%v val=%q", m.mode, m.filterInput.Value())
	}
	blurredTop, _, _ := m.computeChrome(100, 28)
	if len(blurredTop) != len(baseTop) {
		t.Fatalf("top chrome jumped with active filter in modeList: idle=%d active=%d", len(baseTop), len(blurredTop))
	}

	// Re-focus '/', press first Esc -> blurs keeping active filter; second Esc clears filter!
	m, _ = m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.mode != modeList || m.filterInput.Value() != "webhook" {
		t.Fatalf("expected 1st Esc in modeFilter to blur keeping filter 'webhook', got mode=%v val=%q", m.mode, m.filterInput.Value())
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.filterInput.Value() != "" || len(m.rows) != 3 {
		t.Fatalf("expected 2nd Esc in modeList to clear filter, got val=%q rows=%d", m.filterInput.Value(), len(m.rows))
	}

	// '?' modeAsk and inFlight also keep constant top chrome height at w >= 88!
	m, _ = m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	askTop, _, _ := m.computeChrome(100, 28)
	if len(askTop) != len(baseTop) {
		t.Fatalf("top chrome jumped on ?: idle=%d modeAsk=%d", len(baseTop), len(askTop))
	}
	m.askInput.SetValue("find auth")
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	inFlightTop, _, _ := m.computeChrome(100, 28)
	if len(inFlightTop) != len(baseTop) {
		t.Fatalf("top chrome jumped during inFlight: idle=%d inFlight=%d", len(baseTop), len(inFlightTop))
	}
}

func TestConvSearch_FromToggleRestrictedToPresentSessionsAndSynced(t *testing.T) {
	now := time.Now()
	m := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:        "work",
		CurrentCWD:         "/work/auth",
		AvailableHarnesses: []string{"claude", "pi", "opencode", "codex"},
		DefaultHarness:     "claude",
		Width:              100,
		Height:             24,
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{
				Sessions: []conversation.Session{
					{Harness: "codex", SessionID: "s-only-codex", Workspace: "/work/auth", Title: "Only codex chat", UpdatedAt: now},
				},
				ScannedProviders: 4,
			}
		},
	})
	// Before load (allSessions empty): falls back to availableHarnesses.
	if got := m.filterHarnessChoices(); len(got) != 4 {
		t.Fatalf("empty allSessions filterHarnessChoices = %v, want 4 availableHarnesses", got)
	}

	// After load (allSessions has only codex): restricted to ["codex"], and lastFilterHarness synced to "codex"!
	m = pumpCmd(m, m.EnsureLoaded())
	choices := m.filterHarnessChoices()
	if len(choices) != 1 || choices[0] != "codex" {
		t.Fatalf("filterHarnessChoices = %v, want [codex]", choices)
	}
	_, toggleLine := findLineContaining(m.View(), "From (a):")
	if !strings.Contains(toggleLine, "From (a):  codex · [All]") {
		t.Fatalf("expected From (a) synced to ' codex · [All]', got %q", toggleLine)
	}
}

func TestConvSearch_SelfPIDIgnoredHydratedCurrentSessionAndEmbeddedSingleConfirm(t *testing.T) {
	now := time.Now()
	m := New(Config{
		Theme:       tui.NewTheme(tui.ThemeOptions{}),
		ProfileName: "work",
		CurrentCWD:  "/work/billing",
		SelfPID:     7777,
		Embedded:    true,
		ShowNewRow:  true,
		CurrentSession: &CurrentSessionEntry{
			Harness:   "claude",
			SessionID: "sess-claude-1",
			Workspace: "/work/billing",
			Title:     "Current conversation",
		},
		AvailableHarnesses: []string{"claude", "pi", "codex"},
		DefaultHarness:     "claude",
		Width:              100,
		Height:             24,
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{
				Sessions: []conversation.Session{
					{
						Harness:          "claude",
						SessionID:        "sess-claude-1",
						Workspace:        "/work/billing",
						Title:            "Fix Stripe webhook retry loop",
						FirstUserSnippet: "webhooks are retrying forever",
						LastTurnSnippet:  "Added idempotency key check",
						UpdatedAt:        now.Add(-2 * time.Minute),
					},
					{
						Harness:          "claude",
						SessionID:        "sess-claude-prev",
						Workspace:        "/work/billing",
						Title:            "Earlier billing refactor",
						FirstUserSnippet: "split invoice handler",
						LastTurnSnippet:  "Invoice handler split cleanly",
						UpdatedAt:        now.Add(-30 * time.Minute),
					},
				},
				ScannedProviders: 1,
			}
		},
		DiscoverPeers: func() ([]sessionctl.Meta, error) {
			return []sessionctl.Meta{
				// SelfPID 7777 must NOT flag historical claude sessions in /work/billing!
				{PID: 7777, Profile: "work", Harness: "claude", ProjectRoot: "/work/billing", HarnessSessionID: "sess-claude-1"},
			}, nil
		},
	})
	m = pumpCmd(m, m.EnsureLoaded())

	// Expect Row 0 (new) + Row 1 (current hydrated) + Row 2 (sess-claude-prev) = 3 rows (duplicate sess-claude-1 skipped!).
	if len(m.rows) != 3 || m.rows[1].kind != rowCurrent || m.rows[2].entry.SessionID != "sess-claude-prev" {
		t.Fatalf("expected deduplicated [rowNew, rowCurrent(sess-claude-1), rowSession(sess-claude-prev)], got %+v", m.rows)
	}
	if m.rows[2].peer != nil {
		t.Fatalf("SelfPID 7777 falsely collided with historical session: %+v", m.rows[2].peer)
	}

	plain := tui.StripANSI(zone.Scan(m.View()))
	if !strings.Contains(plain, "webhooks are retrying forever") || !strings.Contains(plain, "Added idempotency key check") {
		t.Fatalf("expected rowCurrent hydrated with real snippets from allSessions:\n%s", plain)
	}
	if strings.Contains(plain, "active in PID 7777") {
		t.Fatalf("SelfPID must never show 'active in PID 7777':\n%s", plain)
	}

	// Embedded same-dir historical session (Row 2) skips convsearch modeConfirm and emits SelectMsg on first Enter!
	m.setCursor(2)
	m, selCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.mode == modeConfirm || selCmd == nil {
		t.Fatalf("expected Embedded same-dir Enter to skip convsearch modeConfirm and emit SelectMsg directly, mode=%v cmd=%v", m.mode, selCmd != nil)
	}
	sm, ok := selCmd().(SelectMsg)
	if !ok || sm.Action.Kind != LaunchResume || sm.Action.SessionID != "sess-claude-prev" || !sm.SameDir {
		t.Fatalf("unexpected Embedded SelectMsg: %+v (ok=%v)", sm, ok)
	}
}

func TestConvSearch_LiveProgressDecoupledSearchHarnessAndFriendlyTimeout(t *testing.T) {
	var (
		liveSnap   agentquery.LiveSnapshot
		seenTarget string
	)
	m := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:        "default",
		CurrentCWD:         "/work/billing",
		HomeDir:            "/home/alice",
		ShowNewRow:         true,
		InitialCursor:      0,
		AvailableHarnesses: []string{"agy", "claude", "codex"},
		DefaultHarness:     "agy",
		Standalone:         true,
		Width:              120,
		Height:             28,
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{Sessions: sampleSessions(), ScannedProviders: 2}
		},
		LiveFunc: func() agentquery.LiveSnapshot {
			return liveSnap
		},
		AskFunc: func(_ context.Context, targetHarness, _ string, _ []conversation.Session, _ bool) (agentquery.AskResult, error) {
			seenTarget = targetHarness
			return agentquery.AskResult{
				Diag: &agentquery.HelperDiag{Harness: targetHarness, ExitCode: -1, Duration: 120 * time.Second},
			}, context.DeadlineExceeded
		},
	})
	m = pumpCmd(m, m.EnsureLoaded())
	// Widen folder to All so both claude and codex cards are in the feed.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})

	// Move cursor onto Card 1 ([claude]): TargetHarness() is "claude" (native resume),
	// while searchHarness() stays decoupled on Launchpad's "agy"!
	m, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	if m.TargetHarness() != "claude" {
		t.Fatalf("expected card TargetHarness=claude, got %q", m.TargetHarness())
	}
	if m.searchHarness() != "agy" {
		t.Fatalf("expected decoupled searchHarness=agy on [claude] card, got %q", m.searchHarness())
	}

	// Start '?' search from Card 1 -> uses "agy", NOT "claude"!
	liveSnap = agentquery.LiveSnapshot{
		Stage: "calling get_conversation_turns...",
		Text:  "Checking **OAuth** and Stripe retry transcripts...",
		Tools: []agentquery.LiveToolEvent{
			{Name: "search_conversations", Status: "ok"},
			{Name: "get_conversation_turns", Status: "ok"},
			{Name: "get_conversation_turns", Status: "running"},
		},
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	m.askInput.SetValue("oauth pkce migration")
	m, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.InFlight() || m.askTargetHarness != "agy" {
		t.Fatalf("expected in-flight search with agy, got inFlight=%v target=%q", m.InFlight(), m.askTargetHarness)
	}

	// Verify live progress renders in BOTH omnibox and top of scrollable feed across 3 widths.
	for _, w := range []int{80, 100, 120} {
		m.SetSize(w, 28)
		raw := m.View()
		if sgrSolidBGRE.MatchString(raw) {
			t.Fatalf("width %d: unexpected solid background SGR in live progress view", w)
		}
		plain := tui.StripANSI(zone.Scan(raw))
		for lineNo, line := range strings.Split(plain, "\n") {
			if gotW := lipgloss.Width(line); gotW > w {
				t.Fatalf("width %d line %d overflowed (%d > %d): %q", w, lineNo, gotW, w, line)
			}
		}
	}
	m.SetSize(120, 28)
	plain120 := tui.StripANSI(zone.Scan(m.View()))
	if !strings.Contains(plain120, `Searching for "oauth pkce migration" with agy`) || !strings.Contains(plain120, "Esc:cancel") {
		t.Fatalf("expected unified full-width progress headline with Esc:cancel in view:\n%s", plain120)
	}
	if !strings.Contains(plain120, "✓ Scanned conversations  ·  ⟳ Reading candidate turns (2)…") {
		t.Fatalf("expected progress step checklist in view:\n%s", plain120)
	}
	if !strings.Contains(plain120, "Checking OAuth and Stripe retry transcripts...") {
		t.Fatalf("expected cleaned 1-line live text preview in view:\n%s", plain120)
	}

	// Changing cardOverrideIdx on Card 1 (pressing → to preview handoff) must NOT cancel in-flight search!
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	if !m.InFlight() {
		t.Fatal("changing cardOverrideIdx on a card must NOT cancel in-flight '?' search")
	}

	// Deliver AskFunc deadline exceeded result -> friendly timeout copy + (d:details).
	var doneMsg tea.Msg
	if batch, ok := cmd().(tea.BatchMsg); ok {
		for _, c := range batch {
			if c != nil {
				if res := c(); res != nil {
					if _, isDone := res.(askDoneMsg); isDone {
						doneMsg = res
					}
				}
			}
		}
	}
	m, _ = m.Update(doneMsg)
	if seenTarget != "agy" {
		t.Fatalf("expected AskFunc invoked with agy, got %q", seenTarget)
	}
	wantErr := "Search with agy timed out — try a shorter query or switch assistant with ←/→ (d:details)"
	if m.errMsg != wantErr {
		t.Fatalf("timeout errMsg = %q, want %q", m.errMsg, wantErr)
	}
	afterPlain := tui.StripANSI(zone.Scan(m.View()))
	if !strings.Contains(afterPlain, wantErr) {
		t.Fatalf("expected friendly timeout banner in view:\n%s", afterPlain)
	}

	// Moving back to Row 0 and switching newTargetIdx via → while inFlight DOES cancel search.
	m.setCursor(0)
	m, _ = m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	m.askInput.SetValue("retry")
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.InFlight() {
		t.Fatal("expected second search inFlight")
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	if m.InFlight() {
		t.Fatal("expected switching Launchpad assistant on Row 0 to cancel in-flight search")
	}
}

func TestConvSearch_SlashAutoWidenOneEnterCrossFolderResumeAndWarmOnQuestionMark(t *testing.T) {
	now := time.Now()
	var warmedTarget string
	var warmRan atomic.Bool

	m := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:        "default",
		CurrentCWD:         "/home/alice/projects/billing",
		HomeDir:            "/home/alice",
		Standalone:         true,
		ShowNewRow:         true,
		AvailableHarnesses: []string{"agy", "claude", "codex"},
		DefaultHarness:     "agy",
		Width:              110,
		Height:             26,
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{
				Sessions: []conversation.Session{
					{
						Harness:          "claude",
						SessionID:        "sess-local-1",
						Workspace:        "/home/alice/projects/billing",
						Title:            "Fix Stripe webhook retry loop",
						FirstUserSnippet: "webhooks are retrying forever",
						LastTurnSnippet:  "Added idempotency key check",
						UpdatedAt:        now.Add(-10 * time.Minute),
					},
					{
						Harness:          "claude",
						SessionID:        "sess-nix-2",
						Workspace:        "/home/alice/workspace/infra/nix-modules",
						Title:            "Refactor Darwin flake sandboxing",
						FirstUserSnippet: "add nix-modules flake check",
						LastTurnSnippet:  "Flake checks pass",
						UpdatedAt:        now.Add(-35 * time.Minute),
					},
				},
				ScannedProviders: 2,
			}
		},
		AskFunc: func(_ context.Context, _, _ string, _ []conversation.Session, _ bool) (agentquery.AskResult, error) {
			return agentquery.AskResult{}, nil
		},
		WarmFunc: func(targetHarness string) tea.Cmd {
			warmedTarget = targetHarness
			return func() tea.Msg {
				warmRan.Store(true)
				return nil
			}
		},
	})
	m = pumpCmd(m, m.EnsureLoaded())

	// 1. Initially in folderThis: only billing session is shown (Row 0 new + Row 1 billing).
	if m.folderScope != folderThis || len(m.rows) != 2 {
		t.Fatalf("expected folderThis with 2 rows (new + billing), got scope=%v rows=%d", m.folderScope, len(m.rows))
	}

	// 2. Typing '/' for "flake" (0 hits in billing, 1 hit in nix-modules) auto-widens across the active profile
	// without requiring 'f', shows muted '· nix-modules' folder tag AND destination path in right-hand action hint!
	m, _ = m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	for _, r := range "flake" {
		m, _ = m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if len(m.rows) != 2 || m.rows[1].entry.SessionID != "sess-nix-2" {
		t.Fatalf("expected '/' filter to auto-widen across active profile to sess-nix-2, got rows=%+v", m.rows)
	}
	if m.cursor != 1 {
		t.Fatalf("expected cursor auto-advanced to Row 1 match, got %d", m.cursor)
	}
	_, cardLine := findLineContaining(m.View(), "▎ [claude] · nix-modules")
	if cardLine == "" {
		t.Fatalf("expected muted '· nix-modules' folder tag on auto-widened card:\n%s", tui.StripANSI(zone.Scan(m.View())))
	}
	if !strings.Contains(cardLine, "Resume in claude · ") || !strings.Contains(cardLine, "nix-modules [Enter ↵]") {
		t.Fatalf("expected destination folder in selected card action hint, got %q", cardLine)
	}

	// 3. Pressing Enter launches cross-folder native resume in 1 single Enter (SameDir=false, no modeConfirm)!
	m, launchCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.mode == modeConfirm || launchCmd == nil {
		t.Fatalf("expected 1-Enter cross-folder native resume on standalone, got mode=%v cmd=%v", m.mode, launchCmd != nil)
	}
	sm, ok := launchCmd().(SelectMsg)
	if !ok || sm.SameDir || sm.Action.SameDir || sm.Action.Kind != LaunchResume || sm.Action.Workspace != "/home/alice/workspace/infra/nix-modules" {
		t.Fatalf("unexpected SelectMsg from 1-Enter cross-folder resume: %+v (ok=%v)", sm, ok)
	}

	// Clearing filter restores strict folderThis (only billing session).
	m.HandleEsc()
	if len(m.rows) != 2 || m.rows[1].entry.SessionID != "sess-local-1" {
		t.Fatalf("expected clearing '/' filter to restore folderThis billing session, got %+v", m.rows)
	}

	// 4. Pressing '?' immediately invokes WarmFunc(m.searchHarness()) and returns its background tea.Cmd!
	m, warmCmd := m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	if m.mode != modeAsk {
		t.Fatalf("expected modeAsk after '?', got %v", m.mode)
	}
	if m.hasPinnedNewRow() {
		t.Fatal("expected '+ Start new conversation' row hidden in modeAsk")
	}
	if warmedTarget != "agy" || warmCmd == nil {
		t.Fatalf("expected WarmFunc invoked with searchHarness 'agy' and non-nil cmd, got target=%q cmd=%v", warmedTarget, warmCmd != nil)
	}
	if msg := warmCmd(); msg != nil || !warmRan.Load() {
		t.Fatalf("expected WarmFunc cmd to run silently and return nil msg, got msg=%v ran=%v", msg, warmRan.Load())
	}
	// Exiting modeAsk with Esc restores '+ Start new conversation'.
	if !m.HandleEsc() {
		t.Fatal("expected HandleEsc to exit modeAsk")
	}
	if !m.hasPinnedNewRow() {
		t.Fatal("expected '+ Start new conversation' row restored after exiting modeAsk")
	}
}

func makeLargeSessionList(n int) []conversation.Session {
	now := time.Now()
	harnesses := []string{"claude", "codex", "pi", "opencode", "agy"}
	workspaces := []string{
		"/work/billing",
		"/work/auth-service",
		"/work/infra/nix-modules",
		"/work/billing/.worktrees/fix-retries",
		"/work/platform/gateway",
	}
	out := make([]conversation.Session, 0, n)
	for i := range n {
		h := harnesses[i%len(harnesses)]
		ws := workspaces[i%len(workspaces)]
		out = append(out, conversation.Session{
			Harness:          h,
			SessionID:        fmt.Sprintf("sess-perf-%04d", i),
			Workspace:        ws,
			Title:            fmt.Sprintf("Session %d: Refactor connection pool and retry backoff", i),
			FirstUserSnippet: fmt.Sprintf("<user_request>Investigate why worker shard %d drops webhook retries under burst load when database failover takes longer than 3s</user_request>", i),
			LastTurnSnippet:  fmt.Sprintf("Traced shard %d contention to synchronous syscalls inside the hot loop; cached canonical paths and verified p99 dropped below 1ms.", i),
			UpdatedAt:        now.Add(-time.Duration(i+1) * 15 * time.Minute),
		})
	}
	return out
}

func TestConvSearch_ScrollLargeListFastAndConsistent(t *testing.T) {
	sessions := makeLargeSessionList(200)
	var previewCalls atomic.Int64

	m := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:        "default",
		CurrentCWD:         "/work/billing",
		HomeDir:            "/work",
		Standalone:         true,
		ShowNewRow:         true,
		AvailableHarnesses: []string{"claude", "codex", "pi", "opencode", "agy"},
		DefaultHarness:     "claude",
		LaunchPreview: func(target string) *status.Snapshot {
			previewCalls.Add(1)
			return sampleSnapshot(target, nil)
		},
		Width:  120,
		Height: 32,
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{Sessions: sessions, ScannedProviders: 5}
		},
	})
	m = pumpCmd(m, m.EnsureLoaded())
	// Switch to All folders so all 200 sessions are in the scrollable feed.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
	if len(m.rows) != 201 {
		t.Fatalf("expected 201 rows (new + 200 sessions), got %d", len(m.rows))
	}

	// Render top frame so row 1's BubbleZone is registered in the global zone manager.
	_, zRow1Top := scanAndWaitZone(t, m.View(), rowZoneID(1))
	topClickX, topClickY := zRow1Top.StartX+10, zRow1Top.StartY

	// Async pre-warming in EnsureLoaded must have cached all 5 harnesses upfront so zero LaunchPreview calls run mid-scroll.
	beforeScrollCalls := previewCalls.Load()

	start := time.Now()
	for range 80 {
		m, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
		_ = m.View()
	}
	for range 10 {
		m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
		_ = m.View()
	}
	for range 20 {
		m, _ = m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
		_ = m.View()
	}
	for range 30 {
		m, _ = m.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
		_ = m.View()
	}
	elapsed := time.Since(start)

	if afterCalls := previewCalls.Load(); afterCalls != beforeScrollCalls {
		t.Fatalf("expected 0 mid-scroll LaunchPreview calls (pre-warmed=%d), got %d", beforeScrollCalls, afterCalls)
	}
	// Under -race -cover on 2-core CI runners, 140 virtualized scroll+View frames can take ~7-8s (typically <30ms locally).
	if elapsed > 20*time.Second {
		t.Fatalf("140 scroll+View frames over 200 sessions took too long: %s", elapsed)
	}
	if m.scrollY <= 0 {
		t.Fatalf("expected positive scrollY deep in 200-session feed, got %d", m.scrollY)
	}

	// Verify clicking at row 1's old top-of-viewport coordinates selects the CURRENTLY visible card,
	// never the scrolled-off row 1 whose stale zone bounds remain in BubbleZone's global map.
	fg := m.currentFeedGeom()
	firstVisIdx := fg.firstItemIntersecting(m.scrollY)
	var visibleCardRow int
	for idx := firstVisIdx; idx < len(fg.items); idx++ {
		if fg.items[idx].kind == feedItemCard {
			visibleCardRow = fg.items[idx].rowIdx
			break
		}
	}
	if visibleCardRow <= 1 {
		t.Fatalf("expected visibleCardRow > 1 after scrolling deep, got %d", visibleCardRow)
	}
	_, zVis := scanAndWaitZone(t, m.View(), rowZoneID(visibleCardRow))
	m, _ = m.Update(tea.MouseClickMsg{Button: tea.MouseLeft, X: topClickX, Y: max(topClickY, zVis.StartY)})
	if m.cursor == 1 {
		t.Fatalf("mouse click falsely hit off-screen stale BubbleZone row 1 instead of visible row >= %d", visibleCardRow)
	}
}

func BenchmarkConvSearchScroll_200Sessions(b *testing.B) {
	sessions := makeLargeSessionList(200)
	nc := false
	m := New(Config{
		Theme:              tui.NewTheme(tui.ThemeOptions{NoColor: &nc}),
		ProfileName:        "default",
		CurrentCWD:         "/work/billing",
		HomeDir:            "/work",
		Standalone:         true,
		ShowNewRow:         true,
		AvailableHarnesses: []string{"claude", "codex", "pi", "opencode", "agy"},
		DefaultHarness:     "claude",
		LaunchPreview: func(target string) *status.Snapshot {
			return sampleSnapshot(target, nil)
		},
		Width:  120,
		Height: 32,
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{Sessions: sessions, ScannedProviders: 5}
		},
	})
	m = pumpCmd(m, m.EnsureLoaded())
	m, _ = m.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
	_ = m.View()

	downMsg := tea.KeyPressMsg{Code: 'j', Text: "j"}
	upMsg := tea.KeyPressMsg{Code: 'k', Text: "k"}
	dirDown := true

	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if dirDown {
			m, _ = m.Update(downMsg)
			if m.cursor >= len(m.rows)-1 {
				dirDown = false
			}
		} else {
			m, _ = m.Update(upMsg)
			if m.cursor <= 1 {
				dirDown = true
			}
		}
		_ = m.View()
	}
}

func TestConvSearch_ThreeWidthTopChromeSpacerAndScrollSync(t *testing.T) {
	sessions := makeLargeSessionList(25)
	newModel := func(w, h int, embedded bool) Model {
		m := New(Config{
			Theme:              tui.DefaultTheme(),
			ProfileName:        "work",
			CurrentCWD:         "/work/billing",
			HomeDir:            "/work",
			Standalone:         !embedded,
			Embedded:           embedded,
			ShowNewRow:         true,
			AvailableHarnesses: []string{"claude", "codex"},
			DefaultHarness:     "claude",
			LaunchPreview: func(target string) *status.Snapshot {
				return sampleSnapshot(target, nil)
			},
			Width:  w,
			Height: h,
			LoadSessions: func(_ context.Context) conversation.ListResult {
				return conversation.ListResult{Sessions: sessions, ScannedProviders: 2}
			},
		})
		return pumpCmd(m, m.EnsureLoaded())
	}

	// Verify h >= 14 threshold in both embedded (Ctrl+] -> 2 Switch) and standalone modes.
	for _, embedded := range []bool{false, true} {
		m14 := newModel(80, 14, embedded)
		top14, _ := m14.renderTopChromeWithMeta(80, 14)
		if len(top14) == 0 || top14[len(top14)-1] != "" {
			t.Fatalf("embedded=%v: expected trailing blank spacer at h=14, got %q", embedded, top14)
		}
		m13 := newModel(80, 13, embedded)
		top13, _ := m13.renderTopChromeWithMeta(80, 13)
		if len(top13) == 0 || top13[len(top13)-1] == "" {
			t.Fatalf("embedded=%v: expected no trailing blank spacer at h=13, got %q", embedded, top13)
		}
	}

	// Verify 3-width (40x12, 80x24, 120x36) zero-overflow and scroll-sync invariants.
	for _, sz := range [][2]int{{40, 12}, {80, 24}, {120, 36}} {
		m := newModel(sz[0], sz[1], false)
		topLines, _ := m.renderTopChromeWithMeta(sz[0], sz[1])
		hasSpacer := len(topLines) > 0 && topLines[len(topLines)-1] == ""
		if wantSpacer := sz[1] >= 14; hasSpacer != wantSpacer {
			t.Errorf("at %dx%d topChrome trailing spacer = %v, want %v", sz[0], sz[1], hasSpacer, wantSpacer)
		}

		// Scroll down repeatedly and verify currentFeedGeom() stays synchronized with View().
		for range 12 {
			m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		}
		fg := m.currentFeedGeom()
		if fg == nil || fg.viewportH <= 0 {
			t.Fatalf("at %dx%d invalid feedGeom: %+v", sz[0], sz[1], fg)
		}
		maxScroll := max(fg.totalLines-fg.viewportH, 0)
		if m.scrollY < 0 || m.scrollY > maxScroll {
			t.Errorf("at %dx%d scrollY=%d out of [0, %d]", sz[0], sz[1], m.scrollY, maxScroll)
		}

		view := zone.Scan(m.View())
		lines := strings.Split(view, "\n")
		if len(lines) != sz[1] {
			t.Errorf("at %dx%d view height = %d, want %d", sz[0], sz[1], len(lines), sz[1])
		}
		for i, l := range lines {
			if lw := lipgloss.Width(l); lw > sz[0] {
				t.Errorf("at %dx%d line %d width overflow: %d > %d", sz[0], sz[1], i, lw, sz[0])
			}
		}
	}
}

type fakePaneSwitcher struct {
	name      string
	listFn    func(ctx context.Context) (map[string]mux.PaneLocation, error)
	focusFn   func(ctx context.Context, loc mux.PaneLocation) error
	listCalls atomic.Int32
	focusCnt  atomic.Int32
}

func (f *fakePaneSwitcher) Name() string { return f.name }
func (f *fakePaneSwitcher) PaneID(panes sessionctl.Panes) string {
	switch f.name {
	case mux.MuxRex:
		return panes.RexBlock
	case mux.MuxTmux:
		return panes.TmuxPane
	case mux.MuxHerdr:
		return panes.HerdrPane
	default:
		return ""
	}
}
func (f *fakePaneSwitcher) ListLive(ctx context.Context) (map[string]mux.PaneLocation, error) {
	f.listCalls.Add(1)
	if f.listFn != nil {
		return f.listFn(ctx)
	}
	return map[string]mux.PaneLocation{}, nil
}
func (f *fakePaneSwitcher) Focus(ctx context.Context, loc mux.PaneLocation) error {
	f.focusCnt.Add(1)
	if f.focusFn != nil {
		return f.focusFn(ctx, loc)
	}
	return nil
}

func TestPaneSwitcher_ExactMatchVsWorkspaceCollisionAndTmuxTTY(t *testing.T) {
	now := time.Now()
	sessions := []conversation.Session{
		{
			Harness:          "claude",
			SessionID:        "sess-live",
			Workspace:        "/work/billing",
			Title:            "Live conversation",
			FirstUserSnippet: "live prompt",
			UpdatedAt:        now,
		},
		{
			Harness:          "claude",
			SessionID:        "sess-hist",
			Workspace:        "/work/billing",
			Title:            "Historical conversation in same repo",
			FirstUserSnippet: "old prompt",
			UpdatedAt:        now.Add(-time.Hour),
		},
	}
	peers := []sessionctl.Meta{
		{
			PID:              5001,
			StartTime:        100,
			Profile:          "work",
			Harness:          "claude",
			HarnessSessionID: "sess-live",
			ProjectRoot:      "/work/billing",
			TTY:              "/dev/ttys004",
			Panes:            sessionctl.Panes{TmuxPane: "%11"},
		},
	}

	sw := &fakePaneSwitcher{
		name: mux.MuxTmux,
		listFn: func(context.Context) (map[string]mux.PaneLocation, error) {
			return map[string]mux.PaneLocation{
				"%11": {Mux: mux.MuxTmux, PaneID: "%11", Session: "work", Tab: "@1", TTY: "/dev/ttys004"},
			}, nil
		},
	}
	m := New(Config{
		Theme:              tui.DefaultTheme(),
		ProfileName:        "work",
		CurrentCWD:         "/work/billing",
		Standalone:         true,
		ShowNewRow:         false,
		AvailableHarnesses: []string{"claude", "codex"},
		DefaultHarness:     "claude",
		Switcher:           sw,
		LoadSessions: func(context.Context) conversation.ListResult {
			return conversation.ListResult{Sessions: sessions, ScannedProviders: 1}
		},
		DiscoverPeers: func() ([]sessionctl.Meta, error) { return peers, nil },
		Width:         100,
		Height:        24,
	})
	m.verifyLiveFn = func(meta sessionctl.Meta) bool { return meta.PID == 5001 }

	// Load local sessions + peers WITHOUT panesLoadedMsg yet: row must NOT badge Jump!
	m, cmd := m.Update(initLoadMsg{})
	var paneCmd tea.Cmd
	if batch, ok := cmd().(tea.BatchMsg); ok {
		for _, c := range batch {
			if c == nil {
				continue
			}
			msg := c()
			if _, isPanes := msg.(panesLoadedMsg); isPanes {
				paneCmd = func() tea.Msg { return msg }
				continue
			}
			m, _ = m.Update(msg)
		}
	}
	if strings.Contains(tui.StripANSI(zone.Scan(m.View())), "Jump to tmux pane") {
		t.Fatal("row must not display jump badge before ListLive completes")
	}

	// Now deliver panesLoadedMsg: exact match gets badge; historical sibling does NOT.
	m = pumpCmd(m, paneCmd)
	plainLive := tui.StripANSI(zone.Scan(m.View()))
	if !strings.Contains(plainLive, "Jump to tmux pane") || !strings.Contains(plainLive, "[Enter ↵]") {
		t.Fatalf("expected jump badge on exact live row:\n%s", plainLive)
	}
	if m.rows[0].jumpLoc == nil {
		t.Fatal("expected row 0 jumpLoc to be populated")
	}
	if m.rows[1].jumpLoc != nil {
		t.Fatal("workspace-only historical sibling must never receive jumpLoc")
	}

	// Switching target harness away hides jump badge and triggers handoff path.
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	if strings.Contains(tui.StripANSI(zone.Scan(m.View())), "Jump to tmux pane") {
		t.Fatal("jump badge must not show when a different target harness is selected")
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyLeft})

	// tmux TTY mismatch fails closed (no jump badge).
	m.livePanes["%11"] = mux.PaneLocation{Mux: mux.MuxTmux, PaneID: "%11", Session: "work", Tab: "@1", TTY: "/dev/ttys999"}
	m.rebuildList()
	if m.rows[0].jumpLoc != nil {
		t.Fatal("tmux TTY mismatch must fail closed and suppress jumpLoc")
	}
}

func TestPaneSwitcher_JumpOutcomesAndDeadPeerEviction(t *testing.T) {
	session := conversation.Session{
		Harness:          "claude",
		SessionID:        "sess-rex-1",
		Workspace:        "/work/app",
		Title:            "Rex live session",
		FirstUserSnippet: "hello rex",
		UpdatedAt:        time.Now(),
	}
	peer := sessionctl.Meta{
		PID:              6001,
		StartTime:        200,
		Profile:          "work",
		Harness:          "claude",
		HarnessSessionID: "sess-rex-1",
		ProjectRoot:      "/work/app",
		Panes:            sessionctl.Panes{RexBlock: "block:abc-1"},
	}

	makeModel := func(focusErr error, verifyFn func(sessionctl.Meta) bool) (Model, *fakePaneSwitcher) {
		sw := &fakePaneSwitcher{
			name: mux.MuxRex,
			listFn: func(context.Context) (map[string]mux.PaneLocation, error) {
				return map[string]mux.PaneLocation{
					"block:abc-1": {Mux: mux.MuxRex, PaneID: "block:abc-1", Session: "work", Tab: "1"},
				}, nil
			},
			focusFn: func(context.Context, mux.PaneLocation) error { return focusErr },
		}
		m := New(Config{
			Theme:              tui.DefaultTheme(),
			ProfileName:        "work",
			CurrentCWD:         "/work/app",
			Standalone:         true,
			AvailableHarnesses: []string{"claude"},
			DefaultHarness:     "claude",
			Switcher:           sw,
			LoadSessions: func(context.Context) conversation.ListResult {
				return conversation.ListResult{Sessions: []conversation.Session{session}, ScannedProviders: 1}
			},
			DiscoverPeers: func() ([]sessionctl.Meta, error) { return []sessionctl.Meta{peer}, nil },
			Width:         100,
			Height:        24,
		})
		m.verifyLiveFn = verifyFn
		m = pumpCmd(m, m.EnsureLoaded())
		return m, sw
	}

	// 1. Success emits JumpDoneMsg.
	mOK, swOK := makeModel(nil, func(sessionctl.Meta) bool { return true })
	var cmd tea.Cmd
	mOK, cmd = mOK.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("expected focus cmd")
	}
	resMsg := cmd()
	var doneCmd tea.Cmd
	mOK, doneCmd = mOK.Update(resMsg)
	if doneCmd == nil {
		t.Fatal("expected JumpDoneMsg cmd on focus success")
	}
	if _, ok := doneCmd().(JumpDoneMsg); !ok {
		t.Fatalf("expected JumpDoneMsg, got %T", doneCmd())
	}
	if swOK.focusCnt.Load() != 1 {
		t.Fatalf("Focus calls = %d, want 1", swOK.focusCnt.Load())
	}

	// 2. Dead PID at Enter evicts from peers + livePanes, shows notice, does NOT call Focus.
	alive := true
	mDead, swDead := makeModel(nil, func(sessionctl.Meta) bool { return alive })
	alive = false
	mDead, _ = mDead.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if swDead.focusCnt.Load() != 0 {
		t.Fatal("Focus must not run when VerifyLive fails at Enter")
	}
	if len(mDead.peers) != 0 || len(mDead.livePanes) != 0 {
		t.Fatalf("expected dead peer evicted from peers & livePanes, got peers=%d panes=%d", len(mDead.peers), len(mDead.livePanes))
	}
	if !strings.Contains(mDead.infoMsg, "no longer running") {
		t.Fatalf("unexpected dead-peer notice: %q", mDead.infoMsg)
	}

	// 3. ErrPaneNotFound evicts from livePanes, shows notice, falls back to modeConfirm/resume.
	mGone, _ := makeModel(mux.ErrPaneNotFound, func(sessionctl.Meta) bool { return true })
	var goneCmd tea.Cmd
	mGone, goneCmd = mGone.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	mGone, _ = mGone.Update(goneCmd())
	if _, stillThere := mGone.livePanes["block:abc-1"]; stillThere {
		t.Fatal("stale pane must be evicted on ErrPaneNotFound")
	}
	if !strings.Contains(mGone.infoMsg, "no longer open") {
		t.Fatalf("unexpected ErrPaneNotFound notice: %q", mGone.infoMsg)
	}

	// 4. ErrPartialFocus shows error notice and does NOT auto-resume.
	mPart, _ := makeModel(mux.ErrPartialFocus, func(sessionctl.Meta) bool { return true })
	var partCmd tea.Cmd
	mPart, partCmd = mPart.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	var afterCmd tea.Cmd
	mPart, afterCmd = mPart.Update(partCmd())
	if afterCmd != nil {
		t.Fatalf("ErrPartialFocus must not emit SelectMsg/auto-resume, got cmd=%v", afterCmd())
	}
	if !strings.Contains(mPart.errMsg, "partially") {
		t.Fatalf("unexpected ErrPartialFocus message: %q", mPart.errMsg)
	}

	// 5. RefreshLivePeers refreshes Discover + ListLive without clearing loaded sessions.
	beforeCalls := swOK.listCalls.Load()
	mOK = pumpCmd(mOK, mOK.RefreshLivePeers())
	if swOK.listCalls.Load() <= beforeCalls {
		t.Fatal("RefreshLivePeers must invoke Switcher.ListLive")
	}
	if len(mOK.allSessions) != 1 {
		t.Fatalf("RefreshLivePeers cleared sessions: %d", len(mOK.allSessions))
	}
}

func TestPaneSwitcher_StaleJumpResultIgnoredOnNavAndEsc(t *testing.T) {
	now := time.Now()
	sessions := []conversation.Session{
		{
			Harness:          "claude",
			SessionID:        "sess-rex-1",
			Workspace:        "/work/app",
			Title:            "Rex live session",
			FirstUserSnippet: "hello rex",
			UpdatedAt:        now,
		},
		{
			Harness:          "claude",
			SessionID:        "sess-other-2",
			Workspace:        "/work/app",
			Title:            "Second session",
			FirstUserSnippet: "second",
			UpdatedAt:        now.Add(-time.Minute),
		},
	}
	peer := sessionctl.Meta{
		PID:              6001,
		StartTime:        200,
		Profile:          "work",
		Harness:          "claude",
		HarnessSessionID: "sess-rex-1",
		ProjectRoot:      "/work/app",
		Panes:            sessionctl.Panes{RexBlock: "block:abc-1"},
	}

	makeModel := func(focusFn func(context.Context, mux.PaneLocation) error) Model {
		sw := &fakePaneSwitcher{
			name: mux.MuxRex,
			listFn: func(context.Context) (map[string]mux.PaneLocation, error) {
				return map[string]mux.PaneLocation{
					"block:abc-1": {Mux: mux.MuxRex, PaneID: "block:abc-1", Session: "work", Tab: "1"},
				}, nil
			},
			focusFn: focusFn,
		}
		m := New(Config{
			Theme:              tui.DefaultTheme(),
			ProfileName:        "work",
			CurrentCWD:         "/work/app",
			Standalone:         true,
			AvailableHarnesses: []string{"claude"},
			DefaultHarness:     "claude",
			Switcher:           sw,
			LoadSessions: func(context.Context) conversation.ListResult {
				return conversation.ListResult{Sessions: sessions, ScannedProviders: 1}
			},
			DiscoverPeers: func() ([]sessionctl.Meta, error) { return []sessionctl.Meta{peer}, nil },
			Width:         100,
			Height:        24,
		})
		m.verifyLiveFn = func(sessionctl.Meta) bool { return true }
		return pumpCmd(m, m.EnsureLoaded())
	}

	t.Run("navigate away cancels focus and ignores late success and fallback", func(t *testing.T) {
		var gotCtx context.Context
		m := makeModel(func(ctx context.Context, _ mux.PaneLocation) error {
			gotCtx = ctx
			return nil
		})
		var cmd tea.Cmd
		m, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if cmd == nil || !m.jumpPending {
			t.Fatal("expected pending jump cmd")
		}
		// Move cursor to the second row while Focus is in flight.
		m, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
		if m.jumpPending {
			t.Fatal("expected navigation to clear jumpPending")
		}
		staleMsg := cmd()
		if gotCtx == nil || !errors.Is(gotCtx.Err(), context.Canceled) {
			t.Fatalf("expected Focus context to be cancelled on navigation, got err=%v", gotCtx.Err())
		}

		// Late success must be ignored (no JumpDoneMsg).
		var after tea.Cmd
		m, after = m.Update(staleMsg)
		if after != nil {
			t.Fatalf("stale jump success must not emit cmd, got %T", after())
		}
		if m.mode == modeConfirm {
			t.Fatal("stale jump success must not open modeConfirm")
		}

		// Late error/fallback must also be ignored (no modeConfirm, no SelectMsg).
		errMsg, ok := staleMsg.(jumpResultMsg)
		if !ok {
			t.Fatalf("expected jumpResultMsg, got %T", staleMsg)
		}
		errMsg.err = mux.ErrPaneNotFound
		m, after = m.Update(errMsg)
		if after != nil {
			t.Fatalf("stale jump error must not emit cmd, got %T", after())
		}
		if m.mode == modeConfirm {
			t.Fatal("stale jump error must not open modeConfirm")
		}
		if _, ok := m.livePanes["block:abc-1"]; !ok {
			t.Fatal("stale jump error must not mutate livePanes")
		}
	})

	t.Run("esc cancels focus and ignores late success and fallback", func(t *testing.T) {
		var gotCtx context.Context
		m := makeModel(func(ctx context.Context, _ mux.PaneLocation) error {
			gotCtx = ctx
			return mux.ErrPaneNotFound
		})
		var cmd tea.Cmd
		m, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if cmd == nil || !m.jumpPending {
			t.Fatal("expected pending jump cmd")
		}
		var escCmd tea.Cmd
		m, escCmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
		if escCmd != nil {
			t.Fatalf("Esc while jump is pending should cancel internally, got cmd=%T", escCmd())
		}
		if m.jumpPending {
			t.Fatal("expected Esc to clear jumpPending")
		}
		staleErr := cmd()
		if gotCtx == nil || !errors.Is(gotCtx.Err(), context.Canceled) {
			t.Fatalf("expected Focus context to be cancelled on Esc, got err=%v", gotCtx.Err())
		}

		// Late error/fallback must be ignored.
		var after tea.Cmd
		m, after = m.Update(staleErr)
		if after != nil {
			t.Fatalf("stale jump error after Esc must not emit cmd, got %T", after())
		}
		if m.mode == modeConfirm {
			t.Fatal("stale jump error after Esc must not open modeConfirm")
		}

		// Late success must also be ignored.
		okMsg, ok := staleErr.(jumpResultMsg)
		if !ok {
			t.Fatalf("expected jumpResultMsg, got %T", staleErr)
		}
		okMsg.err = nil
		m, after = m.Update(okMsg)
		if after != nil {
			t.Fatalf("stale jump success after Esc must not emit cmd, got %T", after())
		}
	})
}

func TestInlineYubiKeyUnlock_RetryEscAndMaxOneAttemptPerStore(t *testing.T) {
	if !IsAsyncMsg(yubikey.PromptMsg{}) || !IsAsyncMsg(yubikey.EventMsg{}) || !IsAsyncMsg(yubikey.DoneMsg{}) {
		t.Fatal("IsAsyncMsg must recognize yubikey.{PromptMsg,EventMsg,DoneMsg}")
	}

	// 1. StoreLockedError triggers inline YubiKey modal once per store and delivers result.
	var calls atomic.Int32
	m := New(Config{
		Theme:              tui.DefaultTheme(),
		ProfileName:        "work",
		CurrentCWD:         "/work/billing",
		Standalone:         true,
		AvailableHarnesses: []string{"claude"},
		DefaultHarness:     "claude",
		LoadSessions: func(context.Context) conversation.ListResult {
			return conversation.ListResult{Sessions: sampleSessions(), ScannedProviders: 1}
		},
		AskFunc: func(ctx context.Context, _, _ string, _ []conversation.Session, _ bool) (agentquery.AskResult, error) {
			n := calls.Add(1)
			if n == 1 {
				return agentquery.AskResult{}, fmt.Errorf(`secret store "gw" is locked: %w`, secrets.ErrNoTTYPrompt)
			}
			if ui, ok := secrets.ClientUIFromContext(ctx); !ok || ui == nil {
				return agentquery.AskResult{}, errors.New("expected ClientUI in unlock ctx")
			}
			return agentquery.AskResult{Text: "unlocked ok"}, nil
		},
		Width:  100,
		Height: 24,
	})
	m = pumpCmd(m, m.EnsureLoaded())
	m, _ = m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	m, _ = m.Update(tea.KeyPressMsg{Code: 'h', Text: "h"})
	m, _ = m.Update(tea.KeyPressMsg{Code: 'i', Text: "i"})
	m, askCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	// Run askCmd (skipping spinTickMsg).
	var doneMsg tea.Msg
	if batch, ok := askCmd().(tea.BatchMsg); ok {
		for _, c := range batch {
			if c == nil {
				continue
			}
			if msg := c(); msg != nil {
				if _, isAsk := msg.(askDoneMsg); isAsk {
					doneMsg = msg
				}
			}
		}
	}
	var ykCmd tea.Cmd
	m, ykCmd = m.Update(doneMsg)
	if !m.HasActiveYubiKeyModal() {
		t.Fatal("expected inline YubiKey modal to activate on StoreLockedError")
	}
	ykDone := ykCmd()
	var afterYK tea.Cmd
	m, afterYK = m.Update(ykDone)
	if m.HasActiveYubiKeyModal() {
		t.Fatal("expected inline YubiKey modal to close after successful unlock")
	}
	m, _ = m.Update(afterYK())
	if !strings.Contains(m.askNotes, "unlocked ok") {
		t.Fatalf("expected ask result applied after unlock, got notes=%q err=%q", m.askNotes, m.errMsg)
	}

	// 2. Repeated locked error for the same store stops after 1 unlock attempt per submission.
	var repeatCalls atomic.Int32
	mCap := New(Config{
		Theme:              tui.DefaultTheme(),
		ProfileName:        "work",
		CurrentCWD:         "/work/billing",
		Standalone:         true,
		AvailableHarnesses: []string{"claude"},
		DefaultHarness:     "claude",
		LoadSessions: func(context.Context) conversation.ListResult {
			return conversation.ListResult{Sessions: sampleSessions(), ScannedProviders: 1}
		},
		AskFunc: func(context.Context, string, string, []conversation.Session, bool) (agentquery.AskResult, error) {
			repeatCalls.Add(1)
			return agentquery.AskResult{}, fmt.Errorf(`secret store "gw" is locked: %w`, secrets.ErrNoTTYPrompt)
		},
		Width:  100,
		Height: 24,
	})
	mCap = pumpCmd(mCap, mCap.EnsureLoaded())
	mCap, _ = mCap.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	mCap, _ = mCap.Update(tea.KeyPressMsg{Code: 'q', Text: "q"})
	mCap, askCmd = mCap.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if batch, ok := askCmd().(tea.BatchMsg); ok {
		for _, c := range batch {
			if c == nil {
				continue
			}
			if msg := c(); msg != nil {
				if _, isAsk := msg.(askDoneMsg); isAsk {
					doneMsg = msg
				}
			}
		}
	}
	mCap, ykCmd = mCap.Update(doneMsg)
	mCap, afterYK = mCap.Update(ykCmd())
	mCap, afterYK2 := mCap.Update(afterYK())
	if afterYK2 != nil || mCap.HasActiveYubiKeyModal() {
		t.Fatal("must not loop infinitely on repeated StoreLockedError for same store")
	}
	if repeatCalls.Load() != 2 {
		t.Fatalf("expected 1 initial + 1 unlock attempt (2 total), got %d", repeatCalls.Load())
	}

	// 3. Unplugged error enters SetRetryError strictly after DoneMsg; r retries; Esc dismisses.
	var unpCalls atomic.Int32
	mUnp := New(Config{
		Theme:              tui.DefaultTheme(),
		ProfileName:        "work",
		CurrentCWD:         "/work/billing",
		Standalone:         true,
		AvailableHarnesses: []string{"claude"},
		DefaultHarness:     "claude",
		LoadSessions: func(context.Context) conversation.ListResult {
			return conversation.ListResult{Sessions: sampleSessions(), ScannedProviders: 1}
		},
		AskFunc: func(context.Context, string, string, []conversation.Session, bool) (agentquery.AskResult, error) {
			n := unpCalls.Add(1)
			if n <= 2 {
				return agentquery.AskResult{}, errors.New("yubikey not found: please insert token")
			}
			return agentquery.AskResult{Text: "retried ok"}, nil
		},
		Width:  100,
		Height: 24,
	})
	mUnp = pumpCmd(mUnp, mUnp.EnsureLoaded())
	mUnp, _ = mUnp.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	mUnp, _ = mUnp.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	mUnp, askCmd = mUnp.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if batch, ok := askCmd().(tea.BatchMsg); ok {
		for _, c := range batch {
			if c == nil {
				continue
			}
			if msg := c(); msg != nil {
				if _, isAsk := msg.(askDoneMsg); isAsk {
					doneMsg = msg
				}
			}
		}
	}
	mUnp, ykCmd = mUnp.Update(doneMsg)
	mUnp, _ = mUnp.Update(ykCmd())
	if !mUnp.HasActiveYubiKeyModal() || !mUnp.ykModal.HasRetryError() {
		t.Fatal("expected modal retry error state after DoneMsg with unplugged error")
	}
	if !strings.Contains(tui.StripANSI(mUnp.View()), "r:retry") {
		t.Fatalf("expected r:retry hint in modal view:\n%s", tui.StripANSI(mUnp.View()))
	}
	// Retry with 'r' succeeds.
	mUnp, ykCmd = mUnp.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	mUnp, afterYK = mUnp.Update(ykCmd())
	mUnp, _ = mUnp.Update(afterYK())
	if mUnp.HasActiveYubiKeyModal() || !strings.Contains(mUnp.askNotes, "retried ok") {
		t.Fatalf("expected retry success, modal=%v notes=%q err=%q", mUnp.HasActiveYubiKeyModal(), mUnp.askNotes, mUnp.errMsg)
	}

	// CancelAndDrainYubiKey safely clears active state.
	mUnp.ykVisible = true
	mUnp.CancelAndDrainYubiKey()
	if mUnp.HasActiveYubiKeyModal() {
		t.Fatal("CancelAndDrainYubiKey must clear active modal state")
	}
}

func TestInlineYubiKeyUnlock_PreservesAirGapConsent(t *testing.T) {
	var (
		mu          sync.Mutex
		seenConsent []bool
	)
	m := New(Config{
		Theme:              tui.DefaultTheme(),
		ProfileName:        "work",
		CurrentCWD:         "/work/billing",
		Standalone:         true,
		AvailableHarnesses: []string{"claude"},
		DefaultHarness:     "claude",
		LoadSessions: func(context.Context) conversation.ListResult {
			return conversation.ListResult{Sessions: sampleSessions(), ScannedProviders: 1}
		},
		AskFunc: func(ctx context.Context, _, _ string, _ []conversation.Session, airGapConsented bool) (agentquery.AskResult, error) {
			mu.Lock()
			seenConsent = append(seenConsent, airGapConsented)
			callNum := len(seenConsent)
			mu.Unlock()
			switch callNum {
			case 1:
				if airGapConsented {
					return agentquery.AskResult{}, errors.New("expected first call without air-gap consent")
				}
				return agentquery.AskResult{
					NeedsAirGapConsent: true,
					AirGapTarget:       "api.anthropic.com",
				}, nil
			case 2:
				if !airGapConsented {
					return agentquery.AskResult{}, errors.New("expected second call with air-gap consent")
				}
				return agentquery.AskResult{}, fmt.Errorf(`secret store "gw" is locked: %w`, secrets.ErrNoTTYPrompt)
			default:
				if !airGapConsented {
					return agentquery.AskResult{
						NeedsAirGapConsent: true,
						AirGapTarget:       "api.anthropic.com",
					}, nil
				}
				if ui, ok := secrets.ClientUIFromContext(ctx); !ok || ui == nil {
					return agentquery.AskResult{}, errors.New("expected ClientUI in unlock ctx")
				}
				return agentquery.AskResult{Text: "unlocked with consent"}, nil
			}
		},
		Width:  100,
		Height: 24,
	})
	m = pumpCmd(m, m.EnsureLoaded())

	// 1. Submit query -> requests air-gap consent.
	m, _ = m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	m.askInput.SetValue("billing")
	m, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = pumpAskCmd(m, cmd)
	if m.mode != modeAirGapConfirm || m.airGapTarget != "api.anthropic.com" {
		t.Fatalf("expected modeAirGapConfirm for api.anthropic.com, got mode=%v target=%q", m.mode, m.airGapTarget)
	}

	// 2. Grant one-shot network consent with 'y' -> AskFunc returns StoreLockedError.
	m, askCmd := m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	var doneMsg tea.Msg
	if batch, ok := askCmd().(tea.BatchMsg); ok {
		for _, c := range batch {
			if c == nil {
				continue
			}
			if msg := c(); msg != nil {
				if _, isAsk := msg.(askDoneMsg); isAsk {
					doneMsg = msg
				}
			}
		}
	}
	var ykCmd tea.Cmd
	m, ykCmd = m.Update(doneMsg)
	if !m.HasActiveYubiKeyModal() {
		t.Fatal("expected inline YubiKey modal to activate on StoreLockedError")
	}

	// 3. Complete unlock -> retried AskFunc must keep airGapConsented=true and succeed.
	ykDone := ykCmd()
	var afterYK tea.Cmd
	m, afterYK = m.Update(ykDone)
	if m.HasActiveYubiKeyModal() {
		t.Fatal("expected inline YubiKey modal to close after successful unlock")
	}
	m, _ = m.Update(afterYK())
	if m.mode == modeAirGapConfirm {
		t.Fatal("expected no second air-gap consent prompt after unlock retry")
	}
	if !strings.Contains(m.askNotes, "unlocked with consent") {
		t.Fatalf("expected ask result applied after unlock, got notes=%q err=%q", m.askNotes, m.errMsg)
	}
	if m.airGapConsent {
		t.Fatal("expected airGapConsent cleared after submission completes")
	}

	mu.Lock()
	got := slices.Clone(seenConsent)
	mu.Unlock()
	want := []bool{false, true, true}
	if !slices.Equal(got, want) {
		t.Fatalf("seenConsent = %v, want %v", got, want)
	}
}

func TestConvSearch_WhenLiveAndClearFilters(t *testing.T) {
	loc := time.FixedZone("UTC+8", 8*3600)
	now := time.Date(2026, 12, 21, 15, 0, 0, 0, loc)
	todayTime := time.Date(2026, 12, 21, 9, 0, 0, 0, loc)
	yestTime := time.Date(2026, 12, 20, 23, 0, 0, 0, loc)
	weekTime := time.Date(2026, 12, 16, 10, 0, 0, 0, loc)
	monthTime := time.Date(2026, 12, 1, 10, 0, 0, 0, loc)
	oldTime := time.Date(2026, 10, 1, 10, 0, 0, 0, loc)

	if !matchesWhenFilter(todayTime, now, whenToday) || matchesWhenFilter(yestTime, now, whenToday) {
		t.Fatal("whenToday calendar bucket mismatch")
	}
	if !matchesWhenFilter(yestTime, now, whenYesterday) || matchesWhenFilter(todayTime, now, whenYesterday) {
		t.Fatal("whenYesterday calendar bucket mismatch")
	}
	if !matchesWhenFilter(weekTime, now, whenWeek) || matchesWhenFilter(monthTime, now, whenWeek) {
		t.Fatal("whenWeek calendar bucket mismatch")
	}
	if !matchesWhenFilter(monthTime, now, whenMonth) || matchesWhenFilter(oldTime, now, whenMonth) {
		t.Fatal("whenMonth calendar bucket mismatch")
	}
	if matchesWhenFilter(time.Time{}, now, whenToday) {
		t.Fatal("zero UpdatedAt should not match whenToday")
	}

	realNow := time.Now()
	todayStart := time.Date(realNow.Year(), realNow.Month(), realNow.Day(), 0, 0, 0, 0, realNow.Location())
	m := New(Config{
		Theme:       tui.NewTheme(tui.ThemeOptions{}),
		ProfileName: "default",
		CurrentCWD:  "/work/app",
		Standalone:  true,
		Width:       100,
		Height:      24,
		LoadSessions: func(_ context.Context) conversation.ListResult {
			return conversation.ListResult{
				Sessions: []conversation.Session{
					{Harness: "claude", SessionID: "s-today", Workspace: "/work/app", Title: "Today live chat", UpdatedAt: todayStart.Add(time.Minute)},
					{Harness: "claude", SessionID: "s-closed-same-folder", Workspace: "/work/app", Title: "Closed same-folder claude chat", UpdatedAt: todayStart.Add(-2 * time.Hour)},
					{Harness: "claude", SessionID: "s-dead-peer", Workspace: "/work/app", Title: "Dead PID claude chat", UpdatedAt: todayStart.Add(-3 * time.Hour)},
					{Harness: "agy", SessionID: "s-yest", Workspace: "/work/app", Title: "Yesterday chat", UpdatedAt: todayStart.Add(-time.Hour)},
				},
				ScannedProviders: 1,
			}
		},
		DiscoverPeers: func() ([]sessionctl.Meta, error) {
			return []sessionctl.Meta{
				{PID: 4242, Profile: "default", Harness: "claude", ProjectRoot: "/work/app", HarnessSessionID: "s-today"},
				{PID: 9999, Profile: "default", Harness: "claude", ProjectRoot: "/work/app", HarnessSessionID: "s-dead-peer"},
			}, nil
		},
	})
	m.verifyLiveFn = func(meta sessionctl.Meta) bool { return meta.PID == 4242 }
	m, initCmd := m.Update(m.Init()())
	if initCmd != nil {
		m, _ = m.Update(initCmd())
	}

	// Toggle 's' for live-only: must keep ONLY exact live session s-today,
	// excluding closed same-folder/same-harness chat and dead-PID peer.
	m, _ = m.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
	if !m.liveOnly || m.filteredSessionCount != 1 || m.rows[0].entry.SessionID != "s-today" {
		t.Fatalf("expected liveOnly=true and only exact live chat s-today, got liveOnly=%v count=%d rows=%+v", m.liveOnly, m.filteredSessionCount, m.rows)
	}
	plainLive := tui.StripANSI(zone.Scan(m.View()))
	if !strings.Contains(plainLive, "Filtered conversations") || !strings.Contains(plainLive, "● Live") || !strings.Contains(plainLive, "c:clear") {
		t.Fatalf("expected Filtered conversations header, ● Live tag, and c:clear hint:\n%s", plainLive)
	}

	// Pressing Esc while Live filter is active must clear it instead of closing standalone Launchpad.
	m, escCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if escCmd != nil || m.liveOnly || m.filteredSessionCount != 4 {
		t.Fatalf("expected Esc to clear liveOnly without closing, got cmd=%v liveOnly=%v count=%d", escCmd != nil, m.liveOnly, m.filteredSessionCount)
	}

	// Cycle 't' -> Today -> Yesterday.
	m, _ = m.Update(tea.KeyPressMsg{Code: 't', Text: "t"})
	if m.whenFilter != whenToday || m.filteredSessionCount != 1 {
		t.Fatalf("expected whenToday with 1 chat, got when=%v count=%d", m.whenFilter, m.filteredSessionCount)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: 't', Text: "t"})
	if m.whenFilter != whenYesterday || m.filteredSessionCount != 3 {
		t.Fatalf("expected whenYesterday with 3 chats, got when=%v count=%d", m.whenFilter, m.filteredSessionCount)
	}
	plainYest := tui.StripANSI(zone.Scan(m.View()))
	if !strings.Contains(plainYest, "Yesterday") {
		t.Fatalf("expected Yesterday tag in filtered view:\n%s", plainYest)
	}

	// Pressing Esc while When filter is active must clear it before closing.
	m, escWhenCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if escWhenCmd != nil || m.whenFilter != whenAny || m.filteredSessionCount != 4 {
		t.Fatalf("expected Esc to clear whenFilter without closing, got cmd=%v when=%v count=%d", escWhenCmd != nil, m.whenFilter, m.filteredSessionCount)
	}
	// A subsequent Esc with no active filters closes cleanly.
	_, closeCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if closeCmd == nil {
		t.Fatal("expected Esc with no active filters to emit CloseMsg")
	}

	// Clear with 'c' works too.
	m, _ = m.Update(tea.KeyPressMsg{Code: 't', Text: "t"})
	m, _ = m.Update(tea.KeyPressMsg{Code: 'c', Text: "c"})
	if m.liveOnly || m.whenFilter != whenAny || m.filteredSessionCount != 4 {
		t.Fatalf("expected 'c' to clear filters and restore 4 chats, got liveOnly=%v when=%v count=%d", m.liveOnly, m.whenFilter, m.filteredSessionCount)
	}

	// Verify '?' modeAsk auto-wraps long user question across full width while keeping
	// Recent conversations + attached filter strip cleanly underneath at all 4 tiers.
	m.cfg.ShowNewRow = true
	m.cfg.AskFunc = func(_ context.Context, _, _ string, _ []conversation.Session, _ bool) (agentquery.AskResult, error) {
		return agentquery.AskResult{
			Matches: []agentquery.ConversationMatch{{Harness: "claude", SessionID: "s-today", Reason: "matched live chat"}},
		}, nil
	}
	m.rebuildList()
	m.setCursor(0)
	if !m.hasPinnedNewRow() || m.cursor != 0 {
		t.Fatalf("expected Row 0 active before ?, hasPinned=%v cursor=%d", m.hasPinnedNewRow(), m.cursor)
	}

	// Submitting empty '?' prompt must restore Row 0 (+ Start new conversation) and cursor 0!
	m, _ = m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	if m.hasPinnedNewRow() {
		t.Fatal("expected Row 0 hidden in modeAsk")
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.mode != modeList || !m.hasPinnedNewRow() || m.cursor != 0 {
		t.Fatalf("expected empty Enter in modeAsk to restore Row 0 and cursor=0, got mode=%v hasPinned=%v cursor=%d", m.mode, m.hasPinnedNewRow(), m.cursor)
	}

	m, _ = m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	m.askInput.SetValue("where did we discuss fixing the permchat blank line and yubikey modal footer hint across profiles?")
	for _, sz := range [][2]int{{40, 12}, {80, 24}, {120, 34}, {180, 45}} {
		m.SetSize(sz[0], sz[1])
		plain := tui.StripANSI(zone.Scan(m.View()))
		lines := strings.Split(plain, "\n")
		if len(lines) > sz[1] {
			t.Fatalf("modeAsk at %dx%d overflowed height: %d > %d", sz[0], sz[1], len(lines), sz[1])
		}
		for ln, l := range lines {
			if lipgloss.Width(l) > sz[0] {
				t.Fatalf("modeAsk at %dx%d line %d overflowed width (%d > %d): %q", sz[0], sz[1], ln, lipgloss.Width(l), sz[0], l)
			}
		}
		if strings.Contains(plain, "+ Start new conversation") {
			t.Fatalf("modeAsk at %dx%d must hide '+ Start new conversation':\n%s", sz[0], sz[1], plain)
		}
		if strings.Contains(plain, "│ ╭─") {
			t.Fatalf("modeAsk at %dx%d must not emit nested rounded borders:\n%s", sz[0], sz[1], plain)
		}
		divIdx, _ := findLineContaining(plain, "─ Recent")
		if divIdx < 0 {
			t.Fatalf("modeAsk at %dx%d must keep '─ Recent' divider visible:\n%s", sz[0], sz[1], plain)
		}
		if sz[0] >= 80 && (!strings.Contains(plain, "yubikey modal") || !strings.Contains(plain, "footer hint across profiles?")) {
			t.Fatalf("modeAsk at %dx%d expected wrapped full-width prompt text:\n%s", sz[0], sz[1], plain)
		}
	}

	// Verify native textarea cursor tracks ←, Backspace, and Delete in modeAsk.
	m.SetSize(80, 24)
	m.askInput.SetValue("abcdef")
	m.askInput.CursorEnd()
	for range 3 {
		m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
	}
	if col := m.askInput.Column(); col != 3 {
		t.Fatalf("expected textarea cursor column 3 after 3x Left, got %d", col)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	if got := m.askInput.Value(); got != "abdef" || m.askInput.Column() != 2 {
		t.Fatalf("expected value 'abdef' col 2 after Backspace, got %q col %d", got, m.askInput.Column())
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDelete})
	if got := m.askInput.Value(); got != "abef" || m.askInput.Column() != 2 {
		t.Fatalf("expected value 'abef' col 2 after Delete, got %q col %d", got, m.askInput.Column())
	}

	// Verify completed '?' search summary remains visible alongside '+ Start new conversation'.
	m.askInput.SetValue("live chat query")
	m, askCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if askCmd == nil {
		t.Fatal("expected AskFunc cmd on non-empty Enter")
	}
	m = pumpCmd(m, askCmd)
	plainDone := tui.StripANSI(zone.Scan(m.View()))
	if !strings.Contains(plainDone, "+ Start new conversation") {
		t.Fatalf("expected '+ Start new conversation' restored after search completion:\n%s", plainDone)
	}
	if !strings.Contains(plainDone, "? live chat query  (1 match)") || !strings.Contains(plainDone, "Esc:clear") {
		t.Fatalf("expected completed search summary and Esc:clear visible alongside Row 0:\n%s", plainDone)
	}
}
