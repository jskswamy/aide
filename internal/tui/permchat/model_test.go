package permchat

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	zone "github.com/lrstanley/bubblezone/v2"

	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/tui"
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
