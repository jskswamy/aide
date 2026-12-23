package permchat

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	zone "github.com/lrstanley/bubblezone/v2"

	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/yubikey"
)

var (
	sgrColorRE = regexp.MustCompile(`\x1b\[[0-9;]*(?:3[0-9]|4[0-9]|9[0-7]|10[0-7])m`)
	ansiAllRE  = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)
)

func testConfig() *config.Config {
	return &config.Config{
		NeverAllow: []string{"~/.ssh", "~/.aws"},
		Contexts: map[string]config.Context{
			"work": {
				Agent: "claude",
				Sandbox: &config.SandboxRef{
					ProfileName: "strict-work",
				},
			},
		},
		Sandboxes: map[string]config.SandboxPolicy{
			"strict-work": {
				Network: &config.NetworkPolicy{Mode: "outbound"},
			},
		},
	}
}

func TestPermchat_ZeroLLMChipsStageWithoutSession(t *testing.T) {
	m := New(Config{
		Theme:       tui.NewTheme(tui.ThemeOptions{}),
		ProfileName: "work",
		Harness:     "claude",
		Config:      testConfig(),
		PathVars:    session.PathVars{Home: "/home/alice", ProjectRoot: "/work/app"},
		LockScope:   false,
		DetectedSuggestions: []SuggestionChip{
			{ID: "c1", Kind: session.ProposalKindCapability, Value: "go", Source: "detected"},
			{ID: "c2", Kind: session.ProposalKindWritable, Value: "/tmp/out", Source: "eperm"},
			{ID: "c3", Kind: session.ProposalKindReadable, Value: "~/.ssh", Source: "eperm"},
		},
	})

	// Without AskFunc/Session, New starts on checklist mode so user can immediately stage zero-LLM chips.
	if m.IsCapturingInput() {
		t.Fatalf("expected checklist focus (not capturing input) when LLM unavailable and chips present")
	}
	if len(m.validated.Items) != 3 {
		t.Fatalf("expected 3 validated items, got %d", len(m.validated.Items))
	}

	// go is SelectableChecked -> pre-selected; /tmp/out is Writable (High Access) -> unchecked; ~/.ssh is Blocked.
	sel := m.SelectedItems()
	if len(sel) != 1 || sel[0].Kind != session.ProposalKindCapability || sel[0].Value != "go" {
		t.Fatalf("unexpected default selection: %+v", sel)
	}

	// Pressing Enter stages the selected chip.
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("expected ConfirmMsg cmd on Enter")
	}
	msg := cmd()
	cm, ok := msg.(ConfirmMsg)
	if !ok {
		t.Fatalf("expected ConfirmMsg, got %T", msg)
	}
	if len(cm.Result.Selected) != 1 || cm.Result.Selected[0].Value != "go" {
		t.Fatalf("unexpected ConfirmResult: %+v", cm.Result.Selected)
	}
}

func TestPermchat_ScopeCyclingAndPresetFork(t *testing.T) {
	m := New(Config{
		Theme:           tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:     "work",
		Harness:         "claude",
		Config:          testConfig(),
		PathVars:        session.PathVars{Home: "/home/alice", ProjectRoot: "/work/app"},
		DefaultScope:    session.ScopeSession,
		LockScope:       false,
		AllowPresetFork: false,
		DetectedSuggestions: []SuggestionChip{
			{ID: "r1", Kind: session.ProposalKindReadable, Value: "/opt/data", Source: "detected"},
		},
	})

	if m.Scope() != session.ScopeSession {
		t.Fatalf("expected ScopeSession, got %s", m.Scope())
	}
	if m.Validated().Items[0].Status != session.SelectableChecked {
		t.Fatalf("expected SelectableChecked in session scope, got %s", m.Validated().Items[0].Status)
	}

	// Press 's' -> ScopeProject
	m, _ = m.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
	if m.Scope() != session.ScopeProject {
		t.Fatalf("expected ScopeProject, got %s", m.Scope())
	}

	// Press 's' -> ScopeProfile (named preset + AllowPresetFork=false => Blocked!)
	m, _ = m.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
	if m.Scope() != session.ScopeProfile {
		t.Fatalf("expected ScopeProfile, got %s", m.Scope())
	}
	if m.Validated().Items[0].Status != session.Blocked {
		t.Fatalf("expected Blocked in profile scope with named preset and AllowPresetFork=false, got %s", m.Validated().Items[0].Status)
	}
	if len(m.SelectedItems()) != 0 {
		t.Fatalf("blocked item must not be selected")
	}
}

func TestPermchat_AirGapConsentAndDetailsDrawer(t *testing.T) {
	calls := 0
	m := New(Config{
		Theme:       tui.NewTheme(tui.ThemeOptions{}),
		ProfileName: "work",
		Harness:     "claude",
		Config:      testConfig(),
		PathVars:    session.PathVars{Home: "/home/alice", ProjectRoot: "/work/app"},
		AskFunc: func(_ context.Context, _ string, _ session.Scope, airGapConsented bool) (agentquery.AskResult, error) {
			calls++
			if !airGapConsented {
				return agentquery.AskResult{
					NeedsAirGapConsent: true,
					AirGapTarget:       "api.anthropic.com:443",
				}, nil
			}
			return agentquery.AskResult{
				Text: "Enable docker",
				Proposal: &session.SandboxProposal{
					Capabilities: []string{"docker"},
				},
				Diag: &agentquery.HelperDiag{
					Harness:    "claude",
					ExitCode:   0,
					Duration:   150 * time.Millisecond,
					ToolCalls:  []agentquery.ToolCallDiag{{Name: "propose_sandbox_permissions", Status: "ok"}},
					StderrTail: "ok",
				},
			}, nil
		},
	})

	if !m.IsCapturingInput() {
		t.Fatal("expected prompt input focused initially")
	}

	// Type prompt and press Enter.
	m.promptInput.SetValue("need docker")
	m, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.InFlight() || cmd == nil {
		t.Fatal("expected in-flight query")
	}
	// Execute batch commands to get askDoneMsg.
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
	if doneMsg == nil {
		t.Fatal("expected askDoneMsg from batch")
	}
	m, _ = m.Update(doneMsg)
	if m.mode != modeAirGapConfirm {
		t.Fatalf("expected modeAirGapConfirm, got %v", m.mode)
	}
	if !m.IsCapturingInput() {
		t.Fatal("expected IsCapturingInput true during air-gap consent")
	}

	// Press 'y' to consent and retry.
	m, cmd = m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	if !m.InFlight() || cmd == nil {
		t.Fatal("expected retry in-flight after 'y'")
	}
	doneMsg = nil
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
	if calls != 2 {
		t.Fatalf("expected 2 AskFunc calls, got %d", calls)
	}
	if m.mode != modeChecklist {
		t.Fatalf("expected modeChecklist after proposal, got %v", m.mode)
	}
	// docker is High Access -> unchecked by default.
	if len(m.Validated().Items) != 1 || m.Validated().Items[0].Status != session.SelectableUnchecked {
		t.Fatalf("expected docker SelectableUnchecked, got %+v", m.Validated().Items)
	}

	// Toggle 'd' details drawer and unwind with Esc.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	if !m.showDetails {
		t.Fatal("expected showDetails true after pressing d")
	}
	if !strings.Contains(m.View(), "Query Details (redacted)") {
		t.Fatalf("expected details drawer in view, got:\n%s", m.View())
	}
	if !m.HandleEsc() || m.showDetails {
		t.Fatal("expected first Esc to close details drawer")
	}
}

func TestPermchat_AirGapCancelAndStaleAskDoneIgnored(t *testing.T) {
	calls := 0
	m := New(Config{
		Theme:       tui.NewTheme(tui.ThemeOptions{}),
		ProfileName: "work",
		Harness:     "claude",
		Config:      testConfig(),
		PathVars:    session.PathVars{Home: "/home/alice", ProjectRoot: "/work/app"},
		AskFunc: func(_ context.Context, _ string, _ session.Scope, airGapConsented bool) (agentquery.AskResult, error) {
			calls++
			return agentquery.AskResult{
				NeedsAirGapConsent: !airGapConsented,
				AirGapTarget:       "api.anthropic.com:443",
			}, nil
		},
	})

	// Trigger air-gap consent prompt.
	m.promptInput.SetValue("check network")
	m, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	seq := m.askSeq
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
	if m.mode != modeAirGapConfirm {
		t.Fatalf("expected modeAirGapConfirm, got %v", m.mode)
	}

	// Press 'n' to reject air-gap consent: clears pendingPrompt, makes no second call.
	m, cmd = m.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	if cmd != nil {
		t.Fatalf("expected nil cmd on air-gap cancel")
	}
	if m.pendingPrompt != "" || m.airGapConsent || m.mode != modePrompt {
		t.Fatalf("expected clean state after 'n', got pending=%q consent=%v mode=%v", m.pendingPrompt, m.airGapConsent, m.mode)
	}
	if calls != 1 {
		t.Fatalf("expected 1 call total, got %d", calls)
	}

	// Start a new ask, cancel with Esc, then deliver a stale askDoneMsg with the old seq.
	m.promptInput.SetValue("another query")
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	staleSeq := m.askSeq
	if staleSeq <= seq {
		t.Fatalf("expected askSeq to advance")
	}
	if !m.HandleEsc() {
		t.Fatal("expected Esc to cancel in-flight query")
	}
	if m.InFlight() || m.infoMsg != "Query cancelled" {
		t.Fatalf("expected cancelled state, got inFlight=%v info=%q", m.InFlight(), m.infoMsg)
	}
	// Stale askDoneMsg from cancelled goroutine must be ignored.
	m, _ = m.Update(askDoneMsg{chatID: m.chatID, seq: staleSeq, err: context.Canceled})
	if m.errMsg != "" || m.infoMsg != "Query cancelled" {
		t.Fatalf("stale askDoneMsg overwrote cancelled state: err=%q info=%q", m.errMsg, m.infoMsg)
	}

	// Late askDoneMsg from a previous chat instance with matching seq=1 must be ignored.
	reloaded := New(Config{
		Theme:       tui.NewTheme(tui.ThemeOptions{}),
		ProfileName: "personal",
		Harness:     "claude",
		Config:      testConfig(),
		AskFunc: func(context.Context, string, session.Scope, bool) (agentquery.AskResult, error) {
			return agentquery.AskResult{Text: "new reply"}, nil
		},
	})
	reloaded.promptInput.SetValue("new profile question")
	reloaded, _ = reloaded.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !reloaded.InFlight() || reloaded.askSeq != 1 {
		t.Fatalf("expected fresh reloaded ask with seq=1, got inFlight=%v seq=%d", reloaded.InFlight(), reloaded.askSeq)
	}
	reloaded, _ = reloaded.Update(askDoneMsg{chatID: m.chatID, seq: 1, res: agentquery.AskResult{Text: "old profile secret reply"}})
	if !reloaded.InFlight() || len(reloaded.turns) != 0 {
		t.Fatalf("cross-instance askDoneMsg with same seq replaced new chat: inFlight=%v turns=%+v", reloaded.InFlight(), reloaded.turns)
	}
}

func TestPermchat_MultiTurnClarifyingQuestionThenProposal(t *testing.T) {
	turn := 0
	m := New(Config{
		Theme:       tui.NewTheme(tui.ThemeOptions{}),
		ProfileName: "work",
		Harness:     "agy",
		Config:      testConfig(),
		PathVars:    session.PathVars{Home: "/home/alice", ProjectRoot: "/work/app"},
		Width:       120,
		Height:      34,
		AskFunc: func(_ context.Context, _ string, _ session.Scope, _ bool) (agentquery.AskResult, error) {
			turn++
			if turn == 1 {
				return agentquery.AskResult{
					Text: "Do you need read-only kubectl or also docker?",
					Diag: &agentquery.HelperDiag{
						Harness:   "agy",
						ToolCalls: []agentquery.ToolCallDiag{{Name: "get_aide_posture", Status: "ok"}},
					},
				}, nil
			}
			return agentquery.AskResult{
				Text: "Staged k8s for you.",
				Proposal: &session.SandboxProposal{
					Capabilities: []string{"k8s"},
				},
				Diag: &agentquery.HelperDiag{
					Harness:   "agy",
					ToolCalls: []agentquery.ToolCallDiag{{Name: "propose_sandbox_permissions", Status: "ok"}},
				},
			}, nil
		},
	})

	runTurn := func(prompt string) {
		m.promptInput.SetValue(prompt)
		var cmd tea.Cmd
		m, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if batch, ok := cmd().(tea.BatchMsg); ok {
			for _, c := range batch {
				if c != nil {
					if res := c(); res != nil {
						if _, isDone := res.(askDoneMsg); isDone {
							m, _ = m.Update(res)
						}
					}
				}
			}
		}
	}

	// Turn 1: agent asks a clarifying question -> focus stays in modePrompt so user can reply.
	runTurn("I need to deploy to staging")
	if m.mode != modePrompt {
		t.Fatalf("expected modePrompt after clarifying question, got %v", m.mode)
	}
	v1 := ansiAllRE.ReplaceAllString(zone.Scan(m.View()), "")
	if !strings.Contains(v1, "Do you need read-only kubectl") || !strings.Contains(v1, "✓ get_aide_posture") {
		t.Fatalf("expected clarifying question and tool pill in transcript:\n%s", v1)
	}

	// Turn 2: user replies -> agent proposes k8s -> focus moves to modeChecklist.
	runTurn("Read-only kubectl only")
	if m.mode != modeChecklist {
		t.Fatalf("expected modeChecklist after proposal, got %v", m.mode)
	}
	v2 := ansiAllRE.ReplaceAllString(zone.Scan(m.View()), "")
	for _, want := range []string{"You: I need to deploy to staging", "Read-only kubectl only", "✓ propose_sandbox_permissions", "tool: k8s"} {
		if !strings.Contains(v2, want) {
			t.Fatalf("expected %q in split-pane view:\n%s", want, v2)
		}
	}
}

func TestPermchat_FourTierWidthsAndNoColor(t *testing.T) {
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
				Harness:     "claude",
				Config:      testConfig(),
				PathVars:    session.PathVars{Home: "/home/alice", ProjectRoot: "/work/app"},
				LockScope:   true,
				Width:       sz[0],
				Height:      sz[1],
				DetectedSuggestions: []SuggestionChip{
					{ID: "c1", Kind: session.ProposalKindCapability, Value: "go", Source: "detected"},
					{ID: "c2", Kind: session.ProposalKindWritable, Value: "/very/long/nested/workspace/directory/path/output", Source: "eperm"},
				},
			})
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

func TestPermchat_GroupedChecklistAndSingleRowNewCapability(t *testing.T) {
	cfg := testConfig()
	cfg.Agents = map[string]config.AgentDef{"claude": {Binary: "claude"}, "codex": {Binary: "codex"}}
	m := New(Config{
		Theme:                tui.NewTheme(tui.ThemeOptions{}),
		ProfileName:          "work",
		Harness:              "claude",
		Config:               cfg,
		PathVars:             session.PathVars{Home: "/home/alice", ProjectRoot: "/work/app"},
		DefaultScope:         session.ScopeProfile,
		LockScope:            true,
		AllowPresetFork:      true,
		AllowProfileSettings: true,
		Width:                130,
		Height:               30,
		AskFunc: func(_ context.Context, _ string, _ session.Scope, _ bool) (agentquery.AskResult, error) {
			return agentquery.AskResult{
				Text: "Proposed deployctl, a readable path, and default agent.",
				Proposal: &session.SandboxProposal{
					NewCapabilities: []session.NewCapabilitySpec{
						{Name: "deployctl", Writable: []string{"~/.deployctl"}, EnvAllow: []string{"DEPLOY_ENV"}},
					},
					Capabilities: []string{"deployctl"},
					Readable:     []string{"~/.kube/config"},
					DefaultAgent: "codex",
				},
			}, nil
		},
	})
	m.promptInput.SetValue("setup deployctl and codex")
	var cmd tea.Cmd
	m, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if batch, ok := cmd().(tea.BatchMsg); ok {
		for _, c := range batch {
			if c != nil {
				if res := c(); res != nil {
					if _, isDone := res.(askDoneMsg); isDone {
						m, _ = m.Update(res)
					}
				}
			}
		}
	}
	view := ansiAllRE.ReplaceAllString(zone.Scan(m.View()), "")
	for _, want := range []string{
		"Proposed Grants (3)",
		"── New Capabilities",
		"+ tool: deployctl",
		"+global",
		"High Access",
		"write:~/.deployctl",
		"env:DEPLOY_ENV",
		"── Sandbox & Paths",
		"read: ~/.kube/config",
		"── Profile Settings",
		"agent: codex",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("expected %q in grouped checklist view:\n%s", want, view)
		}
	}
	// Duplicate attach row "tool: deployctl" must be collapsed into the single atomic "+ tool: deployctl" row.
	if got := strings.Count(view, "tool: deployctl"); got != 1 {
		t.Errorf("expected exactly 1 collapsed deployctl row, got %d:\n%s", got, view)
	}
}

func TestRenderAssistantMarkdownPreservesStructureAndSanitizes(t *testing.T) {
	t.Parallel()
	raw := "Intro line with **bold**, *italic*, and `code`.\n\n### Current Posture\n\n| Setting | Value |\n| --- | --- |\n| Profile | `default` |\n| Path | [aide](file:///Users/alice/aide) |\n\n### Actions\n1. **Grant access** — allow `~/.kube`\n   - nested child bullet\n2. **Create cap** — reusable tool\n\n> quoted note\n\n```\n/usr/local/bin/deployctl\n```\n\x1b[31mINJECTED\x1b[0m"

	theme := tui.DefaultTheme()
	lines := renderAssistantMarkdown(theme, "agy", raw, 72, false)
	joined := strings.Join(lines, "\n")
	plain := ansiAllRE.ReplaceAllString(joined, "")

	if len(lines) < 12 {
		t.Fatalf("expected multi-line structured output, got %d lines:\n%s", len(lines), joined)
	}
	for i, l := range lines {
		if w := lipgloss.Width(l); w > 72 {
			t.Fatalf("line %d exceeds width 72 (got %d): %q", i, w, l)
		}
	}
	if strings.Contains(joined, "###") || strings.Contains(joined, "**") || strings.Contains(joined, "file:///") {
		t.Fatalf("expected markdown headings, bold markers, and file:// URIs to be rendered cleanly, got:\n%s", joined)
	}
	if !strings.Contains(plain, "Current Posture") || !strings.Contains(plain, "nested child bullet") || !strings.Contains(plain, "quoted note") {
		t.Fatalf("expected rendered heading, nested bullet, and quote:\n%s", plain)
	}
	if strings.Contains(joined, "\x1b[31m") {
		t.Fatalf("expected untrusted ANSI sequence to be stripped:\n%q", joined)
	}

	// NO_COLOR renders cleanly without ANSI SGR color sequences.
	ncTheme := theme
	ncTheme.NoColor = true
	ncLines := renderAssistantMarkdown(ncTheme, "agy", "Use `deployctl` with **care** and *precision*.", 60, false)
	ncJoined := strings.Join(ncLines, "\n")
	if !strings.Contains(ncJoined, "deployctl") || sgrColorRE.MatchString(ncJoined) {
		t.Fatalf("expected clean NO_COLOR output without SGR color escapes, got %q", ncJoined)
	}
}

func TestMouseWheelScrollsChatPane(t *testing.T) {
	t.Parallel()
	m := New(Config{
		Theme:       tui.DefaultTheme(),
		ProfileName: "default",
		Harness:     "agy",
		Width:       100,
		Height:      14,
	})
	var sb strings.Builder
	for i := range 25 {
		fmt.Fprintf(&sb, "- Item %d with enough text to scroll\n", i+1)
	}
	m.turns = []chatTurn{{User: "list items", Assistant: sb.String()}}
	if m.chatScroll != 0 {
		t.Fatalf("initial chatScroll = %d, want 0", m.chatScroll)
	}

	m, _ = m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})
	if m.chatScroll == 0 {
		t.Fatal("expected MouseWheelUp to scroll chat up")
	}
	scrolled := m.chatScroll
	m, _ = m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	if m.chatScroll >= scrolled {
		t.Fatalf("expected MouseWheelDown to scroll down from %d, got %d", scrolled, m.chatScroll)
	}
}

func TestPermchat_MouseClickTogglePersistsAcrossResize(t *testing.T) {
	m := New(Config{
		Theme:       tui.NewTheme(tui.ThemeOptions{}),
		ProfileName: "work",
		Harness:     "claude",
		Config:      testConfig(),
		PathVars:    session.PathVars{Home: "/home/alice", ProjectRoot: "/work/app"},
		Width:       120,
		Height:      28,
		DetectedSuggestions: []SuggestionChip{
			{ID: "c1", Kind: session.ProposalKindCapability, Value: "go", Source: "detected"},
		},
	})
	if len(m.SelectedItems()) != 1 {
		t.Fatalf("expected 'go' selected by default, got %+v", m.SelectedItems())
	}

	scanned := zone.Scan(m.View())
	plainLines := strings.Split(ansiAllRE.ReplaceAllString(scanned, ""), "\n")
	// bubblezone commits scanned coordinates asynchronously via its manager worker.
	var grantsZone *zone.ZoneInfo
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
poll:
	for {
		if z := zone.Get(m.zonePrefix + "grants-pane"); z != nil && !z.IsZero() {
			grantsZone = z
			break poll
		}
		select {
		case <-ticker.C:
		case <-timer.C:
			break poll
		}
	}
	if grantsZone == nil || grantsZone.IsZero() {
		t.Fatal("expected non-zero grants-pane zone")
	}
	rowY := -1
	for y, line := range plainLines {
		if strings.Contains(line, "tool: go") {
			rowY = y
			break
		}
	}
	if rowY < 0 {
		t.Fatalf("could not find 'tool: go' row in view:\n%s", strings.Join(plainLines, "\n"))
	}

	m, _ = m.Update(tea.MouseClickMsg{
		Button: tea.MouseLeft,
		X:      grantsZone.StartX + 2,
		Y:      rowY,
	})
	if got := len(m.SelectedItems()); got != 0 {
		t.Fatalf("expected mouse click to uncheck 'go', still selected: %+v", m.SelectedItems())
	}

	// Resizing width triggers rebuildProposal(); mouse-toggled state must persist.
	m.SetSize(100, 28)
	if got := len(m.SelectedItems()); got != 0 {
		t.Fatalf("mouse-unchecked grant reverted to selected after SetSize rebuild: %+v", m.SelectedItems())
	}
}

func TestPermchat_ChatScrollReachesTopWithBannersAndDetailsDrawer(t *testing.T) {
	m := New(Config{
		Theme:       tui.DefaultTheme(),
		ProfileName: "work",
		Harness:     "claude",
		Width:       100,
		Height:      20,
	})
	var sb strings.Builder
	sb.WriteString("FIRST_REPLY_LINE_SENTINEL\n")
	for i := range 22 {
		fmt.Fprintf(&sb, "Reply line %d\n", i+2)
	}
	m.turns = []chatTurn{{User: "FIRST_PROMPT_SENTINEL", Assistant: sb.String()}}
	m.errMsg = "helper exited with warning"
	m.outOfScope = []string{"cannot modify global never_allow"}
	m.lastDiag = &agentquery.HelperDiag{
		Harness:    "claude",
		ExitCode:   1,
		Duration:   200 * time.Millisecond,
		ToolCalls:  []agentquery.ToolCallDiag{{Name: "get_aide_posture", Status: "ok"}},
		StderrTail: "stderr line 1\nstderr line 2",
	}
	m.showDetails = true

	for range 30 {
		m, _ = m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})
	}
	plain := ansiAllRE.ReplaceAllString(zone.Scan(m.View()), "")
	if !strings.Contains(plain, "FIRST_PROMPT_SENTINEL") {
		t.Fatalf("could not scroll to beginning of transcript when banners + details drawer are visible:\n%s", plain)
	}
}

func TestPermchat_StartUnfocusedAndDelayedWarm(t *testing.T) {
	for _, trigger := range []struct {
		name string
		key  tea.KeyPressMsg
	}{
		{"question-mark", tea.KeyPressMsg{Code: '?', Text: "?"}},
		{"i", tea.KeyPressMsg{Code: 'i', Text: "i"}},
		{"enter", tea.KeyPressMsg{Code: tea.KeyEnter}},
		{"tab", tea.KeyPressMsg{Code: tea.KeyTab}},
	} {
		t.Run(trigger.name, func(t *testing.T) {
			sess := agentquery.NewSession(agentquery.SessionConfig{Harness: "claude"})
			m := New(Config{
				Theme:          tui.DefaultTheme(),
				ProfileName:    "work",
				Harness:        "claude",
				Config:         testConfig(),
				StartUnfocused: true,
				Session:        sess,
				Width:          100,
				Height:         30,
			})
			if m.IsCapturingInput() {
				t.Fatal("expected StartUnfocused model to boot non-capturing")
			}
			if m.promptInput.Focused() {
				t.Fatal("expected promptInput blurred on StartUnfocused boot")
			}
			if cmd := m.WarmCmd(); cmd != nil {
				t.Fatal("expected WarmCmd to be nil before user focuses prompt")
			}
			if m.HandleEsc() {
				t.Fatal("expected Esc at unfocused root with no items to return false so parent can close")
			}

			m, cmd := m.Update(trigger.key)
			if !m.IsCapturingInput() || !m.promptInput.Focused() {
				t.Fatalf("expected %s to focus prompt and capture input", trigger.name)
			}
			if cmd == nil {
				t.Fatalf("expected %s to trigger delayed WarmCmd", trigger.name)
			}
			if m.WarmCmd() == nil {
				t.Fatalf("expected WarmCmd to be armed after %s focus", trigger.name)
			}
		})
	}

	// With detected chips present, StartUnfocused stays unfocused and allows
	// checklist navigation without warming until explicitly focusing prompt.
	sess := agentquery.NewSession(agentquery.SessionConfig{Harness: "claude"})
	m := New(Config{
		Theme:          tui.DefaultTheme(),
		ProfileName:    "work",
		Harness:        "claude",
		Config:         testConfig(),
		PathVars:       session.PathVars{Home: "/home/alice", ProjectRoot: "/work/app"},
		StartUnfocused: true,
		Session:        sess,
		DetectedSuggestions: []SuggestionChip{
			{ID: "c1", Kind: session.ProposalKindCapability, Value: "go", Source: "detected"},
		},
	})
	if m.IsCapturingInput() || m.WarmCmd() != nil {
		t.Fatal("expected unfocused and unarmed with detected chips")
	}
	m, cmd := m.Update(tea.KeyPressMsg{Code: 'i', Text: "i"})
	if !m.IsCapturingInput() || cmd == nil {
		t.Fatal("expected 'i' to focus prompt and emit delayed WarmCmd with chips present")
	}
}

func TestPermchat_AllowedScopesCycling(t *testing.T) {
	// Standalone aide config: [project, profile] — never cycles into session.
	m := New(Config{
		Theme:         tui.DefaultTheme(),
		ProfileName:   "work",
		Harness:       "claude",
		Config:        testConfig(),
		PathVars:      session.PathVars{Home: "/home/alice", ProjectRoot: "/work/app"},
		DefaultScope:  session.ScopeSession, // Must be clamped to AllowedScopes[0]
		AllowedScopes: []session.Scope{session.ScopeProject, session.ScopeProfile},
		Width:         100,
		Height:        30,
	})
	if m.Scope() != session.ScopeProject {
		t.Fatalf("expected DefaultScope=session clamped to ScopeProject, got %s", m.Scope())
	}
	view := ansiAllRE.ReplaceAllString(zone.Scan(m.View()), "")
	if !strings.Contains(view, "[project] · profile") || strings.Contains(view, "session") {
		t.Fatalf("expected only project/profile scope choices in chrome:\n%s", view)
	}

	m, _ = m.Update(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	if m.Scope() != session.ScopeProfile {
		t.Fatalf("expected ctrl+s to cycle to ScopeProfile, got %s", m.Scope())
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	if m.Scope() != session.ScopeProject {
		t.Fatalf("expected ctrl+s to wrap to ScopeProject (skipping session), got %s", m.Scope())
	}

	// Neutral directory: [profile] only — locked and no cycle hint.
	neutral := New(Config{
		Theme:         tui.DefaultTheme(),
		ProfileName:   "work",
		Harness:       "claude",
		Config:        testConfig(),
		AllowedScopes: []session.Scope{session.ScopeProfile},
		Width:         100,
		Height:        30,
	})
	if neutral.Scope() != session.ScopeProfile {
		t.Fatalf("expected neutral dir scope clamped to ScopeProfile, got %s", neutral.Scope())
	}
	neutral, _ = neutral.Update(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	if neutral.Scope() != session.ScopeProfile {
		t.Fatalf("expected ctrl+s to stay on ScopeProfile, got %s", neutral.Scope())
	}
	nView := ansiAllRE.ReplaceAllString(zone.Scan(neutral.View()), "")
	if strings.Contains(nView, "ctrl+s:scope") || strings.Contains(nView, "Scope (Ctrl+S)") {
		t.Fatalf("expected single-scope chrome to omit cycle hints:\n%s", nView)
	}
}

func TestPermchat_HighAccessNeverPreCheckedAndNoAAlias(t *testing.T) {
	m := New(Config{
		Theme:       tui.DefaultTheme(),
		ProfileName: "work",
		Harness:     "claude",
		Config:      testConfig(),
		PathVars:    session.PathVars{Home: "/home/alice", ProjectRoot: "/work/app"},
		DetectedSuggestions: []SuggestionChip{
			{ID: "c1", Kind: session.ProposalKindCapability, Value: "go", Source: "detected"},
			{ID: "c2", Kind: session.ProposalKindCapability, Value: "docker", Source: "detected"},
			{ID: "c3", Kind: session.ProposalKindWritable, Value: "/tmp/out", Source: "eperm"},
		},
	})
	// Only low-risk "go" should be pre-checked; HighAccess docker and writable start unchecked.
	sel := m.SelectedItems()
	if len(sel) != 1 || sel[0].Value != "go" {
		t.Fatalf("expected only low-risk 'go' pre-checked, got %+v", sel)
	}

	// Pressing 'a' in modeChecklist must NOT approve/stage grants.
	m, cmd := m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	if cmd != nil {
		if _, ok := cmd().(ConfirmMsg); ok {
			t.Fatal("pressing 'a' in modeChecklist must not emit ConfirmMsg")
		}
	}

	// Uncheck 'go' -> pressing Enter with 0 selected must NOT approve.
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	if len(m.SelectedItems()) != 0 {
		t.Fatalf("expected 0 selected items after Space, got %+v", m.SelectedItems())
	}
	m, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd != nil {
		if _, ok := cmd().(ConfirmMsg); ok {
			t.Fatal("pressing Enter with 0 selected items must not emit ConfirmMsg")
		}
	}
	if m.errMsg == "" {
		t.Fatal("expected error banner when pressing Enter with 0 selected items")
	}

	// Explicitly toggle 'docker' (HighAccess) and verify user toggle persists on rebuild.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	sel = m.SelectedItems()
	if len(sel) != 1 || sel[0].Value != "docker" {
		t.Fatalf("expected explicitly toggled 'docker' selected, got %+v", sel)
	}
	m.rebuildProposal()
	sel = m.SelectedItems()
	if len(sel) != 1 || sel[0].Value != "docker" {
		t.Fatalf("expected explicit HighAccess toggle to persist across rebuild, got %+v", sel)
	}

	// Enter approves when >= 1 item is selected.
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("expected ConfirmMsg cmd on Enter with selected item")
	}
	if _, ok := cmd().(ConfirmMsg); !ok {
		t.Fatalf("expected ConfirmMsg on Enter with selected item")
	}
}

func TestPermchat_EscWhileInFlightRestoresPrompt(t *testing.T) {
	started := make(chan context.Context, 1)
	m := New(Config{
		Theme:       tui.DefaultTheme(),
		ProfileName: "work",
		Harness:     "claude",
		Config:      testConfig(),
		AskFunc: func(ctx context.Context, _ string, _ session.Scope, _ bool) (agentquery.AskResult, error) {
			started <- ctx
			<-ctx.Done()
			return agentquery.AskResult{}, ctx.Err()
		},
	})
	const prompt = "allow reading /opt/data and docker"
	m.promptInput.SetValue(prompt)
	var cmd tea.Cmd
	m, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !m.InFlight() || cmd == nil {
		t.Fatal("expected query in flight")
	}
	if m.promptInput.Value() != "" {
		t.Fatal("expected prompt cleared while in flight")
	}

	// Start the ask command in a goroutine so Esc cancels the live context.
	if batch, ok := cmd().(tea.BatchMsg); ok {
		for _, c := range batch {
			if c != nil {
				go func(fn tea.Cmd) { _ = fn() }(c)
			}
		}
	}
	var capturedCtx context.Context
	select {
	case capturedCtx = <-started:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for AskFunc to start")
	}

	// Press Esc while in flight.
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if m.InFlight() {
		t.Fatal("expected Esc to cancel in-flight query")
	}
	if m.mode != modePrompt || !m.promptInput.Focused() {
		t.Fatalf("expected focus restored to modePrompt, got mode=%v focused=%v", m.mode, m.promptInput.Focused())
	}
	if m.promptInput.Value() != prompt {
		t.Fatalf("expected restored prompt %q, got %q", prompt, m.promptInput.Value())
	}
	if got, want := m.promptInput.Column(), len([]rune(prompt)); got != want {
		t.Fatalf("expected cursor at end (%d), got %d", want, got)
	}
	select {
	case <-capturedCtx.Done():
		if capturedCtx.Err() != context.Canceled {
			t.Fatalf("expected context.Canceled, got %v", capturedCtx.Err())
		}
	case <-time.After(time.Second):
		t.Fatal("expected Esc to cancel the live AskFunc context")
	}
}

func TestPermchat_CtrlDReadlineAndCtrlODetails(t *testing.T) {
	m := New(Config{
		Theme:       tui.DefaultTheme(),
		ProfileName: "work",
		Harness:     "claude",
		Config:      testConfig(),
		AskFunc: func(context.Context, string, session.Scope, bool) (agentquery.AskResult, error) {
			return agentquery.AskResult{Text: "ok"}, nil
		},
	})
	m.lastDiag = &agentquery.HelperDiag{
		Harness:  "claude",
		ExitCode: 0,
		Duration: 50 * time.Millisecond,
	}
	m.promptInput.SetValue("abcd")
	m.promptInput.SetCursorColumn(0)

	// Ctrl+D in idle modePrompt performs Readline forward-delete (does NOT toggle details).
	m, _ = m.Update(tea.KeyPressMsg{Code: 'd', Mod: tea.ModCtrl})
	if m.showDetails {
		t.Fatal("ctrl+d must not toggle diagnostics details while typing in modePrompt")
	}
	if got := m.promptInput.Value(); got != "bcd" {
		t.Fatalf("expected Readline forward-delete to produce 'bcd', got %q", got)
	}

	// Ctrl+O toggles diagnostics details in modePrompt.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	if !m.showDetails {
		t.Fatal("expected ctrl+o to open diagnostics details drawer")
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	if m.showDetails {
		t.Fatal("expected second ctrl+o to close diagnostics details drawer")
	}

	// 'd' toggles diagnostics details in modeChecklist.
	m.mode = modeChecklist
	m.promptInput.Blur()
	m, _ = m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	if !m.showDetails {
		t.Fatal("expected 'd' to open diagnostics details drawer in modeChecklist")
	}
}

func TestPermchat_SecretPasteBlockedAndCleared(t *testing.T) {
	calls := 0
	const secret = "sk-ant-api03-1234567890abcdefghijklmnop"
	m := New(Config{
		Theme:       tui.DefaultTheme(),
		ProfileName: "work",
		Harness:     "claude",
		Config:      testConfig(),
		Width:       100,
		Height:      28,
		AskFunc: func(context.Context, string, session.Scope, bool) (agentquery.AskResult, error) {
			calls++
			return agentquery.AskResult{Text: "should not run"}, nil
		},
	})
	m.promptInput.SetValue("use key " + secret)
	m, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd != nil || calls != 0 || m.InFlight() {
		t.Fatalf("expected secret paste blocked locally, got cmd=%v calls=%d inFlight=%v", cmd, calls, m.InFlight())
	}
	if m.promptInput.Value() != "" {
		t.Fatalf("expected promptInput cleared after secret paste, got %q", m.promptInput.Value())
	}
	if len(m.turns) != 0 || m.activeUser != "" || m.pendingPrompt != "" {
		t.Fatalf("secret must not enter chat history or pending state: turns=%d active=%q pending=%q", len(m.turns), m.activeUser, m.pendingPrompt)
	}
	if m.errMsg != secretPasteWarning {
		t.Fatalf("unexpected warning: %q", m.errMsg)
	}
	view := ansiAllRE.ReplaceAllString(zone.Scan(m.View()), "")
	if strings.Contains(view, secret) || strings.Contains(view, "sk-ant-") {
		t.Fatalf("secret leaked into rendered view:\n%s", view)
	}
}

func TestPermchat_ConstantDetailHeightAndNoSubheadingWrap(t *testing.T) {
	cfg := testConfig()
	m := New(Config{
		Theme:                tui.DefaultTheme(),
		ProfileName:          "work",
		Harness:              "claude",
		Config:               cfg,
		PathVars:             session.PathVars{Home: "/home/alice", ProjectRoot: "/work/app"},
		DefaultScope:         session.ScopeProfile,
		AllowPresetFork:      true,
		AllowProfileSettings: true,
		DetectedSuggestions: []SuggestionChip{
			{ID: "c1", Kind: session.ProposalKindCapability, Value: "go", Source: "detected"},
			{ID: "c2", Kind: session.ProposalKindWritable, Value: "/very/long/nested/directory/output/path", Source: "eperm", Reason: "build output denied"},
			{ID: "c3", Kind: session.ProposalKindReadable, Value: "~/.ssh", Source: "eperm"},
		},
		Width:  120,
		Height: 40,
	})
	// Add a profile setting item so group headers appear as well.
	m.lastProposal = &session.SandboxProposal{
		DefaultAgent: "claude",
	}
	m.rebuildProposal()

	for _, sz := range [][2]int{{80, 24}, {100, 30}, {120, 40}} {
		m.SetSize(sz[0], sz[1])
		m.mode = modeChecklist
		m.promptInput.Blur()
		items := m.checklist.Items()
		// Check detail box returns nil for items without description/reason
		// and exact maxH for items with description/reason.
		for step := range len(items) {
			got := m.renderSelectedGrantDetail(44, 4)
			sel, ok := m.checklist.SelectedItem()
			hasDetail := false
			if ok && !sel.NonSelectable {
				if meta, isMeta := sel.Meta.(checklistItemMeta); isMeta {
					hasDetail = formatItemDesc(meta.Item) != "" || m.reasonByKey[proposalItemKey(meta.Item.Kind, meta.Item.Value)] != ""
				}
			}
			if hasDetail && len(got) != 4 {
				t.Fatalf("at %dx%d step %d: detail height = %d, want constant 4", sz[0], sz[1], step, len(got))
			}
			if !hasDetail && len(got) != 0 {
				t.Fatalf("at %dx%d step %d: expected empty detail box for item without desc/reason, got %d lines", sz[0], sz[1], step, len(got))
			}
			m, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
		}

		// Verify divider Y-position in full rendered grants pane is invariant across items that have detail text.
		var prevDividerY = -1
		for step := range len(items) {
			pane := m.renderGrantsPane(44, 18)
			divY := -1
			for y, line := range pane {
				plain := ansiAllRE.ReplaceAllString(line, "")
				if strings.HasPrefix(plain, "────") {
					divY = y
					break
				}
			}
			sel, ok := m.checklist.SelectedItem()
			hasDetail := false
			if ok && !sel.NonSelectable {
				if meta, isMeta := sel.Meta.(checklistItemMeta); isMeta {
					hasDetail = formatItemDesc(meta.Item) != "" || m.reasonByKey[proposalItemKey(meta.Item.Kind, meta.Item.Value)] != ""
				}
			}
			if hasDetail {
				if divY < 0 {
					t.Fatalf("at %dx%d step %d: missing detail divider", sz[0], sz[1], step)
				}
				if prevDividerY >= 0 && divY != prevDividerY {
					t.Fatalf("at %dx%d step %d: detail divider shifted from row %d to %d", sz[0], sz[1], step, prevDividerY, divY)
				}
				prevDividerY = divY
			} else if divY >= 0 {
				t.Fatalf("at %dx%d step %d: unexpected detail divider for item without desc/reason", sz[0], sz[1], step)
			}
			m, _ = m.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
		}
	}

	// Narrow split widths must never wrap Proposed Grants subheading onto 2 lines on focus toggle.
	for _, paneW := range []int{28, 32, 35, 36, 38, 40, 44} {
		m.mode = modePrompt
		promptLines := m.renderGrantsPane(paneW, 12)
		m.mode = modeChecklist
		checkLines := m.renderGrantsPane(paneW, 12)
		promptHead := ansiAllRE.ReplaceAllString(promptLines[0], "")
		checkHead := ansiAllRE.ReplaceAllString(checkLines[0], "")
		if !strings.HasPrefix(promptHead, "▎ Proposed Grants") || !strings.HasPrefix(checkHead, "▎ Proposed Grants") {
			t.Fatalf("width %d: unexpected subheading lines %q / %q", paneW, promptHead, checkHead)
		}
		if strings.HasPrefix(ansiAllRE.ReplaceAllString(promptLines[1], ""), "Tab:focus") ||
			strings.HasPrefix(ansiAllRE.ReplaceAllString(checkLines[1], ""), "Space:toggle") {
			t.Fatalf("width %d: subheading wrapped hint onto second line", paneW)
		}
		if len(promptLines) != 12 || len(checkLines) != 12 {
			t.Fatalf("width %d: pane height changed across focus toggle: %d vs %d", paneW, len(promptLines), len(checkLines))
		}
	}
}

func TestPermchat_EmbeddedChromeAndScrollSyncThreeWidths(t *testing.T) {
	for _, sz := range [][2]int{{80, 24}, {100, 30}, {120, 40}} {
		m := New(Config{
			Theme:       tui.DefaultTheme(),
			ProfileName: "work",
			Harness:     "claude",
			Embedded:    true,
			Width:       sz[0],
			Height:      sz[1],
		})
		var sb strings.Builder
		sb.WriteString("FIRST_REPLY_SENTINEL\n")
		for i := range 28 {
			fmt.Fprintf(&sb, "Reply line %d\n", i+2)
		}
		m.turns = []chatTurn{{User: "FIRST_PROMPT_SENTINEL", Assistant: sb.String()}}
		m.errMsg = "helper warning"
		m.lastDiag = &agentquery.HelperDiag{Harness: "claude", ExitCode: 1, Duration: 100 * time.Millisecond}
		m.showDetails = true

		view := zone.Scan(m.View())
		plain := ansiAllRE.ReplaceAllString(view, "")
		if strings.Contains(plain, "Ask Agent · Permissions") {
			t.Errorf("at %dx%d embedded view must suppress standalone heading:\n%s", sz[0], sz[1], plain)
		}
		for _, hint := range []string{"enter:ask", "esc:back", "esc:close"} {
			if strings.Contains(plain, hint) {
				t.Errorf("at %dx%d embedded view must suppress standalone footer hint %q:\n%s", sz[0], sz[1], hint, plain)
			}
		}
		lines := strings.Split(view, "\n")
		if len(lines) > sz[1] {
			t.Errorf("at %dx%d embedded view height overflow: %d > %d", sz[0], sz[1], len(lines), sz[1])
		}
		for i, l := range lines {
			if lw := lipgloss.Width(l); lw > sz[0] {
				t.Errorf("at %dx%d line %d width overflow: %d > %d", sz[0], sz[1], i, lw, sz[0])
			}
		}

		// Verify scroll clamp uses the exact same embedded chrome height as View().
		for range 40 {
			m, _ = m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})
		}
		scrolled := ansiAllRE.ReplaceAllString(zone.Scan(m.View()), "")
		if !strings.Contains(scrolled, "FIRST_PROMPT_SENTINEL") {
			t.Errorf("at %dx%d embedded chat scroll did not reach top:\n%s", sz[0], sz[1], scrolled)
		}
	}
}

func TestPermchat_BottomPinnedPromptWithGapThreshold(t *testing.T) {
	m := New(Config{
		Theme:   tui.DefaultTheme(),
		Harness: "claude",
		Width:   100,
		Height:  30,
	})
	pane := m.renderChatPane(80, 20)
	if len(pane) != 20 {
		t.Fatalf("len(pane) = %d, want 20", len(pane))
	}
	introIdx, promptIdx := -1, -1
	for i, ln := range pane {
		plain := ansiAllRE.ReplaceAllString(ln, "")
		if strings.Contains(plain, "Describe what tools or folders you need") {
			introIdx = i
		}
		if strings.HasPrefix(plain, "? ") {
			promptIdx = i
		}
	}
	if introIdx != 1 {
		t.Fatalf("introIdx = %d, want 1 (below header):\n%s", introIdx, strings.Join(pane, "\n"))
	}
	if promptIdx != len(pane)-1 {
		t.Fatalf("promptIdx = %d, want %d (bottom-pinned when empty):\n%s", promptIdx, len(pane)-1, strings.Join(pane, "\n"))
	}
	if plainBlank := strings.TrimSpace(ansiAllRE.ReplaceAllString(pane[promptIdx-1], "")); plainBlank != "" {
		t.Fatalf("expected blank gap line above prompt when chatH >= 6, got %q", plainBlank)
	}

	// With overflowing turns: chatH >= 6 keeps a 1-line blank gap above the bottom-pinned prompt.
	for i := range 12 {
		m.turns = append(m.turns, chatTurn{
			User:      fmt.Sprintf("turn-%d", i),
			Assistant: fmt.Sprintf("reply-%d", i),
		})
	}
	paneWithTurns := m.renderChatPane(80, 10)
	if len(paneWithTurns) != 10 {
		t.Fatalf("len(paneWithTurns) = %d, want 10", len(paneWithTurns))
	}
	if lastPlain := ansiAllRE.ReplaceAllString(paneWithTurns[9], ""); !strings.HasPrefix(lastPlain, "? ") {
		t.Fatalf("expected bottom-pinned prompt on last line when turns > 0, got %q", lastPlain)
	}
	if gapPlain := strings.TrimSpace(ansiAllRE.ReplaceAllString(paneWithTurns[8], "")); gapPlain != "" {
		t.Fatalf("expected blank gap line at index 8 when chatH == 10 (>= 6), got %q", gapPlain)
	}

	// When chatH < 6 (e.g. chatH == 5), gap collapses to 0 so all transcriptH lines are used.
	compactPane := m.renderChatPane(80, 5)
	if len(compactPane) != 5 {
		t.Fatalf("len(compactPane) = %d, want 5", len(compactPane))
	}
	if lastPlain := ansiAllRE.ReplaceAllString(compactPane[4], ""); !strings.HasPrefix(lastPlain, "? ") {
		t.Fatalf("expected bottom-pinned prompt at index 4 when chatH == 5, got %q", lastPlain)
	}
	if _, gapH, transcriptH := chatPaneLayoutWithInput(5, 1); gapH != 0 || transcriptH != 3 {
		t.Fatalf("chatPaneLayoutWithInput(5, 1) = (gap=%d, transcript=%d), want (0, 3)", gapH, transcriptH)
	}
	if _, gapH, transcriptH := chatPaneLayoutWithInput(6, 1); gapH != 1 || transcriptH != 3 {
		t.Fatalf("chatPaneLayoutWithInput(6, 1) = (gap=%d, transcript=%d), want (1, 3)", gapH, transcriptH)
	}
}

func TestPermchat_NoTrailingBlankLineAfterLastTurn(t *testing.T) {
	m := New(Config{
		Theme:   tui.DefaultTheme(),
		Harness: "claude",
		Width:   80,
		Height:  24,
	})
	m.turns = []chatTurn{
		{User: "I need ~/.kube", Assistant: "Added read access to ~/.kube."},
	}
	lines := m.buildTranscriptLines(80)
	if len(lines) == 0 {
		t.Fatal("expected transcript lines")
	}
	last := strings.TrimSpace(ansiAllRE.ReplaceAllString(lines[len(lines)-1], ""))
	if last == "" {
		t.Fatalf("expected no trailing blank line after final completed turn, got %d lines ending blank", len(lines))
	}

	// Separator blank line should still appear when another turn is in flight.
	m.inFlight = true
	m.activeUser = "follow-up"
	lines = m.buildTranscriptLines(80)
	foundSep := false
	for _, ln := range lines {
		if strings.TrimSpace(ansiAllRE.ReplaceAllString(ln, "")) == "" {
			foundSep = true
			break
		}
	}
	if !foundSep {
		t.Fatal("expected blank separator line between completed turn and in-flight turn")
	}
}

func TestPermchat_EmbeddedOmitsDuplicateProfileAndShowsUpdatedIntro(t *testing.T) {
	emb := New(Config{
		Theme:       tui.DefaultTheme(),
		ProfileName: "work",
		Harness:     "claude",
		Embedded:    true,
		Width:       100,
		Height:      24,
	})
	embPlain := ansiAllRE.ReplaceAllString(zone.Scan(emb.View()), "")
	if strings.Contains(embPlain, "Profile:") {
		t.Fatalf("embedded permchat must omit duplicate Profile:, got:\n%s", embPlain)
	}
	// Strip right-pane separator and collapse whitespace since intro wraps at 100-col split pane.
	leftOnly := strings.Builder{}
	for _, ln := range strings.Split(embPlain, "\n") {
		if idx := strings.Index(ln, "│"); idx >= 0 {
			ln = ln[:idx]
		}
		leftOnly.WriteString(ln)
		leftOnly.WriteByte(' ')
	}
	normalized := strings.Join(strings.Fields(leftOnly.String()), " ")
	if !strings.Contains(normalized, "Describe what tools or folders you need, or press Tab to review suggestions.") {
		t.Fatalf("missing updated intro copy in embedded permchat:\n%s", embPlain)
	}

	standalone := New(Config{
		Theme:       tui.DefaultTheme(),
		ProfileName: "work",
		Harness:     "claude",
		Embedded:    false,
		Width:       100,
		Height:      24,
	})
	standalonePlain := ansiAllRE.ReplaceAllString(zone.Scan(standalone.View()), "")
	if !strings.Contains(standalonePlain, "Profile: work") {
		t.Fatalf("standalone permchat must show Profile: work, got:\n%s", standalonePlain)
	}
}

func TestPermchat_DetailBoxUsesSuggestionChipReasonAndSkipsEmpty(t *testing.T) {
	cfg := testConfig()
	m := New(Config{
		Theme:       tui.DefaultTheme(),
		ProfileName: "work",
		Harness:     "claude",
		Config:      cfg,
		PathVars:    session.PathVars{Home: "/home/alice", ProjectRoot: "/work/app"},
		DetectedSuggestions: []SuggestionChip{
			{ID: "c1", Kind: session.ProposalKindCapability, Value: "go", Source: "detected"},
			{ID: "c2", Kind: session.ProposalKindCapability, Value: "docker", Source: "detected", Reason: "Found Dockerfile in repo"},
		},
		Width:  100,
		Height: 24,
	})
	m.mode = modeChecklist
	m.promptInput.Blur()
	// First item ("go") has no description and no reason -> no detail box.
	if got := m.renderSelectedGrantDetail(44, 4); len(got) != 0 {
		t.Fatalf("expected nil detail box for item without desc/reason, got: %q", got)
	}
	// Advance to "docker" which has a SuggestionChip.Reason.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	got := m.renderSelectedGrantDetail(44, 4)
	joined := ansiAllRE.ReplaceAllString(strings.Join(got, "\n"), "")
	if !strings.Contains(joined, "Found Dockerfile in repo") {
		t.Fatalf("expected SuggestionChip.Reason in detail box, got:\n%s", joined)
	}
}

func TestPermchat_ThreeWidthSpacingStackedSizingAndScrollSync(t *testing.T) {
	// 1. Top-chrome blank spacer threshold: 1 blank line when h >= 14, 0 when h < 14.
	mSpacer := New(Config{
		Theme:       tui.DefaultTheme(),
		ProfileName: "work",
		Harness:     "claude",
		Embedded:    true,
		Width:       80,
		Height:      14,
	})
	chrome14 := mSpacer.renderTopChrome(80, 14)
	if len(chrome14) == 0 || chrome14[len(chrome14)-1] != "" {
		t.Fatalf("expected trailing blank spacer in renderTopChrome at h=14, got %q", chrome14)
	}
	chrome13 := mSpacer.renderTopChrome(80, 13)
	if len(chrome13) == 0 || chrome13[len(chrome13)-1] == "" {
		t.Fatalf("expected no trailing blank spacer in renderTopChrome at h=13, got %q", chrome13)
	}

	// 2. Stacked mode (60 <= w < 96) dynamic grantsH sizing & chatH + grantsH == bodyH invariant.
	makeWithChips := func(n int) Model {
		chips := make([]SuggestionChip, 0, n)
		for i := range n {
			chips = append(chips, SuggestionChip{
				ID:     fmt.Sprintf("r-%d", i),
				Kind:   session.ProposalKindReadable,
				Value:  fmt.Sprintf("/opt/dir-%d", i),
				Source: "detected",
			})
		}
		return New(Config{
			Theme:               tui.DefaultTheme(),
			ProfileName:         "work",
			Harness:             "claude",
			Config:              testConfig(),
			PathVars:            session.PathVars{Home: "/home/alice", ProjectRoot: "/work/app"},
			DetectedSuggestions: chips,
			Width:               80,
			Height:              24,
		})
	}

	// Zero grants -> min 3 lines; 1 grant -> 3 lines; 2 grants -> 4 lines; 10 grants -> capped at 45% of bodyH.
	const bodyH16 = 16
	for _, tc := range []struct {
		name      string
		nGrants   int
		wantGrant int
	}{
		{"0 grants", 0, 3},
		{"1 grant", 1, 3},
		{"2 grants", 2, 4},
		{"10 grants capped at 45%", 10, bodyH16 * 45 / 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := makeWithChips(tc.nGrants)
			chatH, grantsH := m.stackedPaneHeights(bodyH16)
			if grantsH != tc.wantGrant {
				t.Fatalf("stackedPaneHeights(%d) grantsH = %d, want %d", bodyH16, grantsH, tc.wantGrant)
			}
			if chatH+grantsH != bodyH16 {
				t.Fatalf("chatH(%d) + grantsH(%d) != bodyH(%d)", chatH, grantsH, bodyH16)
			}
			// Proposed Grants heading must remain visible even at grantsH == 3.
			gPane := ansiAllRE.ReplaceAllString(strings.Join(m.renderGrantsPane(80, grantsH), "\n"), "")
			if !strings.Contains(gPane, "Proposed Grants") {
				t.Fatalf("expected Proposed Grants heading at grantsH=%d, got:\n%s", grantsH, gPane)
			}
		})
	}

	// Small bodyH (4-5 lines): grantsH <= max(bodyH-3, 1) and chatH + grantsH == bodyH.
	for _, smallBodyH := range []int{2, 3, 4, 5, 6} {
		m := makeWithChips(10)
		chatH, grantsH := m.stackedPaneHeights(smallBodyH)
		if chatH+grantsH != smallBodyH {
			t.Fatalf("bodyH=%d: chatH(%d) + grantsH(%d) != %d", smallBodyH, chatH, grantsH, smallBodyH)
		}
		if smallBodyH >= 4 && grantsH > max(smallBodyH-3, 1) {
			t.Fatalf("bodyH=%d: grantsH=%d exceeds max(bodyH-3, 1)=%d", smallBodyH, grantsH, max(smallBodyH-3, 1))
		}
	}

	// 3. 3-width (40x12, 80x24, 120x36) visual invariants & scroll-sync check.
	for _, sz := range [][2]int{{40, 12}, {80, 24}, {120, 36}} {
		m := makeWithChips(1)
		m.mode = modePrompt
		m.promptInput.Focus()
		m.turns = append(m.turns, chatTurn{
			User:      "TOP_SCROLL_SENTINEL",
			Assistant: "first answer",
		})
		for i := range 16 {
			m.turns = append(m.turns, chatTurn{
				User:      fmt.Sprintf("follow-up %d", i),
				Assistant: fmt.Sprintf("response line %d", i),
			})
		}
		m.SetSize(sz[0], sz[1])

		// Check top-chrome spacer matches h >= 14 contract.
		topChrome := m.renderTopChrome(sz[0], sz[1])
		hasSpacer := len(topChrome) > 0 && topChrome[len(topChrome)-1] == ""
		if wantSpacer := sz[1] >= 14; hasSpacer != wantSpacer {
			t.Errorf("at %dx%d topChrome trailing spacer = %v, want %v", sz[0], sz[1], hasSpacer, wantSpacer)
		}

		// Verify chatPaneDims transcriptH matches chatPaneLayoutWithInput(chatH, inputH).
		chatW, chatH, transcriptH := m.chatPaneDims()
		inputH := len(m.buildPromptLines(chatW, chatH))
		_, _, layoutTranscriptH := chatPaneLayoutWithInput(chatH, inputH)
		if transcriptH != layoutTranscriptH {
			t.Errorf("at %dx%d chatPaneDims transcriptH=%d != chatPaneLayoutWithInput(%d, %d)=%d", sz[0], sz[1], transcriptH, chatH, inputH, layoutTranscriptH)
		}

		// Verify View() fits strictly within w x h.
		view := zone.Scan(m.View())
		viewLines := strings.Split(view, "\n")
		if len(viewLines) != sz[1] {
			t.Errorf("at %dx%d len(viewLines) = %d, want %d", sz[0], sz[1], len(viewLines), sz[1])
		}
		for i, l := range viewLines {
			if lw := lipgloss.Width(l); lw > sz[0] {
				t.Errorf("at %dx%d line %d width overflow: %d > %d", sz[0], sz[1], i, lw, sz[0])
			}
		}

		// Verify clampChatScroll reaches TOP_SCROLL_SENTINEL without clipping.
		m.chatScroll = m.clampChatScroll(1000)
		scrolled := ansiAllRE.ReplaceAllString(zone.Scan(m.View()), "")
		if !strings.Contains(scrolled, "TOP_SCROLL_SENTINEL") {
			t.Errorf("at %dx%d scrolled view missing TOP_SCROLL_SENTINEL:\n%s", sz[0], sz[1], scrolled)
		}
	}
}

func TestModel_InlineYubiKeyUnlockRetryAutoRunAndMaxOnce(t *testing.T) {
	if !IsAsyncMsg(yubikey.PromptMsg{}) || !IsAsyncMsg(yubikey.EventMsg{}) || !IsAsyncMsg(yubikey.DoneMsg{}) {
		t.Fatal("expected IsAsyncMsg to include yubikey PromptMsg/EventMsg/DoneMsg")
	}

	errLocked := errors.New("store locked")
	var askCalls atomic.Int32
	var unlockCalls atomic.Int32
	var seenPrompts []string

	noColor := true
	m := New(Config{
		Theme:       tui.NewTheme(tui.ThemeOptions{NoColor: &noColor}),
		ProfileName: "work",
		Harness:     "claude",
		Config:      testConfig(),
		Width:       80,
		Height:      24,
		AskFunc: func(_ context.Context, prompt string, _ session.Scope, _ bool) (agentquery.AskResult, error) {
			seenPrompts = append(seenPrompts, prompt)
			n := askCalls.Add(1)
			if n == 1 {
				return agentquery.AskResult{}, errLocked
			}
			return agentquery.AskResult{Text: "docker allowed"}, nil
		},
		ExtractLockedStore: func(err error) (LockedStoreInfo, bool) {
			if errors.Is(err, errLocked) {
				return LockedStoreInfo{StoreName: "work", StorePath: "/cfg/secrets/work.enc.yaml", Unplugged: true, Err: err}, true
			}
			return LockedStoreInfo{}, false
		},
		UnlockStore: func(_ context.Context, _ string) error {
			if unlockCalls.Add(1) == 1 {
				return errors.New("age-plugin-yubikey: no YubiKey found")
			}
			return nil
		},
	})

	// Submit prompt -> Ask returns errLocked -> modal activates.
	m.promptInput.SetValue("allow docker")
	m, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("expected ask command")
	}
	doneMsg := runUntilAskDone(cmd)
	m, ykCmd := m.Update(doneMsg)
	if !m.HasActiveYubiKeyModal() || !m.IsCapturingInput() {
		t.Fatal("expected inline YubiKey modal to be active and capturing input")
	}
	if ykCmd == nil {
		t.Fatal("expected WaitCmd for active YubiKey session")
	}

	// Render check across 3 widths while YubiKey modal is active.
	for _, sz := range [][2]int{{40, 12}, {80, 24}, {120, 36}} {
		m.SetSize(sz[0], sz[1])
		out := ansiAllRE.ReplaceAllString(m.View(), "")
		for i, line := range strings.Split(out, "\n") {
			if lw := lipgloss.Width(line); lw > sz[0] {
				t.Errorf("YubiKey modal at %dx%d line %d overflow: %d > %d", sz[0], sz[1], i, lw, sz[0])
			}
		}
	}

	// First unlock attempt fails unplugged -> modal enters retry state strictly after DoneMsg.
	ykMsg := ykCmd()
	m, _ = m.Update(ykMsg)
	if !m.HasActiveYubiKeyModal() || !m.ykModal.HasRetryError() {
		t.Fatalf("expected modal to enter retry-error state after unplugged DoneMsg; active=%v retry=%v", m.HasActiveYubiKeyModal(), m.ykModal.HasRetryError())
	}

	// Press 'r' -> second unlock succeeds -> pending prompt auto-runs without retyping.
	m, retryCmd := m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	if retryCmd == nil {
		t.Fatal("expected retry WaitCmd")
	}
	ykDone2 := retryCmd()
	m, autoAskCmd := m.Update(ykDone2)
	if m.HasActiveYubiKeyModal() {
		t.Fatal("expected modal to close after successful unlock")
	}
	if autoAskCmd == nil {
		t.Fatal("expected auto-run Ask command after unlock")
	}
	autoRes := runUntilAskDone(autoAskCmd)
	m, _ = m.Update(autoRes)
	if askCalls.Load() != 2 || len(seenPrompts) != 2 || seenPrompts[1] != "allow docker" {
		t.Fatalf("expected pending prompt auto-run once, calls=%d prompts=%v", askCalls.Load(), seenPrompts)
	}
	if !strings.Contains(m.View(), "docker allowed") {
		t.Fatalf("expected assistant response in view after auto-run, got:\n%s", m.View())
	}

	// Max-1-attempt-per-store guard: persistent errLocked must NOT loop.
	var loopUnlockCalls atomic.Int32
	m2 := New(Config{
		Theme:       tui.NewTheme(tui.ThemeOptions{NoColor: &noColor}),
		ProfileName: "work",
		Harness:     "claude",
		Config:      testConfig(),
		Width:       80,
		Height:      24,
		AskFunc: func(_ context.Context, _ string, _ session.Scope, _ bool) (agentquery.AskResult, error) {
			return agentquery.AskResult{}, errLocked
		},
		ExtractLockedStore: func(err error) (LockedStoreInfo, bool) {
			if errors.Is(err, errLocked) {
				return LockedStoreInfo{StoreName: "work", StorePath: "/cfg/secrets/work.enc.yaml", Err: err}, true
			}
			return LockedStoreInfo{}, false
		},
		UnlockStore: func(_ context.Context, _ string) error {
			loopUnlockCalls.Add(1)
			return nil
		},
	})
	m2.promptInput.SetValue("loop test")
	m2, cmd2 := m2.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m2, ykCmd2 := m2.Update(runUntilAskDone(cmd2))
	m2, autoCmd2 := m2.Update(ykCmd2())
	m2, _ = m2.Update(runUntilAskDone(autoCmd2))
	if m2.HasActiveYubiKeyModal() {
		t.Fatal("expected max-1-attempt-per-store guard to stop second unlock modal")
	}
	if loopUnlockCalls.Load() != 1 {
		t.Fatalf("unlockCalls = %d, want 1", loopUnlockCalls.Load())
	}
	if !strings.Contains(m2.errMsg, "store locked") {
		t.Fatalf("expected locked error surfaced after guard triggered, got %q", m2.errMsg)
	}
}

func TestModel_YubiKeyModalCapturesPasteInsteadOfPromptInput(t *testing.T) {
	noColor := true
	errLocked := errors.New("store locked")
	release := make(chan struct{})
	defer close(release)

	m := New(Config{
		Theme:       tui.NewTheme(tui.ThemeOptions{NoColor: &noColor}),
		ProfileName: "work",
		Harness:     "claude",
		Config:      testConfig(),
		Width:       80,
		Height:      24,
		AskFunc: func(_ context.Context, _ string, _ session.Scope, _ bool) (agentquery.AskResult, error) {
			return agentquery.AskResult{}, errLocked
		},
		ExtractLockedStore: func(err error) (LockedStoreInfo, bool) {
			if errors.Is(err, errLocked) {
				return LockedStoreInfo{StoreName: "work", StorePath: "/cfg/secrets/work.enc.yaml", Err: err}, true
			}
			return LockedStoreInfo{}, false
		},
		UnlockStore: func(ctx context.Context, _ string) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-release:
				return nil
			}
		},
	})

	// Activate inline YubiKey modal via locked Ask response.
	m.promptInput.SetValue("allow docker")
	m, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m, _ = m.Update(runUntilAskDone(cmd))
	if !m.HasActiveYubiKeyModal() {
		t.Fatal("expected inline YubiKey modal to be active")
	}
	defer m.CancelAndDrainYubiKey()

	// Deliver a secret PIN prompt to the active modal.
	m, _ = m.Update(yubikey.PromptMsg{
		Session: m.ykSess,
		Prompt: yubikey.Prompt{
			Kind:       yubikey.PromptRequestValue,
			PluginName: "yubikey",
			Prompt:     "Enter PIN",
			Secret:     true,
		},
	})

	// Pasting a PIN must populate ykModal.KVInput() and leave promptInput empty.
	m, _ = m.Update(tea.PasteMsg{Content: "123456"})
	if got := m.ykModal.KVInput().Value(); got != "123456" {
		t.Fatalf("ykModal.KVInput().Value() = %q, want %q", got, "123456")
	}
	if got := m.promptInput.Value(); got != "" {
		t.Fatalf("promptInput.Value() = %q, want empty (PIN must not leak into cleartext prompt)", got)
	}
}

func TestPermchat_PromptWrapsAcrossThreeWidthsAndDownNavigation(t *testing.T) {
	m := New(Config{
		Theme:       tui.DefaultTheme(),
		ProfileName: "work",
		Harness:     "claude",
		Config:      testConfig(),
		LazyWarm:    true,
		DetectedSuggestions: []SuggestionChip{
			{ID: "sug-1", Kind: session.ProposalKindCapability, Value: "docker", Source: "detected"},
		},
		AskFunc: func(context.Context, string, session.Scope, bool) (agentquery.AskResult, error) {
			return agentquery.AskResult{Text: "ok"}, nil
		},
	})
	if m.mode != modePrompt || !m.promptInput.Focused() {
		t.Fatalf("LazyWarm must boot focused in modePrompt, got mode=%v focused=%v", m.mode, m.promptInput.Focused())
	}
	if m.warmArmed {
		t.Fatal("LazyWarm must defer warmArmed until user submits or explicitly focuses")
	}

	longPrompt := "please grant docker access for building integration images and read-only ~/.kube/config for staging checks"
	m.promptInput.SetValue(longPrompt)
	m.promptInput.CursorEnd()

	for _, sz := range [][2]int{{40, 12}, {80, 24}, {120, 34}} {
		m.SetSize(sz[0], sz[1])
		plain := tui.StripANSI(zone.Scan(m.View()))
		lines := strings.Split(plain, "\n")
		if len(lines) > sz[1] {
			t.Fatalf("at %dx%d view overflowed height: %d > %d", sz[0], sz[1], len(lines), sz[1])
		}
		for ln, l := range lines {
			if lipgloss.Width(l) > sz[0] {
				t.Fatalf("at %dx%d line %d overflowed width (%d > %d): %q", sz[0], sz[1], ln, lipgloss.Width(l), sz[0], l)
			}
		}
		if sz[0] >= 80 {
			if !strings.Contains(plain, "integration images") || !strings.Contains(plain, "staging checks") {
				t.Fatalf("at %dx%d expected wrapped prompt to reveal full text:\n%s", sz[0], sz[1], plain)
			}
			if strings.Contains(plain, "staging checks...") || strings.Contains(plain, "staging...") {
				t.Fatalf("at %dx%d prompt must wrap instead of truncating with ellipsis:\n%s", sz[0], sz[1], plain)
			}
		}
	}

	// Verify Down moves inside wrapped visual rows before moving focus to Proposed Grants.
	m.SetSize(80, 24)
	m.promptInput.SetCursorColumn(0)
	li0 := m.promptInput.LineInfo()
	if li0.Height < 2 {
		t.Fatalf("expected long prompt to wrap onto >=2 visual lines at 80x24, got Height=%d", li0.Height)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if m.mode != modePrompt {
		t.Fatalf("expected Down on first visual row to stay in modePrompt, got mode=%v", m.mode)
	}
	if got := m.promptInput.LineInfo().RowOffset; got <= li0.RowOffset {
		t.Fatalf("expected Down on first visual row to advance RowOffset beyond %d, got %d", li0.RowOffset, got)
	}
	// Move to last visual row and verify Down now focuses Proposed Grants.
	m.promptInput.CursorEnd()
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if m.mode != modeChecklist {
		t.Fatalf("expected Down on last visual row to move to modeChecklist, got mode=%v", m.mode)
	}
	// Returning to prompt via Tab under LazyWarm must keep warmArmed false and return nil cmd.
	var cmd tea.Cmd
	m, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.mode != modePrompt || m.warmArmed || cmd != nil {
		t.Fatalf("LazyWarm Tab back to prompt = (mode=%v, warmArmed=%v, cmd=%v), want (modePrompt, false, nil)", m.mode, m.warmArmed, cmd)
	}
}

func runUntilAskDone(cmd tea.Cmd) tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, sub := range batch {
			if sub == nil {
				continue
			}
			sm := sub()
			if ad, isDone := sm.(askDoneMsg); isDone {
				return ad
			}
		}
	}
	return msg
}
