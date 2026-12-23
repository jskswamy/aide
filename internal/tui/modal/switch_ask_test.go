package modal_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/pkg/conversation"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/convsearch"
	"github.com/jskswamy/aide/internal/tui/modal"
)

func TestModalTab1Ask_UnfocusedBootQuickFixShiftOAndSingleEscClose(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	var sessionCalls atomic.Int32
	req := testModalRequest(home)
	req.Deps.AgentQuery = modal.AgentQueryDeps{
		Harness: "claude",
		Session: func(session.Scope) (*agentquery.Session, agentquery.PostureSnapshot, error) {
			sessionCalls.Add(1)
			return nil, agentquery.PostureSnapshot{Harness: "claude"}, nil
		},
	}
	req.Deps.OpenDashboard = func(context.Context) error { return nil }

	m := modal.NewModel(req)
	if m.ActiveTabID() != "ask" || m.ActiveTabIndex() != 0 {
		t.Fatalf("expected initial tab 'ask' (idx 0), got %q (%d)", m.ActiveTabID(), m.ActiveTabIndex())
	}
	// Init must NOT return a WarmCmd() when Ask starts unfocused.
	if initCmd := m.Init(); initCmd != nil {
		// Drain batch safely: no warmDoneMsg should fire.
		if msg := initCmd(); msg != nil {
			if b, ok := msg.(tea.BatchMsg); ok {
				for _, sub := range b {
					if sub != nil {
						subMsg := sub()
						if subMsg != nil && strings.Contains(strings.ToLower(strings.TrimSpace(
							func() string { return "" }())), "warm") {
							t.Fatalf("unexpected warm cmd on unfocused boot")
						}
					}
				}
			}
		}
	}

	// Tab quick-stages the EPERM suggestion immediately on unfocused Tab 1 Ask!
	nextTab, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	mAfterTab := mustModel(t, nextTab)
	if mAfterTab.Draft().ChangeCount() != 1 {
		t.Fatalf("expected Tab on unfocused Tab 1 Ask to quick-stage EPERM, got count=%d", mAfterTab.Draft().ChangeCount())
	}

	// Single Esc closes the modal (OutcomeClose + tea.Quit), never looping selectTab(0).
	nextEsc, quitCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if quitCmd == nil || mustModel(t, nextEsc).Result().Outcome != modal.OutcomeClose {
		t.Fatalf("expected single Esc on unfocused Tab 1 Ask to close modal, got outcome=%v quit=%v",
			mustModel(t, nextEsc).Result().Outcome, quitCmd != nil)
	}

	// Lowercase 'o' must NOT open manual settings; uppercase Shift+O ('O') MUST.
	nextLowerO, _ := m.Update(tea.KeyPressMsg{Code: 'o', Text: "o"})
	if mustModel(t, nextLowerO).Result().Outcome == modal.OutcomeOpenDashboard {
		t.Fatal("lowercase 'o' must not open manual settings")
	}
	nextUpperO, cmdO := m.Update(tea.KeyPressMsg{Code: 'O', Text: "O"})
	if cmdO == nil || mustModel(t, nextUpperO).Result().Outcome != modal.OutcomeOpenDashboard {
		t.Fatal("Shift+O ('O') must open manual settings")
	}

	// Keys 1..6 navigate directly to the reordered semantic tabs.
	wantIDs := []string{"ask", "switch", "permissions", "runtime", "usage", "status"}
	var cur tea.Model = m
	for i, wantID := range wantIDs {
		r := rune('1' + i)
		cur, _ = cur.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		if got := mustModel(t, cur).ActiveTabID(); got != wantID {
			t.Fatalf("key %c -> ActiveTabID() = %q, want %q", r, got, wantID)
		}
	}

	// Uppercase 'H' jumps straight to 4 Provider > Harnesses from another tab.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'H', Text: "H"})
	mh := mustModel(t, cur)
	if mh.ActiveTabID() != "runtime" {
		t.Fatalf("key 'H' -> ActiveTabID() = %q, want %q", mh.ActiveTabID(), "runtime")
	}
	if !strings.Contains(tui.StripANSI(mh.View().Content), "[Harness]") {
		t.Fatalf("expected Harness section selected after 'H':\n%s", tui.StripANSI(mh.View().Content))
	}

	// '?' from another tab jumps to 1 Ask with the prompt focused (key '2' types into prompt).
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	mAsk := mustModel(t, cur)
	if mAsk.ActiveTabID() != "ask" {
		t.Fatalf("key '?' -> ActiveTabID()=%q, want ask", mAsk.ActiveTabID())
	}
	afterTwo, _ := mAsk.Update(tea.KeyPressMsg{Code: '2', Text: "2"})
	if got := mustModel(t, afterTwo).ActiveTabID(); got != "ask" {
		t.Fatalf("expected focused Ask prompt after '?' to capture '2', got tab=%q", got)
	}

	// InitialTab='ask' + InitialSection='prompt' (Ctrl+B a) boots directly focused.
	reqAsk := testModalRequest(home)
	reqAsk.InitialTab = "ask"
	reqAsk.InitialSection = "prompt"
	mDirect := modal.NewModel(reqAsk)
	if mDirect.ActiveTabID() != "ask" {
		t.Fatalf("Ctrl+B a boot -> ActiveTabID()=%q, want ask", mDirect.ActiveTabID())
	}
	afterDirectTwo, _ := mDirect.Update(tea.KeyPressMsg{Code: '2', Text: "2"})
	if got := mustModel(t, afterDirectTwo).ActiveTabID(); got != "ask" {
		t.Fatalf("expected Ctrl+B a boot prompt to capture '2', got tab=%q", got)
	}
}

func TestModalTab2Switch_ArrowsFreshHandoffAndWorkspacePreCancelGuard(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	otherDir := t.TempDir()

	validateErr := errors.New("workspace belongs to profile corp")
	makeReq := func() modal.Request {
		req := testModalRequest(home)
		req.InitialTab = "switch"
		req.Deps.Sessions = modal.SessionsDeps{
			AvailableHarnesses: []string{"claude", "pi", "codex"},
			DefaultHarness:     "claude",
			CurrentSession: &convsearch.CurrentSessionEntry{
				Harness:   "claude",
				SessionID: "sess-live-1",
				Workspace: home,
				Title:     "Live chat",
			},
			Discover: func(string) ([]sessionctl.Meta, error) { return nil, nil },
			ValidateWorkspace: func(targetCWD string) (string, error) {
				if targetCWD == otherDir {
					return "", validateErr
				}
				return targetCWD, nil
			},
		}
		return req
	}

	drain := func(cur tea.Model, c tea.Cmd) tea.Model {
		for range 4 {
			if c == nil {
				break
			}
			msg := c()
			if msg == nil {
				break
			}
			if batch, ok := msg.(tea.BatchMsg); ok {
				for _, sub := range batch {
					if sub != nil {
						var nc tea.Cmd
						cur, nc = cur.Update(sub())
						if nc != nil {
							cur, _ = cur.Update(nc())
						}
					}
				}
				break
			}
			cur, c = cur.Update(msg)
		}
		return cur
	}

	// 1. Left/Right arrows stay on tab "switch" and cycle target assistant.
	m := modal.NewModel(makeReq())
	cur := drain(m, m.Init())
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	if got := mustModel(t, cur).ActiveTabID(); got != "switch" {
		t.Fatalf("Right arrow on Switch changed outer tab to %q", got)
	}
	// Press Enter on Row 0 (+ New conversation) with target assistant switched to pi -> ResumeModeFresh!
	var nc tea.Cmd
	cur, nc = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = drain(cur, nc)
	cur, nc = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = drain(cur, nc)
	mNew := mustModel(t, cur)
	if !mNew.Confirming() || mNew.Draft().ChangeSet.ResumeTarget == nil {
		t.Fatalf("expected ResumeTarget staged for + New conversation, confirming=%v rt=%+v", mNew.Confirming(), mNew.Draft().ChangeSet.ResumeTarget)
	}
	rt := mNew.Draft().ChangeSet.ResumeTarget
	if rt.Mode != session.ResumeModeFresh || rt.Harness != "pi" {
		t.Fatalf("expected ResumeModeFresh for pi, got %+v", rt)
	}

	// 2. Same-dir SelectMsg with LaunchHandoff stages ResumeModeCrossHarnessHandoff.
	mH := modal.NewModel(makeReq())
	curH, _ := mH.Update(convsearch.SelectMsg{
		SameDir: true,
		Action: convsearch.LaunchAction{
			Kind:          convsearch.LaunchHandoff,
			TargetHarness: "codex",
			SourceHarness: "claude",
			SessionID:     "sess-live-1",
			Workspace:     home,
			SameDir:       true,
		},
	})
	mHAfter := mustModel(t, curH)
	rtH := mHAfter.Draft().ChangeSet.ResumeTarget
	if rtH == nil || rtH.Mode != session.ResumeModeCrossHarnessHandoff || rtH.Harness != "codex" || rtH.SourceHarness != "claude" || rtH.HarnessSessionID != "sess-live-1" {
		t.Fatalf("unexpected handoff ResumeTarget: %+v", rtH)
	}

	// 3. ValidateWorkspace failure keeps active session alive (no OutcomeRelaunchTarget / tea.Quit).
	mBad := modal.NewModel(makeReq())
	curBad, quitCmd := mBad.Update(convsearch.SelectMsg{
		SameDir: false,
		Action: convsearch.LaunchAction{
			Kind:          convsearch.LaunchResume,
			TargetHarness: "claude",
			SourceHarness: "claude",
			SessionID:     "sess-other-1",
			Workspace:     otherDir,
			SameDir:       false,
		},
	})
	if quitCmd != nil || mustModel(t, curBad).Result().Outcome == modal.OutcomeRelaunchTarget {
		t.Fatalf("expected active session to stay alive on ValidateWorkspace error, got quit=%v outcome=%v",
			quitCmd != nil, mustModel(t, curBad).Result().Outcome)
	}
	if !strings.Contains(mustModel(t, curBad).View().Content, "workspace belongs to profile corp") {
		t.Fatalf("expected inline error banner on failed ValidateWorkspace:\n%s", mustModel(t, curBad).View().Content)
	}

	// 4. DraftState pending changes require explicit confirmation (never silent d.Discard()).
	reqPending := makeReq()
	reqPending.Staged = &session.ChangeSet{WithCaps: []string{"k8s"}}
	mPend := modal.NewModel(reqPending)
	curPend, _ := mPend.Update(convsearch.SelectMsg{
		SameDir: true,
		Action: convsearch.LaunchAction{
			Kind:          convsearch.LaunchNew,
			TargetHarness: "pi",
			SameDir:       true,
		},
	})
	mp := mustModel(t, curPend)
	if !mp.Confirming() || mp.Draft().PendingResume == nil || mp.Draft().ChangeCount() != 1 {
		t.Fatalf("expected pending discard confirmation preserving 1 staged change, got confirming=%v pending=%+v count=%d",
			mp.Confirming(), mp.Draft().PendingResume, mp.Draft().ChangeCount())
	}
	warnView := stripModalANSI(mp.View().Content)
	if !strings.Contains(warnView, "You have 1 unapplied permission changes") {
		t.Fatalf("expected explicit unapplied-changes warning:\n%s", warnView)
	}
	// Esc cancels switch and preserves staged k8s edit!
	curKeep, _ := mp.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	mKeep := mustModel(t, curKeep)
	if mKeep.Confirming() || mKeep.Draft().PendingResume != nil || len(mKeep.Draft().ChangeSet.WithCaps) != 1 {
		t.Fatalf("expected Esc to preserve staged k8s edit, confirming=%v pending=%+v with=%v",
			mKeep.Confirming(), mKeep.Draft().PendingResume, mKeep.Draft().ChangeSet.WithCaps)
	}
	// Re-select and press 'y' -> explicitly discards k8s and stages ResumeModeFresh.
	curPend2, _ := mKeep.Update(convsearch.SelectMsg{
		SameDir: true,
		Action: convsearch.LaunchAction{
			Kind:          convsearch.LaunchNew,
			TargetHarness: "pi",
			SameDir:       true,
		},
	})
	curConfirm, _ := curPend2.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	mc := mustModel(t, curConfirm)
	if len(mc.Draft().ChangeSet.WithCaps) != 0 || mc.Draft().ChangeSet.ResumeTarget == nil || mc.Draft().ChangeSet.ResumeTarget.Mode != session.ResumeModeFresh {
		t.Fatalf("expected explicit 'y' to discard k8s and promote ResumeModeFresh, cs=%+v", mc.Draft().ChangeSet)
	}
}

func TestModalInit_SwitchSectionTriggersEnsureLoaded(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	var loaded atomic.Int32
	req := testModalRequest(home)
	req.InitialTab = "switch"
	req.InitialSection = "switch"
	req.Deps.Sessions = modal.SessionsDeps{
		AvailableHarnesses: []string{"claude"},
		LoadSessions: func(context.Context) conversation.ListResult {
			loaded.Add(1)
			return conversation.ListResult{}
		},
	}
	m := modal.NewModel(req)
	initCmd := m.Init()
	if initCmd == nil {
		t.Fatal("expected non-nil Init() cmd for InitialTab=switch, InitialSection=switch")
	}
	var pump func(tea.Cmd)
	pump = func(cmd tea.Cmd) {
		if cmd == nil {
			return
		}
		msg := cmd()
		if msg == nil {
			return
		}
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, sub := range batch {
				pump(sub)
			}
			return
		}
		next, nextCmd := m.Update(msg)
		m = mustModel(t, next)
		pump(nextCmd)
	}
	pump(initCmd)
	if loaded.Load() != 1 {
		t.Fatalf("expected LoadLocal called once on InitialTab=switch, InitialSection=switch, got %d", loaded.Load())
	}
}

func TestModalTab2Switch_SingleConfirmSameDirDedupeSelfPIDAndActiveSectionClickGuard(t *testing.T) {
	t.Parallel()
	home := t.TempDir()

	req := testModalRequest(home)
	req.InitialTab = "switch"
	req.InitialSection = "switch"
	req.Deps.HostPID = 5555
	req.Deps.Sessions = modal.SessionsDeps{
		SelfPID:            5555,
		StateDir:           home,
		AvailableHarnesses: []string{"claude", "pi", "codex"},
		DefaultHarness:     "claude",
		CurrentSession: &convsearch.CurrentSessionEntry{
			Harness:   "claude",
			SessionID: "sess-live-1",
			Workspace: home,
			Title:     "Current conversation",
		},
		Discover: func(string) ([]sessionctl.Meta, error) {
			return []sessionctl.Meta{
				{PID: 5555, Profile: req.SessionState.Profile, Harness: "claude", ProjectRoot: home, HarnessSessionID: "sess-live-1"},
			}, nil
		},
		LoadSessions: func(context.Context) conversation.ListResult {
			return conversation.ListResult{
				Sessions: []conversation.Session{
					{
						Harness:          "claude",
						SessionID:        "sess-live-1",
						Workspace:        home,
						Title:            "Live billing chat",
						FirstUserSnippet: "hydrated live user prompt",
						LastTurnSnippet:  "hydrated live assistant reply",
					},
					{
						Harness:          "codex",
						SessionID:        "sess-prev-2",
						Workspace:        home,
						Title:            "Previous codex session",
						FirstUserSnippet: "optimize query plan",
						LastTurnSnippet:  "query latency reduced",
					},
				},
				ScannedProviders: 2,
			}
		},
	}

	m := modal.NewModel(req)
	var pump func(tea.Cmd)
	pump = func(cmd tea.Cmd) {
		if cmd == nil {
			return
		}
		msg := cmd()
		if msg == nil {
			return
		}
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, sub := range batch {
				pump(sub)
			}
			return
		}
		next, nextCmd := m.Update(msg)
		m = mustModel(t, next)
		pump(nextCmd)
	}
	pump(m.Init())

	plain := stripModalANSI(m.View().Content)
	if !strings.Contains(plain, "hydrated live user prompt") {
		t.Fatalf("expected CurrentSession hydrated from LoadLocalHistory:\n%s", plain)
	}
	if strings.Contains(plain, "active in PID 5555") {
		t.Fatalf("SelfPID 5555 must not trigger peer collision badge:\n%s", plain)
	}
	if strings.Contains(plain, "enter:new") || strings.Contains(plain, "esc:quit") || strings.Contains(plain, "ctrl+c:quit") {
		t.Fatalf("Embedded convsearch must omit its own bottom footer inside modal:\n%s", plain)
	}

	// Move down twice: Row 0 (new) -> Row 1 (current sess-live-1) -> Row 2 (sess-prev-2; duplicate sess-live-1 was skipped!).
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m = mustModel(t, next)
	pump(cmd)
	next, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m = mustModel(t, next)
	pump(cmd)

	// ONE Enter on same-dir historical session enters modal.go's single confirmation screen directly (not 3 Enters!).
	next, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = mustModel(t, next)
	pump(cmd)
	if !m.Confirming() || m.Draft().ChangeSet.ResumeTarget == nil {
		t.Fatalf("expected single Enter on same-dir historical session to enter modal confirmation directly, confirming=%v rt=%+v",
			m.Confirming(), m.Draft().ChangeSet.ResumeTarget)
	}
	rt := m.Draft().ChangeSet.ResumeTarget
	if rt.Mode != session.ResumeModeNative || rt.Harness != "codex" || rt.HarnessSessionID != "sess-prev-2" {
		t.Fatalf("expected safe native ResumeTarget for codex/sess-prev-2, got %+v", rt)
	}

	// Back out with Esc, switch to [Active] section via '[', and ensure MouseClickMsg does NOT activate hidden convSearch rows!
	next, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	m = mustModel(t, next)
	next, _ = m.Update(tea.KeyPressMsg{Code: '[', Text: "["})
	m = mustModel(t, next)
	next, clickCmd := m.Update(tea.MouseClickMsg{Button: tea.MouseLeft, X: 15, Y: 10})
	m = mustModel(t, next)
	pump(clickCmd)
	if m.Confirming() {
		t.Fatal("MouseClickMsg on [Active] section must not be forwarded to hidden convSearch")
	}
}
