package modal_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/modal"
)

func TestSessionsModelSelfAndAllSixMuxPanes(t *testing.T) {
	t.Parallel()
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		CWD:           "/tmp/proj",
	}
	draft := modal.NewDraftState(st, nil, &session.ChangeSet{WithCaps: []string{"k8s"}}, "/tmp")

	var probedSockets []string
	discoverCalls := 0
	deps := modal.SessionsDeps{
		SelfPID:  101,
		StateDir: "/tmp/state",
		Draft:    draft,
		Discover: func(_ string) ([]sessionctl.Meta, error) {
			discoverCalls++
			return []sessionctl.Meta{
				{
					SchemaVersion: 1,
					PID:           101,
					Harness:       "claude",
					Profile:       "work",
					CWD:           "/tmp/proj",
					Socket:        "/tmp/state/ctl/101/api.sock",
					Panes: sessionctl.Panes{
						RexBlock:    "block:rex-1",
						HerdrPane:   "herdr-2",
						TmuxPane:    "%3",
						WeztermPane: "wez-4",
						ZellijPane:  "zel-5",
						KittyWindow: "kit-6",
					},
				},
				{
					SchemaVersion: 1,
					PID:           202,
					Harness:       "codex",
					Profile:       "personal",
					CWD:           "/tmp/other",
					Socket:        "/tmp/state/ctl/202/api.sock",
					Panes: sessionctl.Panes{
						TmuxPane: "%9",
					},
				},
				{
					SchemaVersion: 1,
					PID:           303,
					Harness:       "pi",
					CWD:           "/tmp/err",
					Socket:        "/tmp/state/ctl/303/api.sock",
				},
			}, nil
		},
		InspectPeer: func(_ context.Context, sockPath string) (sessionctl.InspectResponse, error) {
			probedSockets = append(probedSockets, sockPath)
			if strings.Contains(sockPath, "303") {
				return sessionctl.InspectResponse{}, errors.New("403 forbidden")
			}
			return sessionctl.InspectResponse{
				Staged: &session.ChangeSet{Gateway: "gw-beta"},
			}, nil
		},
	}

	th := tui.NewTheme()
	m := modal.NewSessionsModel(deps, th)
	m.SetTheme(th)
	if cmd := m.Init(); cmd != nil {
		m, _ = m.Update(cmd())
	}

	// Self PID 101 must NOT be dialed via InspectPeer.
	for _, s := range probedSockets {
		if strings.Contains(s, "101") {
			t.Fatalf("Tab 4 illegally dialed self socket %q", s)
		}
	}
	if len(probedSockets) != 2 {
		t.Fatalf("expected 2 peer probes, got %v", probedSockets)
	}

	view := m.View(120, 30)
	plainView := stripANSISeqs(view)
	for _, want := range []string{
		"PID 101 (this)",
		"PID 202",
		"[staged: 1]",
		"rex_block=block:rex-1",
		"herdr_pane=herdr-2",
		"tmux_pane=%3",
		"wezterm_pane=wez-4",
		"zellij_pane=zel-5",
		"kitty_window=kit-6",
		"peer probe: unavailable",
	} {
		if !strings.Contains(plainView, want) {
			t.Fatalf("Tab 4 view missing %q:\n%s", want, plainView)
		}
	}

	// Manual refresh via 'r'.
	var cmd tea.Cmd
	m, cmd = m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	if cmd != nil {
		m, _ = m.Update(cmd())
	}
	if discoverCalls != 2 {
		t.Fatalf("expected 2 discover calls after refresh, got %d", discoverCalls)
	}

	// Narrow 40x12 viewport and scroll keys must work cleanly.
	if small := m.View(40, 12); small == "" {
		t.Fatal("empty 40x12 view")
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	m, _ = m.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	if m.IsCapturingInput() || len(m.Entries()) != 3 {
		t.Fatalf("unexpected capturing=%v entries=%d", m.IsCapturingInput(), len(m.Entries()))
	}
}

func TestSessionsModelEmptyAndDiscoverError(t *testing.T) {
	t.Parallel()
	th := tui.NewTheme()

	mEmpty := modal.NewSessionsModel(modal.SessionsDeps{
		StateDir: "/tmp/state",
		Discover: func(_ string) ([]sessionctl.Meta, error) { return nil, nil },
	}, th)
	if cmd := mEmpty.Init(); cmd != nil {
		mEmpty, _ = mEmpty.Update(cmd())
	}
	if !strings.Contains(mEmpty.View(80, 20), "no active aide sessions") {
		t.Fatalf("expected empty sessions message, got:\n%s", mEmpty.View(80, 20))
	}

	mErr := modal.NewSessionsModel(modal.SessionsDeps{
		StateDir: "/tmp/state",
		Discover: func(_ string) ([]sessionctl.Meta, error) { return nil, errors.New("read failed") },
	}, th)
	if cmd := mErr.Init(); cmd != nil {
		mErr, _ = mErr.Update(cmd())
	}
	if !strings.Contains(mErr.View(80, 20), "read failed") {
		t.Fatalf("expected discover error in view, got:\n%s", mErr.View(80, 20))
	}
}

func TestSessionsModelScrollingAt60x10And40x12(t *testing.T) {
	t.Parallel()
	metas := make([]sessionctl.Meta, 0, 10)
	for i := 1; i <= 10; i++ {
		metas = append(metas, sessionctl.Meta{
			SchemaVersion: 1,
			PID:           1000 + i,
			Harness:       "claude",
			Profile:       "work",
			CWD:           "/tmp/proj",
		})
	}
	m := modal.NewSessionsModel(modal.SessionsDeps{
		StateDir: "/tmp/state",
		Discover: func(_ string) ([]sessionctl.Meta, error) { return metas, nil },
	}, tui.NewTheme())
	if cmd := m.Init(); cmd != nil {
		m, _ = m.Update(cmd())
	}

	before := m.View(60, 10)
	if !strings.Contains(before, "PID 1001") || strings.Contains(before, "PID 1010") {
		t.Fatalf("expected PID 1001 visible and PID 1010 below fold at 60x10:\n%s", before)
	}

	m, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	afterJ := m.View(60, 10)
	if afterJ == before {
		t.Fatalf("View(60, 10) unchanged after 'j':\n%s", afterJ)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	bottom := m.View(60, 10)
	if !strings.Contains(bottom, "PID 1010") {
		t.Fatalf("expected PID 1010 revealed after scrolling down:\n%s", bottom)
	}

	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	m, _ = m.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	if top := m.View(60, 10); top != before {
		t.Fatalf("expected scrolling back up to restore initial view:\ngot:\n%s\nwant:\n%s", top, before)
	}

	// WindowSizeMsg at 40x12 also scrolls cleanly.
	m, _ = m.Update(tea.WindowSizeMsg{Width: 40, Height: 12})
	b40 := m.View(40, 12)
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	a40 := m.View(40, 12)
	if a40 == b40 || !strings.Contains(a40, "PID 1010") {
		t.Fatalf("40x12 scrolling failed:\nbefore:\n%s\nafter:\n%s", b40, a40)
	}
}

func TestSessionsModelScrollingNoResizeFirstKeyUpAndModalSmallerThanTerminal(t *testing.T) {
	t.Parallel()
	makeModel := func(count int) modal.SessionsModel {
		metas := make([]sessionctl.Meta, 0, count)
		for i := 1; i <= count; i++ {
			metas = append(metas, sessionctl.Meta{
				SchemaVersion: 1,
				PID:           1000 + i,
				Harness:       "claude",
				Profile:       "work",
				CWD:           "/tmp/proj",
			})
		}
		m := modal.NewSessionsModel(modal.SessionsDeps{
			StateDir: "/tmp/state",
			Discover: func(_ string) ([]sessionctl.Meta, error) { return metas, nil },
		}, tui.NewTheme())
		if cmd := m.Init(); cmd != nil {
			m, _ = m.Update(cmd())
		}
		return m
	}

	// Failure Mode A: !m.sized (no tea.WindowSizeMsg) at 60x10 and 40x12.
	for _, size := range [][2]int{{60, 10}, {40, 12}} {
		w, h := size[0], size[1]
		var tab modal.TabModel = makeModel(10)
		before := tab.View(w, h)
		if !strings.Contains(before, "PID 1001") || strings.Contains(before, "PID 1010") {
			t.Fatalf("(%dx%d) expected PID 1001 visible and PID 1010 below fold:\n%s", w, h, before)
		}
		for i := 0; i < 6; i++ {
			tab, _ = tab.UpdateTab(tea.KeyPressMsg{Code: tea.KeyPgDown})
		}
		for i := 0; i < 6; i++ {
			tab, _ = tab.UpdateTab(tea.KeyPressMsg{Code: 'j', Text: "j"})
		}
		bottom := tab.View(w, h)
		if !strings.Contains(bottom, "PID 1010") {
			t.Fatalf("(%dx%d) expected PID 1010 at bottom:\n%s", w, h, bottom)
		}

		// Very first 'k' must scroll up visibly.
		tab, _ = tab.UpdateTab(tea.KeyPressMsg{Code: 'k', Text: "k"})
		afterK := tab.View(w, h)
		if afterK == bottom {
			t.Fatalf("(%dx%d) first 'k' after bottom did not scroll up:\n%s", w, h, afterK)
		}

		// Return to bottom with 'j', then very first KeyUp must scroll up visibly.
		tab, _ = tab.UpdateTab(tea.KeyPressMsg{Code: 'j', Text: "j"})
		if back := tab.View(w, h); back != bottom {
			t.Fatalf("(%dx%d) 'j' did not return to bottom:\ngot:\n%s\nwant:\n%s", w, h, back, bottom)
		}
		tab, _ = tab.UpdateTab(tea.KeyPressMsg{Code: tea.KeyUp})
		if afterUp := tab.View(w, h); afterUp == bottom {
			t.Fatalf("(%dx%d) first Up after bottom did not scroll up:\n%s", w, h, afterUp)
		}
	}

	// Failure Mode B: WindowSizeMsg(80x24) precedes centered modal View(60, 10) with 20 body lines (7 sessions x 2 lines + 6 dividers).
	m := makeModel(7)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	full := m.View(80, 24)
	if !strings.Contains(full, "PID 1007") {
		t.Fatalf("expected 20-line body to fit inside 80x24:\n%s", full)
	}
	before := m.View(60, 10)
	if strings.Contains(before, "PID 1007") {
		t.Fatalf("expected PID 1007 below fold at 60x10:\n%s", before)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	afterJ := m.View(60, 10)
	if afterJ == before {
		t.Fatalf("View(60, 10) failed to scroll on 'j' after WindowSizeMsg(80x24):\n%s", afterJ)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	afterPgDn := m.View(60, 10)
	if !strings.Contains(afterPgDn, "PID 1007") {
		t.Fatalf("View(60, 10) failed to reveal PID 1007 after Down+2xPgDown:\n%s", afterPgDn)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	if afterK := m.View(60, 10); afterK == afterPgDn {
		t.Fatalf("View(60, 10) failed to scroll up on first 'k' after WindowSizeMsg(80x24):\n%s", afterK)
	}

	// Zero-value struct safety (nil lastRenderSize).
	var zero modal.SessionsModel
	_ = zero.View(60, 10)
	zero, _ = zero.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	_ = zero.View(60, 10)
}

func TestSessionsModelScrollingGrowAndWidenFirstKeyUp(t *testing.T) {
	t.Parallel()
	makeModel := func() modal.SessionsModel {
		metas := make([]sessionctl.Meta, 0, 10)
		for i := 1; i <= 10; i++ {
			metas = append(metas, sessionctl.Meta{
				SchemaVersion: 1,
				PID:           1000 + i,
				Harness:       "claude",
				Profile:       "work",
				CWD:           "/tmp/proj",
				Panes: sessionctl.Panes{
					RexBlock:    "rex-1",
					HerdrPane:   "herdr-2",
					TmuxPane:    "%3",
					WeztermPane: "wez-4",
				},
			})
		}
		m := modal.NewSessionsModel(modal.SessionsDeps{
			StateDir: "/tmp/state",
			Discover: func(_ string) ([]sessionctl.Meta, error) { return metas, nil },
		}, tui.NewTheme())
		if cmd := m.Init(); cmd != nil {
			m, _ = m.Update(cmd())
		}
		return m
	}

	scrollToBottom := func(m modal.SessionsModel, w, h int) modal.SessionsModel {
		_ = m.View(w, h)
		for i := 0; i < 10; i++ {
			m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
		}
		for i := 0; i < 10; i++ {
			m, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
		}
		return m
	}

	// 1a. Grow vertically 60x10 -> 60x16 WITHOUT WindowSizeMsg.
	m1 := scrollToBottom(makeModel(), 60, 10)
	if v := m1.View(60, 10); !strings.Contains(v, "PID 1010") {
		t.Fatalf("expected PID 1010 at 60x10 bottom:\n%s", v)
	}
	grownBefore := m1.View(60, 16)
	if !strings.Contains(grownBefore, "PID 1010") {
		t.Fatalf("expected PID 1010 visible after grow to 60x16:\n%s", grownBefore)
	}
	m1, _ = m1.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	if afterK := m1.View(60, 16); afterK == grownBefore {
		t.Fatalf("SessionsModel 60x10 -> 60x16 (no WindowSizeMsg): very first 'k' did not scroll up:\n%s", afterK)
	}
	m1, _ = m1.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	m1, _ = m1.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	if afterUp := m1.View(60, 16); afterUp == grownBefore {
		t.Fatalf("SessionsModel 60x10 -> 60x16 (no WindowSizeMsg): very first Up did not scroll up:\n%s", afterUp)
	}

	// 1b. Grow vertically 60x10 -> 60x16 WITH WindowSizeMsg{60, 16}.
	m2 := scrollToBottom(makeModel(), 60, 10)
	m2, _ = m2.Update(tea.WindowSizeMsg{Width: 60, Height: 16})
	grownWSBefore := m2.View(60, 16)
	if !strings.Contains(grownWSBefore, "PID 1010") {
		t.Fatalf("expected PID 1010 visible after WindowSizeMsg 60x16:\n%s", grownWSBefore)
	}
	m2, _ = m2.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	if afterK := m2.View(60, 16); afterK == grownWSBefore {
		t.Fatalf("SessionsModel 60x10 -> 60x16 (with WindowSizeMsg): very first 'k' did not scroll up:\n%s", afterK)
	}
	m2, _ = m2.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	m2, _ = m2.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	if afterUp := m2.View(60, 16); afterUp == grownWSBefore {
		t.Fatalf("SessionsModel 60x10 -> 60x16 (with WindowSizeMsg): very first Up did not scroll up:\n%s", afterUp)
	}

	// 2. Widen horizontally 40x12 -> 80x12 (wrapped panes lines unwrap, shrinking maxOffset).
	m3 := scrollToBottom(makeModel(), 40, 12)
	if v := m3.View(40, 12); !strings.Contains(v, "PID 1010") {
		t.Fatalf("expected PID 1010 at 40x12 bottom:\n%s", v)
	}
	wideBefore := m3.View(80, 12)
	if !strings.Contains(wideBefore, "PID 1010") {
		t.Fatalf("expected PID 1010 visible after widen to 80x12:\n%s", wideBefore)
	}
	m3, _ = m3.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	if afterK := m3.View(80, 12); afterK == wideBefore {
		t.Fatalf("SessionsModel 40x12 -> 80x12: very first 'k' did not scroll up:\n%s", afterK)
	}
	m3, _ = m3.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	m3, _ = m3.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	if afterUp := m3.View(80, 12); afterUp == wideBefore {
		t.Fatalf("SessionsModel 40x12 -> 80x12: very first Up did not scroll up:\n%s", afterUp)
	}
}

func TestSessionsModelOverhaul_PanesIndentAndEntryDividers(t *testing.T) {
	t.Parallel()
	metas := []sessionctl.Meta{
		{
			SchemaVersion: 1,
			PID:           101,
			Harness:       "claude",
			Profile:       "work",
			CWD:           "/tmp/proj",
			Panes:         sessionctl.Panes{TmuxPane: "%1"},
		},
		{
			SchemaVersion: 1,
			PID:           202,
			Harness:       "codex",
			Profile:       "default",
			CWD:           "/tmp/other",
			Panes:         sessionctl.Panes{TmuxPane: "%2"},
		},
	}
	m := modal.NewSessionsModel(modal.SessionsDeps{
		SelfPID:  101,
		StateDir: "/tmp/state",
		Discover: func(_ string) ([]sessionctl.Meta, error) { return metas, nil },
	}, tui.NewTheme())
	if cmd := m.Init(); cmd != nil {
		m, _ = m.Update(cmd())
	}

	view := m.View(80, 20)
	if !strings.Contains(view, "\n  panes: tmux_pane=%1") {
		t.Fatalf("expected 2-space indented panes line:\n%s", view)
	}
	if !strings.Contains(view, strings.Repeat("─", 40)) {
		t.Fatalf("expected divider between multiple session entries:\n%s", view)
	}
}

func TestSessionsModel_SanitizesControlChars(t *testing.T) {
	t.Parallel()
	metas := []sessionctl.Meta{
		{
			SchemaVersion: 1,
			PID:           4242,
			Harness:       "claude\r\x1b[8m",
			Profile:       "work\x1b]8;;https://evil\x1b\\",
			CWD:           "/tmp/proj\r\x1b[31mspoof",
			Panes:         sessionctl.Panes{TmuxPane: "%1\r\x1b_Gi=1,a=q\x1b\\"},
		},
		{
			SchemaVersion: 1,
			PID:           4243,
			Harness:       "codex",
			Profile:       "default",
			ProjectRoot:   "/tmp/root\r\x1b[8mhidden",
		},
	}
	noColor := true
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})
	m := modal.NewSessionsModel(modal.SessionsDeps{
		SelfPID:  9999,
		StateDir: "/tmp/state",
		Discover: func(_ string) ([]sessionctl.Meta, error) { return metas, nil },
	}, th)
	if cmd := m.Init(); cmd != nil {
		m, _ = m.Update(cmd())
	}

	view := m.View(80, 20)
	for _, forbidden := range []string{"\r", "\x1b[8m", "\x1b[31m", "\x1b]8;", "\x1b_"} {
		if strings.Contains(view, forbidden) {
			t.Fatalf("SessionsModel.View leaked control sequence %q:\n%q", forbidden, view)
		}
	}
}

func TestSessionsModel_EmptyStateDirSkipsDiscover(t *testing.T) {
	t.Parallel()
	discoverCalled := false
	m := modal.NewSessionsModel(modal.SessionsDeps{
		StateDir: "",
		Discover: func(string) ([]sessionctl.Meta, error) {
			discoverCalled = true
			return nil, nil
		},
	}, tui.NewTheme())
	if cmd := m.Init(); cmd != nil {
		m, _ = m.Update(cmd())
	}
	if discoverCalled {
		t.Fatal("Discover must not be called when StateDir is empty")
	}
	if view := m.View(80, 20); !strings.Contains(view, "HOME") {
		t.Fatalf("expected error mentioning HOME/XDG_STATE_HOME in view, got:\n%s", view)
	}
}
