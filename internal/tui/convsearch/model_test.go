package convsearch

import (
	"context"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	zone "github.com/lrstanley/bubblezone/v2"

	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/transcript"
	"github.com/jskswamy/aide/internal/tui"
)

var sgrColorRE = regexp.MustCompile(`\x1b\[[0-9;]*(?:3[0-9]|4[0-9]|9[0-7]|10[0-7])m`)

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

func sampleSessions() []transcript.SessionEntry {
	now := time.Now()
	return []transcript.SessionEntry{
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

func TestConvSearch_Gear0FilterAndAsyncOpenCodeMerge(t *testing.T) {
	now := time.Now()
	m := New(Config{
		Theme:       tui.NewTheme(tui.ThemeOptions{}),
		ProfileName: "work",
		CurrentCWD:  "/work/billing",
		HomeDir:     "/home/alice",
		Standalone:  true,
		LoadLocal: func(_ context.Context) transcript.ListResult {
			return transcript.ListResult{
				Sessions:         sampleSessions(),
				ScannedHarnesses: 2,
				SkippedHarnesses: map[string]string{"agy": "default profile only"},
				Truncated:        true,
			}
		},
		LoadOpenCode: func(_ context.Context) ([]transcript.SessionEntry, error) {
			return []transcript.SessionEntry{
				{
					Harness:   "opencode",
					SessionID: "ses_abc123",
					Workspace: "/work/gateway",
					Title:     "OpenCode rate limiter refactor",
					UpdatedAt: now.Add(-5 * time.Minute),
				},
			}, nil
		},
	})

	loadCmd := m.EnsureLoaded()
	if !m.Loaded() || !m.localPending || !m.openCodePending {
		t.Fatal("expected loaded with pending local + OpenCode hydration")
	}
	if loadCmd == nil {
		t.Fatal("expected non-nil load cmd")
	}
	batch, ok := loadCmd().(tea.BatchMsg)
	if !ok || len(batch) != 2 {
		t.Fatalf("expected 2-cmd tea.BatchMsg (local + opencode), got %T", loadCmd())
	}
	// Deliver local scan result first.
	m, _ = m.Update(batch[0]())
	if m.localPending {
		t.Fatal("expected localPending=false after local scan completes")
	}
	if !strings.Contains(m.View(), "skipped agy: default profile only") {
		t.Fatalf("expected skipped agy provenance badge:\n%s", m.View())
	}
	if !strings.Contains(m.View(), "capped at 2000") {
		t.Fatalf("expected truncation badge:\n%s", m.View())
	}

	// Execute async OpenCode merge.
	m, _ = m.Update(batch[1]())
	if m.openCodePending {
		t.Fatal("expected openCodePending=false after merge")
	}
	if len(m.allSessions) != 3 {
		t.Fatalf("expected 3 merged sessions, got %d", len(m.allSessions))
	}

	// Filter with '/' for "PKCE".
	m, _ = m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	if !m.IsCapturingInput() {
		t.Fatal("expected IsCapturingInput true in modeFilter")
	}
	for _, r := range "PKCE" {
		m, _ = m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.IsCapturingInput() {
		t.Fatal("expected IsCapturingInput false after Enter exits filter")
	}
	items := m.list.Items()
	if len(items) != 1 || items[0].ID != "codex\x00sess-codex-2" {
		t.Fatalf("expected 1 filtered item (codex PKCE), got %+v", items)
	}

	// Esc clears filter.
	if !m.HandleEsc() {
		t.Fatal("expected Esc to clear active filter")
	}
	if len(m.list.Items()) != 3 {
		t.Fatalf("expected all 3 items restored after clearing filter, got %d", len(m.list.Items()))
	}
}

func TestConvSearch_Gear1RankingAndPeerCollisionConfirm(t *testing.T) {
	m := New(Config{
		Theme:       tui.NewTheme(tui.ThemeOptions{}),
		ProfileName: "work",
		CurrentCWD:  "/work/billing",
		HomeDir:     "/home/alice",
		Harness:     "claude",
		Standalone:  true,
		LoadLocal: func(_ context.Context) transcript.ListResult {
			return transcript.ListResult{
				Sessions:         sampleSessions(),
				ScannedHarnesses: 2,
			}
		},
		DiscoverPeers: func() ([]sessionctl.Meta, error) {
			return []sessionctl.Meta{
				{PID: 4242, Profile: "work", Harness: "codex", ProjectRoot: "/work/auth", HarnessSessionID: "sess-codex-2"},
			}, nil
		},
		AskFunc: func(_ context.Context, _ string, _ []transcript.SessionEntry, _ bool) (agentquery.AskResult, error) {
			return agentquery.AskResult{
				Matches: []agentquery.ConversationMatch{
					{Harness: "codex", SessionID: "sess-codex-2", Reason: "OAuth PKCE migration"},
				},
				Diag: &agentquery.HelperDiag{Harness: "claude", ExitCode: 0, Duration: 90 * time.Millisecond},
			}, nil
		},
	})
	m = pumpCmd(m, m.EnsureLoaded())

	// Press '?' -> type query -> Enter.
	m, _ = m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	if !m.IsCapturingInput() {
		t.Fatal("expected IsCapturingInput true in modeAsk")
	}
	m.askInput.SetValue("where did I migrate oauth?")
	m, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.InFlight() || cmd == nil {
		t.Fatal("expected in-flight Gear 1 ask")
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
	if len(m.list.Items()) < 1 || m.list.Items()[0].ID != "codex\x00sess-codex-2" {
		t.Fatalf("expected ranked codex session hoisted to top, got %+v", m.list.Items())
	}

	// Press Enter -> opens confirmation panel with live peer collision warning & cross-dir note.
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.mode != modeConfirm {
		t.Fatalf("expected modeConfirm, got %v", m.mode)
	}
	view := zone.Scan(m.View())
	if !strings.Contains(view, "Live peer collision: PID 4242") {
		t.Fatalf("expected live peer collision warning in confirm view:\n%s", view)
	}
	if !strings.Contains(view, "Cross-directory") {
		t.Fatalf("expected Cross-directory warning in confirm view:\n%s", view)
	}

	// Press Enter -> emits SelectMsg with SameDir=false.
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
}

func TestConvSearch_InitCancelAndValidation(t *testing.T) {
	// 1. Init() via BubbleTea value-receiver pattern populates live model and merges OpenCode.
	m := New(Config{
		Theme:       tui.NewTheme(tui.ThemeOptions{}),
		ProfileName: "work",
		CurrentCWD:  "/work/billing",
		LoadLocal: func(_ context.Context) transcript.ListResult {
			return transcript.ListResult{
				Sessions: []transcript.SessionEntry{
					{Harness: "claude", SessionID: "../bad-id", Workspace: "/work/a", Title: "Bad ID"},
					{Harness: "agy", SessionID: "12345678-1234-1234-1234-1234567890ab", Workspace: "/work/b", Title: "Ineligible Agy"},
				},
				ScannedHarnesses: 2,
			}
		},
		LoadOpenCode: func(_ context.Context) ([]transcript.SessionEntry, error) {
			return []transcript.SessionEntry{{Harness: "opencode", SessionID: "ses_ok1", Workspace: "/work/c", Title: "OC"}}, nil
		},
	})
	initCmd := m.Init()
	if initCmd == nil {
		t.Fatal("expected non-nil Init cmd")
	}
	m, loadCmd := m.Update(initCmd())
	if !m.Loaded() || !m.localPending || !m.openCodePending || loadCmd == nil {
		t.Fatalf("expected live model scheduled via Init()->Update(): loaded=%v localPending=%v ocPending=%v", m.Loaded(), m.localPending, m.openCodePending)
	}
	batch, ok := loadCmd().(tea.BatchMsg)
	if !ok || len(batch) != 2 {
		t.Fatalf("expected 2-cmd batch from Init->EnsureLoaded, got %T", loadCmd())
	}
	m, _ = m.Update(batch[0]())

	// Cancel drops stale OpenCode result.
	staleOC := batch[1]()
	m.Cancel()
	m, _ = m.Update(staleOC)
	if len(m.allSessions) != 2 {
		t.Fatalf("expected stale OpenCode msg dropped after Cancel(), got %d sessions", len(m.allSessions))
	}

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

func TestConvSearch_FourTierWidthsAndNoColor(t *testing.T) {
	tiers := [][2]int{
		{40, 12},
		{80, 24},
		{120, 34},
		{180, 45},
	}
	for _, noColor := range []bool{false, true} {
		for _, sz := range tiers {
			nc := noColor
			m := New(Config{
				Theme:       tui.NewTheme(tui.ThemeOptions{NoColor: &nc}),
				ProfileName: "work",
				CurrentCWD:  "/work/billing",
				HomeDir:     "/home/alice",
				Standalone:  true,
				Width:       sz[0],
				Height:      sz[1],
				LoadLocal: func(_ context.Context) transcript.ListResult {
					return transcript.ListResult{
						Sessions:         sampleSessions(),
						ScannedHarnesses: 2,
						SkippedHarnesses: map[string]string{"agy": "default profile only"},
					}
				},
			})
			m = pumpCmd(m, m.EnsureLoaded())
			view := zone.Scan(m.View())
			if noColor && sgrColorRE.MatchString(view) {
				t.Errorf("NO_COLOR=1 view at %dx%d emitted SGR color: %q", sz[0], sz[1], view)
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
		}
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
		LoadLocal: func(ctx context.Context) transcript.ListResult {
			loadCalled.Store(true)
			close(started)
			if ctx.Done() == nil {
				// Synchronous context.Background() bug: return quickly so test fails cleanly.
				return transcript.ListResult{Sessions: sampleSessions(), ScannedHarnesses: 1}
			}
			<-ctx.Done()
			ctxCancelled.Store(true)
			return transcript.ListResult{Sessions: sampleSessions(), ScannedHarnesses: 1}
		},
	})

	cmd := m.EnsureLoaded()
	if loadCalled.Load() {
		t.Fatal("EnsureLoaded ran LoadLocal synchronously on the UI thread instead of returning an async tea.Cmd")
	}
	if cmd == nil {
		t.Fatal("expected EnsureLoaded to return non-nil async tea.Cmd")
	}
	if !strings.Contains(m.View(), "local: loading") {
		t.Fatalf("expected 'local: loading' provenance while scan is pending:\n%s", m.View())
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
		LoadLocal: func(_ context.Context) transcript.ListResult {
			return transcript.ListResult{Sessions: sampleSessions(), ScannedHarnesses: 2}
		},
		AskFunc: func(_ context.Context, _ string, entries []transcript.SessionEntry, _ bool) (agentquery.AskResult, error) {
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
		LoadLocal: func(ctx context.Context) transcript.ListResult {
			calls++
			if calls == 1 {
				// Simulate slow scan cancelled when user switches to Settings.
				<-ctx.Done()
				return transcript.ListResult{}
			}
			return transcript.ListResult{Sessions: sampleSessions(), ScannedHarnesses: 2}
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
