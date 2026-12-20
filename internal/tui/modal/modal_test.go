package modal_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/convsearch"
	"github.com/jskswamy/aide/internal/tui/modal"
	"github.com/jskswamy/aide/internal/tui/yubikey"
	"github.com/jskswamy/aide/pkg/conversation"
	zone "github.com/lrstanley/bubblezone/v2"
)

var modalSGRColorRE = regexp.MustCompile(`\x1b\[[0-9;]*(?:3[0-7]|4[0-7]|9[0-7]|10[0-7]|(?:38|48);[0-9;]+)m`)
var modalANSIRE = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)

func stripModalANSI(s string) string {
	return modalANSIRE.ReplaceAllString(s, "")
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	ch  chan struct{}
}

func (s *syncBuffer) notifyCh() chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ch == nil {
		s.ch = make(chan struct{}, 1)
	}
	return s.ch
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	n, err := s.buf.Write(p)
	if s.ch == nil {
		s.ch = make(chan struct{}, 1)
	}
	ch := s.ch
	s.mu.Unlock()
	select {
	case ch <- struct{}{}:
	default:
	}
	return n, err
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

func (s *syncBuffer) waitFor(timeout time.Duration, pred func(string) bool) (string, bool) {
	ch := s.notifyCh()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		cur := s.String()
		if pred(cur) {
			return cur, true
		}
		select {
		case <-ch:
		case <-timer.C:
			cur = s.String()
			return cur, pred(cur)
		}
	}
}

func mustModel(t *testing.T, tm tea.Model) modal.Model {
	t.Helper()
	m, ok := tm.(modal.Model)
	if !ok {
		t.Fatalf("expected modal.Model, got %T", tm)
	}
	return m
}

func testModalRequest(home string) modal.Request {
	st := session.State{
		AideSessionID:    "sess-123",
		Profile:          "default",
		Harness:          "claude",
		HarnessSessionID: "claude-abc",
		Gateway:          "gw-a",
	}
	insp := modal.NewInspectFromSessionState(st)
	insp.Available.Gateways = []sessionctl.GatewaySummary{
		{Name: "gw-a", Kind: "gateway", Harnesses: []string{"claude"}},
		{Name: "gw-b", Kind: "gateway", Harnesses: []string{"claude", "codex"}},
	}
	insp.Available.Harnesses = []string{"claude", "codex", "gemini"}
	return modal.Request{
		PlainBackdrop:      "BACKDROP_ROW_1\nBACKDROP_ROW_2\nEPERM: " + filepath.Join(home, ".ssh", "id_ed25519"),
		Cols:               80,
		Rows:               24,
		Hotkey:             0x1D,
		SessionState:       st,
		CapabilityRegistry: capability.Builtins(),
		Deps: modal.Deps{
			Inspect: &insp,
			HomeDir: home,
			HostPID: 4242,
		},
	}
}

func TestModalViewLayout40x12AndNarrowNoOverflow(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")

	home := t.TempDir()
	req := testModalRequest(home)
	req.PlainBackdrop = strings.Repeat("BG_ALPHA_WIDE_日本語_1234567890_BACKDROP\n", 14)

	for _, sz := range [][2]int{{40, 12}, {18, 8}, {100, 30}} {
		req.Cols, req.Rows = sz[0], sz[1]
		m := modal.NewModel(req)
		view := m.View().Content
		lines := strings.Split(view, "\n")
		if len(lines) > sz[1] {
			t.Fatalf("size %dx%d: rendered %d rows (> %d)", sz[0], sz[1], len(lines), sz[1])
		}
		for i, line := range lines {
			if w := lipgloss.Width(line); w > sz[0] {
				t.Fatalf("size %dx%d row %d: width=%d (> %d): %q", sz[0], sz[1], i, w, sz[0], line)
			}
		}
		if sz[0] >= 40 {
			if !strings.Contains(view, "0 staged") {
				t.Fatalf("size %dx%d: footer missing '0 staged':\n%s", sz[0], sz[1], view)
			}
			if !strings.Contains(view, "BG_ALPHA") {
				t.Fatalf("size %dx%d: expected dimmed VT backdrop preserved around modal:\n%s", sz[0], sz[1], view)
			}
			if !modalSGRColorRE.MatchString(view) {
				t.Fatalf("size %dx%d: expected real ANSI colors when NO_COLOR is unset", sz[0], sz[1])
			}
		}
	}
}

func TestModalNoColorStripsAllSGRColors(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	req := testModalRequest(t.TempDir())
	var out bytes.Buffer
	req.Output = &out

	m := modal.NewModel(req)
	view := m.View().Content
	if modalSGRColorRE.MatchString(view) {
		t.Fatalf("NO_COLOR=1 modal emitted SGR color codes:\n%q", view)
	}
	if !strings.Contains(view, "1 Ask") || !strings.Contains(view, "2 Switch") || !strings.Contains(view, "3 Tools") || !strings.Contains(view, "4 Provider") || !strings.Contains(view, "6 Health") || !strings.Contains(view, "0 staged") {
		t.Fatalf("unexpected NO_COLOR view:\n%s", view)
	}

	var tm tea.Model = m
	for _, key := range []rune{'2', '3', '4', '5'} {
		tm, _ = tm.Update(tea.KeyPressMsg{Code: key, Text: string(key)})
		tabView := mustModel(t, tm).View().Content
		if modalSGRColorRE.MatchString(tabView) {
			t.Fatalf("NO_COLOR=1 modal tab %c emitted SGR color codes:\n%q", key, tabView)
		}
	}
}

func TestModalEPERMQuickStageAndTabRefresh(t *testing.T) {
	t.Parallel()
	req := testModalRequest(t.TempDir())
	m := modal.NewModel(req)

	if m.EPERMResult().Primary == nil || m.EPERMResult().Primary.PrimaryCap != "ssh" {
		t.Fatalf("expected ssh EPERM suggestion, got %+v", m.EPERMResult())
	}

	// First Tab quick-stages ssh without exiting or advancing tabs.
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if cmd != nil {
		t.Fatal("quick-stage Tab must not quit modal")
	}
	m2 := mustModel(t, next)
	if m2.ActiveTabIndex() != 0 {
		t.Fatalf("expected to stay on Tab 0 after quick-stage, got %d", m2.ActiveTabIndex())
	}
	if m2.Draft().ChangeCount() != 1 || !m2.Draft().IsCapabilityEffective("ssh") {
		t.Fatalf("expected ssh quick-staged, count=%d", m2.Draft().ChangeCount())
	}
	if !strings.Contains(m2.View().Content, "1 staged") {
		t.Fatalf("expected footer '1 staged':\n%s", m2.View().Content)
	}

	// Second Tab advances to Tab 2 since EPERM is already staged.
	next3, _ := m2.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	m3 := mustModel(t, next3)
	if m3.ActiveTabIndex() != 1 {
		t.Fatalf("expected second Tab to switch to Tab 1, got %d", m3.ActiveTabIndex())
	}

	// Numeric shortcuts 1..4 switch tabs.
	next4, _ := m3.Update(tea.KeyPressMsg{Code: '4', Text: "4"})
	if mustModel(t, next4).ActiveTabIndex() != 3 {
		t.Fatalf("key '4' did not switch to Tab 3")
	}
}

func TestModalPreStagedFooterAndZeroChangeEnterNoRestart(t *testing.T) {
	t.Parallel()
	req := testModalRequest(t.TempDir())
	mZero := modal.NewModel(req)

	// Enter with 0 staged changes must NOT enter confirm or quit.
	next, cmd := mZero.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd != nil {
		t.Fatal("Enter with 0 staged changes must not emit quit cmd")
	}
	if mustModel(t, next).Confirming() {
		t.Fatal("Enter with 0 staged changes must not enter confirmation screen")
	}

	// Pre-staged ChangeSet shows count immediately and enters confirm on 'A' (or Enter on Tools/Provider).
	req.InitialTab = "permissions"
	req.Staged = &session.ChangeSet{WithCaps: []string{"k8s"}, Gateway: "gw-b"}
	mStaged := modal.NewModel(req)
	if got := mStaged.Draft().ChangeCount(); got != 2 {
		t.Fatalf("pre-staged ChangeCount = %d, want 2", got)
	}
	if !strings.Contains(mStaged.View().Content, "2 staged") {
		t.Fatalf("expected '2 staged' in footer:\n%s", mStaged.View().Content)
	}

	nextConf, _ := mStaged.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	mConf := mustModel(t, nextConf)
	if !mConf.Confirming() {
		t.Fatal("expected Enter with staged changes to open confirmation screen")
	}
	confView := mConf.View().Content
	if !strings.Contains(confView, "k8s") || !strings.Contains(confView, "aide --resume sess-123") {
		t.Fatalf("confirmation view missing diff/resume cmd:\n%s", confView)
	}

	// Esc cancels confirmation and keeps modal open without restarting.
	nextEsc, cmdEsc := mConf.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if cmdEsc != nil {
		t.Fatal("Esc in confirmation must not quit modal")
	}
	if mustModel(t, nextEsc).Confirming() {
		t.Fatal("Esc in confirmation must exit confirming state")
	}
}

func TestModalConfirmValidationErrorKeepsOpenAndAppliesOnSuccess(t *testing.T) {
	t.Parallel()
	req := testModalRequest(t.TempDir())
	req.InitialTab = "permissions"
	req.Staged = &session.ChangeSet{Harness: "codex"}

	var calls atomic.Int32
	req.Deps.ValidateRestart = func(_ context.Context, _ *session.ChangeSet) error {
		if calls.Add(1) == 1 {
			return errors.New("corrupt .aide.yaml")
		}
		return nil
	}

	m := modal.NewModel(req)
	m1, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	mConf := mustModel(t, m1)
	if !strings.Contains(mConf.View().Content, "transfers conversation") {
		t.Fatalf("expected transfer preview on harness switch:\n%s", mConf.View().Content)
	}

	// Press 'y' -> returns async validation command.
	m2, cmd := mConf.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	if cmd == nil {
		t.Fatal("expected async validation cmd on confirm")
	}
	// Second immediate Enter while applying must be ignored (no double submit).
	m2b, cmd2b := mustModel(t, m2).Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd2b != nil {
		t.Fatal("expected duplicate submit while applying to be ignored")
	}

	msgFail := cmd()
	m3, quitCmd := mustModel(t, m2b).Update(msgFail)
	if quitCmd != nil {
		t.Fatal("failed validation must NOT quit modal")
	}
	mErr := mustModel(t, m3)
	if !mErr.Confirming() || !strings.Contains(mErr.View().Content, "corrupt .aide.yaml") {
		t.Fatalf("expected inline validation error on confirm screen:\n%s", mErr.View().Content)
	}

	// Retry confirm -> succeeds and quits with OutcomeRestart.
	m4, cmd2 := mErr.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	msgOK := cmd2()
	m5, quitOK := mustModel(t, m4).Update(msgOK)
	if quitOK == nil {
		t.Fatal("expected tea.Quit on validated confirm")
	}
	res := mustModel(t, m5).Result()
	if res.Outcome != modal.OutcomeRestart || res.ChangeSet == nil || res.ChangeSet.Harness != "codex" {
		t.Fatalf("unexpected restart result: %+v", res)
	}
}

func TestModalHotkeyAndEscHandling(t *testing.T) {
	t.Parallel()
	req := testModalRequest(t.TempDir())
	req.Hotkey = 0x1b // tui_key: "ctrl+["
	m := modal.NewModel(req)

	// Esc with Hotkey==0x1b closes modal cleanly without forwarding 0x1b.
	m1, cmd1 := m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if cmd1 == nil {
		t.Fatal("expected tea.Quit on Esc")
	}
	if res := mustModel(t, m1).Result(); res.Outcome != modal.OutcomeClose || len(res.ForwardBytes) != 0 {
		t.Fatalf("Esc with Hotkey=0x1b leaked bytes or wrong outcome: %+v", res)
	}

	// Non-0x1b hotkey forwards literal byte.
	req.Hotkey = 0x1d
	mCtrl := modal.NewModel(req)
	m2, cmd2 := mCtrl.Update(tea.KeyPressMsg{Code: ']', Mod: tea.ModCtrl})
	if cmd2 == nil {
		t.Fatal("expected tea.Quit on Ctrl+]")
	}
	if res := mustModel(t, m2).Result(); res.Outcome != modal.OutcomeForwardHotkey || string(res.ForwardBytes) != "\x1d" {
		t.Fatalf("expected forward 0x1d, got %+v", res)
	}
}

func TestModalOpenSettingsONilWiredDashboardAndGuards(t *testing.T) {
	t.Parallel()
	req := testModalRequest(t.TempDir())

	// When OpenDashboard == nil, 'O' stays open with info notice (while Ctrl+O is ignored).
	m := modal.NewModel(req)
	mCtrl, cmdCtrl := m.Update(tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl})
	if cmdCtrl != nil || mustModel(t, mCtrl).Result().Outcome != modal.OutcomeClose {
		t.Fatal("legacy Ctrl+O must not quit or trigger OpenDashboard")
	}
	if strings.Contains(mustModel(t, mCtrl).View().Content, "Standalone dashboard unavailable") {
		t.Fatalf("legacy Ctrl+O unexpectedly triggered dashboard notice:\n%s", mustModel(t, mCtrl).View().Content)
	}

	m1, cmd1 := m.Update(tea.KeyPressMsg{Code: 'O', Text: "O"})
	if cmd1 != nil {
		t.Fatal("O with nil OpenDashboard must not quit")
	}
	if view := mustModel(t, m1).View().Content; !strings.Contains(view, "Standalone dashboard unavailable in modal (run: aide config)") {
		t.Fatalf("expected info notice on O:\n%s", view)
	}

	// Guard 1: 'O' must NOT trigger OpenDashboard when activeTabIsCapturing() (e.g. '/' filter).
	reqGuard := testModalRequest(t.TempDir())
	reqGuard.Staged = &session.ChangeSet{WithCaps: []string{"ssh"}}
	reqGuard.Deps.OpenDashboard = func(_ context.Context) error { return nil }
	var tm tea.Model = modal.NewModel(reqGuard)
	tm, _ = tm.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	tm, _ = tm.Update(tea.KeyPressMsg{Code: 'O', Text: "O"})
	if mustModel(t, tm).Result().Outcome == modal.OutcomeOpenDashboard || !strings.Contains(mustModel(t, tm).View().Content, "O") {
		t.Fatal("'O' during active filter input must type into filter instead of triggering OutcomeOpenDashboard")
	}
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	tm, escCmd := tm.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if escCmd == nil || mustModel(t, tm).Result().Outcome != modal.OutcomeClose {
		t.Fatal("expected Esc after clearing filter to close modal")
	}

	// Guard 2: 'O' must NOT trigger OpenDashboard when confirming == true.
	tmConf := modal.NewModel(reqGuard)
	var ctm tea.Model = tmConf
	ctm, _ = ctm.Update(tea.KeyPressMsg{Code: 'A', Text: "A"})
	if !mustModel(t, ctm).Confirming() {
		t.Fatal("expected confirmation gate open")
	}
	ctm, cmdConfO := ctm.Update(tea.KeyPressMsg{Code: 'O', Text: "O"})
	if cmdConfO != nil || mustModel(t, ctm).Result().Outcome == modal.OutcomeOpenDashboard {
		t.Fatal("'O' while confirming must not trigger OutcomeOpenDashboard")
	}

	// When OpenDashboard != nil, modal.Run invokes OpenDashboard on 'O' and re-enters modal preserving state.
	var dashCalls atomic.Int32
	dashDoneOff := make(chan int, 1)
	inR, inW := io.Pipe()
	resizeCh := make(chan [2]int, 2)
	var outBuf syncBuffer
	req.Input = inR
	req.Output = &outBuf
	req.ResizeCh = resizeCh
	req.Deps.OpenDashboard = func(_ context.Context) error {
		dashCalls.Add(1)
		dashDoneOff <- len(outBuf.String())
		return nil
	}

	done := make(chan modal.Result, 1)
	errCh := make(chan error, 1)
	go func() {
		res, err := modal.Run(context.Background(), req)
		errCh <- err
		done <- res
	}()

	// Wait for initial render, send resize, 'O', wait for modal re-entry render, then Esc.
	if snap, ok := outBuf.waitFor(10*time.Second, func(s string) bool {
		return strings.Contains(stripModalANSI(s), "Esc:close")
	}); !ok {
		t.Fatalf("timed out waiting for initial modal render:\n%s", stripModalANSI(snap))
	}
	resizeCh <- [2]int{90, 26}
	_, _ = inW.Write([]byte{'O'})
	var reenterOff int
	select {
	case reenterOff = <-dashDoneOff:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for OpenDashboard; dashCalls=%d", dashCalls.Load())
	}
	if dashCalls.Load() != 1 {
		t.Fatalf("expected OpenDashboard called once, got %d", dashCalls.Load())
	}
	if snap, ok := outBuf.waitFor(10*time.Second, func(s string) bool {
		return len(s) > reenterOff && strings.Contains(stripModalANSI(s[reenterOff:]), "Esc:close")
	}); !ok {
		t.Fatalf("timed out waiting for modal re-entry render:\n%s", stripModalANSI(snap))
	}
	_, _ = inW.Write([]byte{0x1B})

	if err := <-errCh; err != nil {
		t.Fatalf("modal.Run error: %v", err)
	}
	res := <-done
	if res.Outcome != modal.OutcomeClose {
		t.Fatalf("expected OutcomeClose after dashboard return + Esc, got %v", res.Outcome)
	}
	if !strings.Contains(outBuf.String(), "\x1b[?1002h") {
		t.Fatalf("expected modal.Run with non-file Output to enable mouse cell motion (\\x1b[?1002h)")
	}
	close(resizeCh)
	_ = inW.Close()
}

func TestModalInnerSectionArrowsAndEscFilterClear(t *testing.T) {
	t.Parallel()
	req := testModalRequest(t.TempDir())
	req.InitialTab = "permissions"
	m := modal.NewModel(req)

	// Left arrow on Tab 3 (Permissions, idx 2) wraps inner section Caps -> Network without changing outer tab.
	m1, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
	mNet := mustModel(t, m1)
	if mNet.ActiveTabIndex() != 2 {
		t.Fatalf("Left arrow in Permissions switched outer tab to %d", mNet.ActiveTabIndex())
	}
	if !strings.Contains(mNet.View().Content, "Outbound (filtered)") {
		t.Fatalf("expected Left from Caps to enter Network section:\n%s", mNet.View().Content)
	}

	// 'm' in Network section cycles network mode to 'unrestricted'.
	m2, _ := mNet.Update(tea.KeyPressMsg{Code: 'm', Text: "m"})
	mAfter := mustModel(t, m2)
	if mAfter.Draft().EffectiveNetworkMode() != "unrestricted" {
		t.Fatalf("expected network mode 'unrestricted', got %q", mAfter.Draft().EffectiveNetworkMode())
	}

	// Right arrow wraps Network -> Caps.
	m3, _ := mAfter.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	mCaps := mustModel(t, m3)
	if !strings.Contains(stripModalANSI(mCaps.View().Content), "space:toggle") {
		t.Fatalf("expected Right from Network to return to Caps section:\n%s", mCaps.View().Content)
	}

	// Switch to Tab 4 (Provider/Runtime, idx 3) and verify Left/Right cycles inner sections (Overview -> Gateways).
	mRT0, _ := mCaps.Update(tea.KeyPressMsg{Code: '4', Text: "4"})
	mRT1, _ := mustModel(t, mRT0).Update(tea.KeyPressMsg{Code: tea.KeyRight})
	mGW := mustModel(t, mRT1)
	if mGW.ActiveTabIndex() != 3 {
		t.Fatalf("Right arrow in Runtime switched outer tab to %d", mGW.ActiveTabIndex())
	}
	if !strings.Contains(mGW.View().Content, "select gateway") {
		t.Fatalf("expected Right in Runtime to enter Gateways section:\n%s", mGW.View().Content)
	}

	// Confirm filter with Enter, then first Esc clears filter (stays open), second Esc closes modal.
	var tm tea.Model = mGW
	tm, _ = tm.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	tm, _ = tm.Update(tea.KeyPressMsg{Code: 'g', Text: "g"})
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(mustModel(t, tm).View().Content, "filter: g") {
		t.Fatalf("expected active filter in view:\n%s", mustModel(t, tm).View().Content)
	}
	tm, cmdClear := tm.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if cmdClear != nil {
		t.Fatal("first Esc with active filter must clear filter instead of quitting modal")
	}
	if strings.Contains(mustModel(t, tm).View().Content, "filter: g") {
		t.Fatalf("expected filter cleared after Esc:\n%s", mustModel(t, tm).View().Content)
	}
	tm, cmdQuit := tm.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if cmdQuit == nil || mustModel(t, tm).Result().Outcome != modal.OutcomeClose {
		t.Fatal("second Esc must close modal")
	}
}

func TestModalBackdropShowsVisibleViewportTailNotStaleScrollback(t *testing.T) {
	t.Parallel()
	req := testModalRequest(t.TempDir())
	var sb strings.Builder
	sb.WriteString("STALE_TOP_SCROLLBACK_EPERM\n")
	for i := 1; i <= 40; i++ {
		sb.WriteString("RECENT_VIEWPORT_LINE\n")
	}
	req.PlainBackdrop = sb.String()
	req.Cols = 80
	req.Rows = 16

	m := modal.NewModel(req)
	view := m.View().Content
	if strings.Contains(view, "STALE_TOP_SCROLLBACK_EPERM") {
		t.Fatalf("backdrop rendered stale scrollback line instead of visible viewport tail:\n%s", view)
	}
	if !strings.Contains(view, "RECENT_VIEWPORT_LINE") {
		t.Fatalf("backdrop missing recent viewport lines:\n%s", view)
	}
}

func TestModal_PrevTab_And_ConfirmKeyPaths(t *testing.T) {
	t.Parallel()
	req := testModalRequest(t.TempDir())
	req.Staged = &session.ChangeSet{WithCaps: []string{"k8s"}}
	m := modal.NewModel(req)

	// Shift+Tab from tab 0 (Ask) wraps to tab 5 (Health); Left moves to tab 4 (Usage); '6' selects Health.
	m1, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if mustModel(t, m1).ActiveTabIndex() != 5 {
		t.Fatalf("ShiftTab active tab = %d, want 5", mustModel(t, m1).ActiveTabIndex())
	}
	m2, _ := m1.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
	if mustModel(t, m2).ActiveTabIndex() != 4 {
		t.Fatalf("Left active tab = %d, want 4", mustModel(t, m2).ActiveTabIndex())
	}

	// Enter confirmation screen, scroll with j/k/Up/Down, paste ignored, 'n' cancels, Ctrl+C closes.
	m3, _ := m2.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !mustModel(t, m3).Confirming() {
		t.Fatal("expected confirming=true")
	}
	m4, _ := m3.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	m5, _ := m4.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	m6, _ := m5.Update(tea.PasteMsg{Content: "y"})
	if !mustModel(t, m6).Confirming() {
		t.Fatal("pasted 'y' must be ignored on confirm screen")
	}
	m7, _ := m6.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	if mustModel(t, m7).Confirming() {
		t.Fatal("'n' must cancel confirmation")
	}

	// Re-enter confirm and press Ctrl+C -> OutcomeClose + Quit.
	m8, _ := m7.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m9, quitCmd := m8.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if quitCmd == nil || mustModel(t, m9).Result().Outcome != modal.OutcomeClose {
		t.Fatalf("Ctrl+C in confirm = (%v, %v), want OutcomeClose+Quit", mustModel(t, m9).Result().Outcome, quitCmd)
	}
}

func TestModalInitialTabAndSectionTargeting(t *testing.T) {
	t.Parallel()
	home := t.TempDir()

	cases := []struct {
		name           string
		tab            string
		section        string
		wantTabIdx     int
		wantViewSubstr string
	}{
		{"capabilities", "permissions", "capabilities", 2, "space:toggle"},
		{"paths", "permissions", "paths", 2, "a:read  w:write"},
		{"runtime", "runtime", "", 3, "Auto-approve"},
		{"usage", "usage", "", 4, "Usage"},
		{"switch", "switch", "", 1, "Switch"},
		{"ask", "ask", "", 0, "Conversation"},
		{"health", "status", "", 5, "Health"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := testModalRequest(home)
			req.InitialTab = tc.tab
			req.InitialSection = tc.section
			m := modal.NewModel(req)
			if m.ActiveTabIndex() != tc.wantTabIdx {
				t.Fatalf("ActiveTabIndex() = %d, want %d", m.ActiveTabIndex(), tc.wantTabIdx)
			}
			if view := m.View().Content; !strings.Contains(stripModalANSI(view), tc.wantViewSubstr) {
				t.Fatalf("view missing %q:\n%s", tc.wantViewSubstr, view)
			}
		})
	}
}

func TestModalPathsLiveDirAutosuggestAndConfirmScopeCycle(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	targetDir := filepath.Join(home, "work", "myrepo")
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		t.Fatal(err)
	}

	req := testModalRequest(home)
	req.InitialTab = "permissions"
	req.InitialSection = "paths"
	m := modal.NewModel(req)

	// Start adding a readable path ('a'), type ~/work/my, press Tab to autocomplete, then Enter.
	var tm tea.Model = m
	tm, _ = tm.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	for _, r := range "~/work/my" {
		tm, _ = tm.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if view := mustModel(t, tm).View().Content; !strings.Contains(view, "~/work/myrepo/") {
		t.Fatalf("expected live directory suggestion ~/work/myrepo/ in view:\n%s", view)
	}
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if view := mustModel(t, tm).View().Content; !strings.Contains(view, "[✓ exists]") {
		t.Fatalf("expected [✓ exists] badge after Tab completion:\n%s", view)
	}
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	mAfterAdd := mustModel(t, tm)
	if got := mAfterAdd.Draft().ChangeSet.ExtraReadable; len(got) != 1 || got[0] != "~/work/myrepo/" {
		t.Fatalf("ExtraReadable = %v, want [~/work/myrepo/]", got)
	}

	// Enter Confirmation Gate, press 's' to cycle Session -> Project -> Profile -> Session.
	tm, _ = mAfterAdd.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	mConf := mustModel(t, tm)
	if !mConf.Confirming() || mConf.Draft().EffectiveScope() != session.ScopeSession {
		t.Fatalf("expected confirming with default ScopeSession, got confirming=%v scope=%q", mConf.Confirming(), mConf.Draft().EffectiveScope())
	}

	tm, _ = mConf.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
	mProj := mustModel(t, tm)
	if mProj.Draft().EffectiveScope() != session.ScopeProject {
		t.Fatalf("scope after 1st 's' = %q, want project", mProj.Draft().EffectiveScope())
	}
	if view := mProj.View().Content; !strings.Contains(view, "scope: project") {
		t.Fatalf("confirm diff missing project scope:\n%s", view)
	}

	tm, _ = mProj.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
	mProf := mustModel(t, tm)
	if mProf.Draft().EffectiveScope() != session.ScopeProfile {
		t.Fatalf("scope after 2nd 's' = %q, want profile", mProf.Draft().EffectiveScope())
	}
	if view := mProf.View().Content; !strings.Contains(view, "scope: profile") {
		t.Fatalf("confirm diff missing profile scope:\n%s", view)
	}

	// Confirm restart with Profile scope.
	tm, cmd := mProf.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("expected async validation cmd")
	}
	msg := cmd()
	tmDone, quitCmd := tm.Update(msg)
	if quitCmd == nil {
		t.Fatal("expected tea.Quit on confirm")
	}
	res := mustModel(t, tmDone).Result()
	if res.Outcome != modal.OutcomeRestart || res.ChangeSet == nil || res.ChangeSet.Scope != session.ScopeProfile {
		t.Fatalf("unexpected restart result: %+v", res)
	}
}

func TestModalEnterBehavior_InteractiveTabsApplyKeysAndFooterClick(t *testing.T) {
	home := t.TempDir()
	req := testModalRequest(home)
	req.InitialTab = "permissions"
	m := modal.NewModel(req)

	// 1. With 0 staged changes on TabPermissions > Caps, Enter toggles the highlighted cap (no "No staged changes" flash).
	var tm tea.Model = m
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	mAfterCap := mustModel(t, tm)
	if mAfterCap.Confirming() {
		t.Fatal("Enter with 0 staged on Caps must toggle cap, not open confirm")
	}
	if mAfterCap.Draft().ChangeCount() != 1 {
		t.Fatalf("expected 1 staged cap after Enter, got %d", mAfterCap.Draft().ChangeCount())
	}
	if strings.Contains(mAfterCap.View().Content, "No staged changes") {
		t.Fatalf("must not flash 'No staged changes' on interactive tab:\n%s", mAfterCap.View().Content)
	}

	// 2. With >0 staged changes, 'A' opens confirm gate; Esc closes it.
	tm, _ = mAfterCap.Update(tea.KeyPressMsg{Code: 'A', Text: "A"})
	if !mustModel(t, tm).Confirming() {
		t.Fatal("expected 'A' with staged changes to open confirm gate")
	}
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeyEsc})

	// 3. On TabPermissions > Network with pending changes:
	//    Arrow down to unselected "unrestricted" and press Enter -> selects it; press Enter again -> opens confirm gate.
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeyLeft}) // Caps -> Network
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeyDown}) // cursor to unrestricted
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	mNet := mustModel(t, tm)
	if mNet.Confirming() || mNet.Draft().EffectiveNetworkMode() != "unrestricted" {
		t.Fatalf("expected first Enter on unselected mode to select unrestricted (confirming=%v mode=%q)", mNet.Confirming(), mNet.Draft().EffectiveNetworkMode())
	}
	tm, _ = mNet.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !mustModel(t, tm).Confirming() {
		t.Fatal("expected second Enter on already-selected mode with pending changes to open confirm gate")
	}
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeyEsc})

	// 4. On TabRuntime (4 Provider) > Overview -> Enter jumps to Gateways; Enter on unselected gw-b selects it; Enter again confirms.
	tm, _ = tm.Update(tea.KeyPressMsg{Code: '4', Text: "4"}) // Runtime tab (Overview)
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeyDown})                      // Row 1: Gateway
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeyEnter})                     // Jump to Gateways
	if mustModel(t, tm).Confirming() || !strings.Contains(mustModel(t, tm).View().Content, "select gateway") {
		t.Fatalf("expected Enter on Overview Gateway row to jump to Gateways:\n%s", mustModel(t, tm).View().Content)
	}
	// Gateway list: 0=default, 1=none, 2=gw-a (selected), 3=gw-b. Move down 3x to gw-b.
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	mGW := mustModel(t, tm)
	if mGW.Confirming() || mGW.Draft().EffectiveGateway() != "gw-b" {
		t.Fatalf("expected Enter on unselected gw-b to select it (confirming=%v gw=%q)", mGW.Confirming(), mGW.Draft().EffectiveGateway())
	}
	tm, _ = mGW.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !mustModel(t, tm).Confirming() {
		t.Fatal("expected Enter on already-selected gw-b with pending changes to open confirm gate")
	}
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeyEsc})

	// 5. Footer [ Enter/A: Apply & Restart ] is clickable via bubblezone (ApplyZoneID).
	mFooter := mustModel(t, tm)
	view := mFooter.View().Content
	if !strings.Contains(view, "[ Enter/A: Apply & Restart ]") {
		t.Fatalf("expected clickable apply badge in footer:\n%s", view)
	}
	var applyZone *zone.ZoneInfo
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		applyZone = zone.Get(mFooter.ApplyZoneID())
		if !applyZone.IsZero() {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if applyZone == nil || applyZone.IsZero() {
		t.Fatal("expected non-zero bubblezone for modal-apply")
	}
	tm, _ = tm.Update(tea.MouseClickMsg{
		X:      applyZone.StartX + 1,
		Y:      applyZone.StartY,
		Button: tea.MouseLeft,
	})
	if !mustModel(t, tm).Confirming() {
		t.Fatal("expected clicking modal-apply footer badge to open confirm gate")
	}
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeyEsc})

	// Ctrl+S also opens confirm gate directly.
	tm, _ = tm.Update(tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl})
	if !mustModel(t, tm).Confirming() {
		t.Fatal("expected Ctrl+S with staged changes to open confirm gate")
	}
}

func TestModalEPERMGuidedCard_PAndCAndCustomCapabilityCreator(t *testing.T) {
	home := t.TempDir()
	wantSSHDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(wantSSHDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wantSSHDir, "id_ed25519"), []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Capability match: [P] quick-stages only GrantPath without enabling ssh cap.
	reqCap := testModalRequest(home)
	reqCap.Cols = 96
	reqCap.Rows = 26
	mCap := modal.NewModel(reqCap)
	viewCap := mCap.View().Content
	for _, want := range []string{
		"Permission denied (read): ~/.ssh/id_ed25519",
		"[Tab] Enable 'ssh' cap",
		"[P] Allow read ~/.ssh",
		"[C] New custom cap",
	} {
		if !strings.Contains(viewCap, want) {
			t.Fatalf("capability banner missing %q:\n%s", want, viewCap)
		}
	}

	tmP, cmdP := mCap.Update(tea.KeyPressMsg{Code: 'P', Text: "P"})
	if cmdP != nil {
		t.Fatal("pressing 'P' must not quit modal")
	}
	mAfterP := mustModel(t, tmP)
	if mAfterP.Draft().IsCapabilityEffective("ssh") {
		t.Fatal("pressing 'P' must not enable ssh capability")
	}
	if got := mAfterP.Draft().ChangeSet.ExtraReadable; len(got) != 1 || got[0] != wantSSHDir {
		t.Fatalf("ExtraReadable = %v, want [%s]", got, wantSSHDir)
	}
	if !strings.Contains(mAfterP.View().Content, "staged") {
		t.Fatalf("expected staged banner after [P]:\n%s", mAfterP.View().Content)
	}

	// 2. Path fallback: [C] opens pre-filled 2-field prompt, persists via CreateCustomCapability, and stages +cap:<name>.
	dsFile := filepath.Join(home, "Downloads", "dataset", "data.csv")
	reqPath := testModalRequest(home)
	reqPath.Cols = 96
	reqPath.Rows = 26
	reqPath.InitialTab = "runtime" // verify 'C' switches to Tab 0 Caps automatically
	reqPath.PlainBackdrop = "write " + dsFile + ": EPERM"

	var createdSpecs []modal.CustomCapabilitySpec
	reqPath.Deps.CreateCustomCapability = func(_ context.Context, spec modal.CustomCapabilitySpec) (capability.Capability, error) {
		createdSpecs = append(createdSpecs, spec)
		return capability.Capability{
			Name:        spec.Name,
			Description: spec.Description,
			Writable:    []string{"~/Downloads/dataset"},
		}, nil
	}

	mPath := modal.NewModel(reqPath)
	viewPath := mPath.View().Content
	for _, want := range []string{
		"Permission denied (write): ~/Downloads/dataset/data.csv",
		"[Tab] Allow write ~/Downloads/dataset",
		"[C] Save as custom capability",
	} {
		if !strings.Contains(viewPath, want) {
			t.Fatalf("path banner missing %q:\n%s", want, viewPath)
		}
	}

	// Press 'C' -> switches to Tab 3 (Tools/Permissions, idx 2) and shows pre-filled 2-field prompt.
	var tm tea.Model = mPath
	tm, _ = tm.Update(tea.KeyPressMsg{Code: 'C', Text: "C"})
	mPrompt := mustModel(t, tm)
	if mPrompt.ActiveTabIndex() != 2 {
		t.Fatalf("ActiveTabIndex() = %d, want 2 after pressing C", mPrompt.ActiveTabIndex())
	}
	promptView := mPrompt.View().Content
	if !strings.Contains(promptView, "Capability name:") || !strings.Contains(promptView, "Writable path:") {
		t.Fatalf("expected 2-field custom capability prompt:\n%s", promptView)
	}
	if !strings.Contains(promptView, "dataset") || !strings.Contains(promptView, "~/Downloads/dataset") {
		t.Fatalf("expected pre-filled slug and tilde path:\n%s", promptView)
	}

	// Press Tab (Field 1 -> Field 2) then Enter to accept defaults.
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	mCreated := mustModel(t, tm)
	if len(createdSpecs) != 1 || createdSpecs[0].Name != "dataset" || createdSpecs[0].Path != "~/Downloads/dataset" || !createdSpecs[0].Write {
		t.Fatalf("unexpected CreateCustomCapability call: %+v", createdSpecs)
	}
	if !mCreated.Draft().IsCapabilityEffective("dataset") || mCreated.Draft().ChangeCount() != 1 {
		t.Fatalf("expected dataset staged in draft, WithCaps=%v count=%d", mCreated.Draft().ChangeSet.WithCaps, mCreated.Draft().ChangeCount())
	}
	afterView := mCreated.View().Content
	if !strings.Contains(afterView, "staged") || !strings.Contains(afterView, "1 staged") {
		t.Fatalf("expected staged banner & footer after custom capability creation:\n%s", afterView)
	}

	// 3. In-memory fallback when CreateCustomCapability == nil still registers & stages +cap:<name>,
	// and clicking the [C] bubblezone badge triggers it.
	reqMem := testModalRequest(home)
	reqMem.Cols = 96
	reqMem.Rows = 26
	reqMem.PlainBackdrop = "write " + dsFile + ": EPERM"
	mMem := modal.NewModel(reqMem)
	_ = mMem.View().Content

	var capZone *zone.ZoneInfo
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		capZone = zone.Get(mMem.EPERMCapZoneID())
		if !capZone.IsZero() {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if capZone == nil || capZone.IsZero() {
		t.Fatal("expected non-zero bubblezone for EPERM [C] badge")
	}

	var tmMem tea.Model = mMem
	tmMem, _ = tmMem.Update(tea.MouseClickMsg{
		X:      capZone.StartX + 1,
		Y:      capZone.StartY,
		Button: tea.MouseLeft,
	})
	tmMem, _ = tmMem.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	tmMem, _ = tmMem.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	mMemDone := mustModel(t, tmMem)
	if !mMemDone.Draft().IsCapabilityEffective("dataset") {
		t.Fatal("expected dataset staged via mouse-clicked [C] with nil CreateCustomCapability")
	}

	// 4. Mouse click on [Tab] badge in capability EPERM stages primary capability.
	mClickTab := modal.NewModel(reqCap)
	_ = mClickTab.View().Content
	var tabZone *zone.ZoneInfo
	deadline = time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		tabZone = zone.Get(mClickTab.EPERMTabZoneID())
		if !tabZone.IsZero() {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if tabZone == nil || tabZone.IsZero() {
		t.Fatal("expected non-zero bubblezone for EPERM [Tab] badge")
	}
	tmTabClick, _ := mClickTab.Update(tea.MouseClickMsg{
		X:      tabZone.StartX + 1,
		Y:      tabZone.StartY,
		Button: tea.MouseLeft,
	})
	if !mustModel(t, tmTabClick).Draft().IsCapabilityEffective("ssh") {
		t.Fatal("expected ssh staged after clicking EPERM [Tab] badge")
	}
}

func TestModalClickScopePillCyclesScope(t *testing.T) {
	req := testModalRequest(t.TempDir())
	req.InitialTab = "permissions"
	m := modal.NewModel(req)
	_ = m.View().Content

	waitZone := func(id string) *zone.ZoneInfo {
		t.Helper()
		deadline := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(deadline) {
			z := zone.Get(id)
			if !z.IsZero() {
				return z
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for non-zero bubblezone %q", id)
		return nil
	}

	if got := m.Draft().EffectiveScope(); got != session.ScopeSession {
		t.Fatalf("initial scope = %q, want session", got)
	}

	var tm tea.Model = m
	for _, wantScope := range []session.Scope{session.ScopeProject, session.ScopeProfile, session.ScopeSession} {
		id := mustModel(t, tm).ScopeZoneID()
		z := waitZone(id)
		tm, _ = tm.Update(tea.MouseClickMsg{
			X:      z.StartX + 1,
			Y:      z.StartY,
			Button: tea.MouseLeft,
		})
		if got := mustModel(t, tm).Draft().EffectiveScope(); got != wantScope {
			t.Fatalf("scope after clicking pill = %q, want %q", got, wantScope)
		}
		zone.Clear(id)
		_ = mustModel(t, tm).View().Content
	}
}

func TestModalCtrlOReloadStateRefreshesCapabilitiesAndGateways(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	req := testModalRequest(home)

	// 1. Direct ReloadFromDashboard updates both Permissions capabilities and Runtime gateways.
	mDirect := modal.NewModel(req)
	regUpdated := make(map[string]capability.Capability, len(req.CapabilityRegistry)+1)
	maps.Copy(regUpdated, req.CapabilityRegistry)
	regUpdated["custom-db"] = capability.Capability{
		Name:        "custom-db",
		Description: "Custom database socket access",
		Readable:    []string{"~/db"},
	}
	inspUpdated := *req.Deps.Inspect
	inspUpdated.Available.Capabilities = append(
		append([]sessionctl.CapabilitySummary(nil), req.Deps.Inspect.Available.Capabilities...),
		sessionctl.CapabilitySummary{Name: "custom-db", Description: "Custom database socket access"},
	)
	inspUpdated.Available.Gateways = append(
		append([]sessionctl.GatewaySummary(nil), req.Deps.Inspect.Available.Gateways...),
		sessionctl.GatewaySummary{Name: "gw-new", Kind: "gateway", URL: "http://127.0.0.1:19999", Harnesses: []string{"claude"}},
	)
	mDirect.ReloadFromDashboard(regUpdated, &inspUpdated)

	// Filter for custom-db in Tab 3:Permissions > Caps and verify it is selectable.
	var tm tea.Model = mDirect
	tm, _ = tm.Update(tea.KeyPressMsg{Code: '3', Text: "3"})
	tm, _ = tm.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	for _, r := range "custom-db" {
		tm, _ = tm.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if view := mustModel(t, tm).View().Content; !strings.Contains(view, "custom-db") {
		t.Fatalf("expected custom-db in reloaded capabilities view:\n%s", view)
	}
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	if !mustModel(t, tm).Draft().IsCapabilityEffective("custom-db") {
		t.Fatal("expected custom-db to be toggleable after ReloadFromDashboard")
	}

	// Switch to Tab 4:Provider/Runtime > Gateways, scroll/filter to gw-new, and verify gw-new appears.
	tm, _ = tm.Update(tea.KeyPressMsg{Code: '4', Text: "4"})
	tm, _ = tm.Update(tea.KeyPressMsg{Code: 'g', Text: "g"})
	tm, _ = tm.Update(tea.KeyPressMsg{Code: 'G', Text: "G"})
	if view := mustModel(t, tm).View().Content; !strings.Contains(view, "gw-new") {
		t.Fatalf("expected gw-new in reloaded gateways view:\n%s", view)
	}

	// 2. End-to-end modal.Run 'O' triggers OpenDashboard -> ReloadState & ConfigChanged -> refreshes modal before re-entry.
	inR, inW := io.Pipe()
	var outBuf syncBuffer
	reqRun := testModalRequest(home)
	reqRun.InitialTab = "permissions"
	reqRun.Input = inR
	reqRun.Output = &outBuf

	regAAA := make(map[string]capability.Capability, len(regUpdated)+1)
	maps.Copy(regAAA, regUpdated)
	regAAA["aaa-custom-db"] = capability.Capability{Name: "aaa-custom-db", Description: "Custom DB"}
	inspAAA := inspUpdated
	inspAAA.Available.Capabilities = append(
		[]sessionctl.CapabilitySummary{{Name: "aaa-custom-db", Description: "Custom DB"}},
		inspUpdated.Available.Capabilities...,
	)

	var dashAdded atomic.Bool
	var reloadCalls atomic.Int32
	reqRun.Deps.OpenDashboard = func(_ context.Context) error {
		dashAdded.Store(true)
		return nil
	}
	reqRun.ConfigChanged = dashAdded.Load
	reqRun.Deps.ReloadState = func(_ context.Context) (map[string]capability.Capability, *sessionctl.InspectResponse) {
		reloadCalls.Add(1)
		if !dashAdded.Load() {
			return nil, nil
		}
		return regAAA, &inspAAA
	}

	done := make(chan modal.Result, 1)
	errCh := make(chan error, 1)
	go func() {
		res, err := modal.Run(context.Background(), reqRun)
		errCh <- err
		done <- res
	}()

	// Wait for initial render before sending 'O' so Bubble Tea input loop is ready under -race load.
	if snap, ok := outBuf.waitFor(10*time.Second, func(s string) bool {
		return strings.Contains(stripModalANSI(s), "Esc:close")
	}); !ok {
		t.Fatalf("timed out waiting for initial modal render:\n%s", stripModalANSI(snap))
	}
	// Trigger 'O' -> OpenDashboard -> ReloadState.
	_, _ = inW.Write([]byte{'O'})
	deadline := time.Now().Add(10 * time.Second)
	for reloadCalls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if reloadCalls.Load() != 1 {
		t.Fatalf("expected ReloadState called once after O, got %d", reloadCalls.Load())
	}

	deadline = time.Now().Add(10 * time.Second)
	for (!strings.Contains(outBuf.String(), "aaa-custom-db") || !strings.Contains(outBuf.String(), "Config updated")) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(outBuf.String(), "aaa-custom-db") {
		t.Fatalf("expected aaa-custom-db in re-entered modal view after ReloadState:\n%s", outBuf.String())
	}
	if !strings.Contains(stripModalANSI(outBuf.String()), "Config updated — restart session to apply") {
		t.Fatalf("expected Config updated restart banner after O change:\n%s", stripModalANSI(outBuf.String()))
	}
	_, _ = inW.Write([]byte{'q'})

	if err := <-errCh; err != nil {
		t.Fatalf("modal.Run error: %v", err)
	}
	res := <-done
	if res.Outcome != modal.OutcomeClose {
		t.Fatalf("expected OutcomeClose after O reload + q, got %+v", res)
	}
	_ = inW.Close()
}

func TestModalRuntimeEnvInputNotClipped(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	req := testModalRequest(home)
	req.Cols = 70
	req.Rows = 16
	req.InitialTab = "runtime"
	req.InitialSection = "env"
	req.Deps.Inspect.Effective.EnvNames = []string{"ENV_1", "ENV_2", "ENV_3", "ENV_4", "ENV_5", "ENV_6", "ENV_7", "ENV_8"}

	m := modal.NewModel(req)
	tm, _ := m.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	mCapturing := mustModel(t, tm)
	view := stripModalANSI(mCapturing.View().Content)
	for _, want := range []string{"Env var:", "Value:", "Enter:apply  Esc:cancel"} {
		if !strings.Contains(view, want) {
			t.Fatalf("2-field env input clipped; missing %q in modal view:\n%s", want, view)
		}
	}

	// Verify RuntimeModel.View directly at a tight height with both 2-field input and inline validation error.
	draft := modal.NewDraftState(req.SessionState, req.Deps.Inspect, nil, home)
	rt := modal.NewRuntimeModel(draft, modal.RuntimeDeps{}, tui.NewTheme())
	rt.SelectSection("env")
	rt, _ = rt.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	// Tab to Value field and press Enter with empty Env var to trigger inline error (4-line KeyValueInput).
	rt, _ = rt.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	rt, _ = rt.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	tight := stripModalANSI(rt.View(50, 10))
	lines := strings.Split(tight, "\n")
	if len(lines) > 10 {
		t.Fatalf("RuntimeModel.View(50, 10) returned %d lines (> 10):\n%s", len(lines), tight)
	}
	for _, want := range []string{"Env var:", "Value:", "Enter:apply  Esc:cancel", "cannot be empty"} {
		if !strings.Contains(tight, want) {
			t.Fatalf("RuntimeModel.View(50, 10) clipped %q:\n%s", want, tight)
		}
	}
}

func TestModalOverhaul_GeometryTitleDividerAndConfirmPolish(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")

	home := t.TempDir()
	req := testModalRequest(home)
	req.Cols = 180
	req.Rows = 52
	req.Staged = &session.ChangeSet{WithCaps: []string{"k8s"}}
	m := modal.NewModel(req)
	view := stripModalANSI(m.View().Content)

	// Top-border embedded session title & expanded 160x48 modal card, plus canonical heading line.
	if !strings.Contains(view, "aide · default (claude)") {
		t.Fatalf("expected canonical heading identity line:\n%s", view)
	}
	lines := strings.Split(view, "\n")
	if len(lines) != 52 {
		t.Fatalf("expected 52 terminal rows, got %d", len(lines))
	}
	// At 180x52, outerH=48 so 2 top + 2 bottom backdrop rows remain; card border starts at row 2.
	if !strings.Contains(lines[2], "╭─ aide session ─") {
		t.Fatalf("expected card top border at row 2 (outerH=48), got row 2=%q", lines[2])
	}
	start := strings.Index(lines[2], "╭")
	end := strings.Index(lines[2], "╮")
	if start < 0 || end < start {
		t.Fatalf("missing rounded top border in row 2=%q", lines[2])
	}
	if w := lipgloss.Width(lines[2][start : end+len("╮")]); w != 160 {
		t.Fatalf("expected expanded outerW=160 at 180 cols, got %d (%q)", w, lines[2])
	}
	// Structural horizontal divider above global footer.
	if !strings.Contains(view, strings.Repeat("─", 40)) {
		t.Fatalf("expected horizontal divider above global footer:\n%s", view)
	}

	// Confirm gate uses RenderKeyHints style without bracketed prompt.
	tm, _ := m.Update(tea.KeyPressMsg{Code: 'A', Text: "A"})
	confView := stripModalANSI(mustModel(t, tm).View().Content)
	for _, want := range []string{"y/Enter:confirm", "s:scope", "n/Esc:back", "j/k:scroll"} {
		if !strings.Contains(confView, want) {
			t.Fatalf("confirm view missing %q:\n%s", want, confView)
		}
	}
}

var modalZoneMarkerRE = regexp.MustCompile(`\x1b\[(\d+)z`)

func assertBalancedZoneMarkers(t *testing.T, label, rawView string) {
	t.Helper()
	counts := make(map[string]int)
	for _, m := range modalZoneMarkerRE.FindAllStringSubmatch(rawView, -1) {
		counts[m[1]]++
	}
	for id, n := range counts {
		if n%2 != 0 {
			t.Fatalf("%s has unbalanced zone marker id=%s (count=%d)", label, id, n)
		}
	}
}

func TestTrustPathSanitizationInDiffAndToggle(t *testing.T) {
	t.Setenv("NO_COLOR", "1")

	home := t.TempDir()
	req := testModalRequest(home)
	maliciousPath := filepath.Join(home, "evil\x1b[2A\rdir", ".aide.yaml")
	trustedMaliciousPath := filepath.Join(home, "trusted\x1b[2A\rdir", ".aide.yaml")
	req.Deps.Inspect.Effective.TrustFiles = []sessionctl.TrustSummary{
		{Path: maliciousPath, Status: "untrusted"},
		{Path: trustedMaliciousPath, Status: "trusted"},
	}

	draft := modal.NewDraftState(req.SessionState, req.Deps.Inspect, nil, home)
	draft.TrustApprovals[maliciousPath] = modal.TrustApproval{
		Path:   maliciousPath,
		SHA256: "deadbeef",
	}

	// 1. BuildChangeDiff must sanitize TrustApprovals path keys.
	diffLines := modal.BuildChangeDiff(draft)
	foundTrust := false
	for _, dl := range diffLines {
		if dl.Section == "trust" {
			foundTrust = true
			if strings.ContainsAny(dl.Label, "\x1b\r") {
				t.Fatalf("BuildChangeDiff trust Label leaked control chars: %q", dl.Label)
			}
			if strings.ContainsAny(dl.Detail, "\x1b\r") {
				t.Fatalf("BuildChangeDiff trust Detail leaked control chars: %q", dl.Detail)
			}
		}
	}
	if !foundTrust {
		t.Fatal("expected trust diff line in BuildChangeDiff")
	}

	// 2. toggleTrustByPath unstage infoMsg must sanitize path.
	sgrRE := regexp.MustCompile(`\x1b\[[0-9;]*m`)
	rt := modal.NewRuntimeModel(draft, modal.RuntimeDeps{}, tui.NewTheme())
	rt.SelectSection("trust")
	rt, _ = rt.Update(tea.KeyPressMsg{Code: 't', Text: "t"})
	unstagedView := sgrRE.ReplaceAllString(zone.Scan(rt.View(240, 20)), "")
	if strings.ContainsAny(unstagedView, "\x1b\r") {
		t.Fatalf("toggleTrustByPath unstage view leaked control chars: %q", unstagedView)
	}
	if !strings.Contains(unstagedView, "Unstaged trust approval") {
		t.Fatalf("expected unstage info message in view:\n%s", unstagedView)
	}

	// 3. toggleTrustByPath already-trusted errMsg must sanitize path.
	rt, _ = rt.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	rt, _ = rt.Update(tea.KeyPressMsg{Code: 't', Text: "t"})
	trustedView := sgrRE.ReplaceAllString(zone.Scan(rt.View(240, 20)), "")
	if strings.ContainsAny(trustedView, "\x1b\r") {
		t.Fatalf("toggleTrustByPath already-trusted view leaked control chars: %q", trustedView)
	}
	if !strings.Contains(trustedView, "is already trusted") {
		t.Fatalf("expected already-trusted error message in view:\n%s", trustedView)
	}
}

func TestModalNarrowBalancedZoneMarkers(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	tui.EnsureZoneManager()

	home := t.TempDir()
	req := testModalRequest(home)
	th := tui.NewTheme()
	draft := modal.NewDraftState(req.SessionState, req.Deps.Inspect, nil, home)

	// Scan EPERM from backdrop so we also test EPERM banner zone markers at narrow widths.
	reg := capability.Builtins()
	eperm := modal.ScanEPERM(req.PlainBackdrop, modal.DefaultEPERMScanLines, reg, nil, nil, home)
	if eperm.Primary == nil {
		t.Fatal("expected EPERM suggestion from testModalRequest backdrop")
	}

	sizes := [][2]int{
		{18, 8},
		{24, 10},
	}

	truncateLines := func(raw string, w int) string {
		lines := strings.Split(raw, "\n")
		for i := range lines {
			lines[i] = tui.Truncate(lines[i], w)
		}
		return strings.Join(lines, "\n")
	}

	for _, sz := range sizes {
		w, h := sz[0], sz[1]

		// EPERM banner pre-Scan at narrow width.
		banner := eperm.RenderBannerWithZones(th, w, false, home, "m-")
		assertBalancedZoneMarkers(t, "EPERM banner", banner)
		assertBalancedZoneMarkers(t, "EPERM banner truncated", truncateLines(banner, w))

		// Tab 1 (Permissions) pre-Scan at narrow width.
		perm := modal.NewPermissionsModel(draft, reg, th)
		permView := perm.View(w, h)
		assertBalancedZoneMarkers(t, "Tab 1 Permissions", permView)
		assertBalancedZoneMarkers(t, "Tab 1 Permissions truncated", truncateLines(permView, w))

		// Tab 2 (Runtime) across sections pre-Scan at narrow width.
		rt := modal.NewRuntimeModel(draft, modal.RuntimeDeps{}, th)
		for _, sec := range []string{"overview", "gateways", "harnesses", "trust", "env"} {
			rt.SelectSection(sec)
			rtView := rt.View(w, h)
			assertBalancedZoneMarkers(t, "Tab 2 Runtime/"+sec, rtView)
			assertBalancedZoneMarkers(t, "Tab 2 Runtime/"+sec+" truncated", truncateLines(rtView, w))
		}

		// Full Modal (Tab 1 & Tab 2) with staged changes renders cleanly at narrow sizes.
		reqSz := testModalRequest(home)
		reqSz.Cols = w
		reqSz.Rows = h
		reqSz.Staged = &session.ChangeSet{WithCaps: []string{"k8s"}}
		m := modal.NewModel(reqSz)
		if out := m.View().Content; modalZoneMarkerRE.MatchString(out) {
			t.Fatalf("leaked zone marker in Tab 1 modal View (%dx%d): %q", w, h, out)
		}
		tm, _ := m.Update(tea.KeyPressMsg{Code: '2', Text: "2"})
		if out := mustModel(t, tm).View().Content; modalZoneMarkerRE.MatchString(out) {
			t.Fatalf("leaked zone marker in Tab 2 modal View (%dx%d): %q", w, h, out)
		}
	}
}

func TestModalAlignedQuickMenuHighAccessScopeLabelsAndConfigUpdated(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	req := testModalRequest(home)
	req.Cols = 110
	req.Rows = 30
	req.CapabilityRegistry = map[string]capability.Capability{
		"aws":           capability.Builtins()["aws"],
		"custom-safe":   {Name: "custom-safe", Description: "Safe cache tool", Writable: []string{"~/.cache/safe-tool"}},
		"custom-unsafe": {Name: "custom-unsafe", Description: "Writes outside project", Writable: []string{"~/outside"}},
		"go":            capability.Builtins()["go"],
	}

	req.InitialTab = "permissions"
	m := modal.NewModel(req)
	initialPlain := stripModalANSI(m.View().Content)
	for _, want := range []string{"1 Ask", "2 Switch", "3 Tools", "4 Provider", "5 Usage", "6 Health", "Shift+O:settings", "Scope (s): [this session only] · .aide.yaml · profile"} {
		if !strings.Contains(initialPlain, want) {
			t.Fatalf("aligned Quick Menu missing %q:\n%s", want, initialPlain)
		}
	}
	// Built-in high access ("aws") and custom outside-project ("custom-unsafe") show [High Access].
	for _, line := range strings.Split(initialPlain, "\n") {
		isListRow := strings.Contains(line, "[ ] ") || strings.Contains(line, "[x] ")
		if !isListRow {
			continue
		}
		if strings.Contains(line, "aws") && !strings.Contains(line, "[High Access]") {
			t.Fatalf("expected [High Access] on aws row: %q", line)
		}
		if strings.Contains(line, "custom-unsafe") && !strings.Contains(line, "[High Access]") {
			t.Fatalf("expected [High Access] on custom-unsafe row: %q", line)
		}
		if strings.Contains(line, "custom-safe") && strings.Contains(line, "[High Access]") {
			t.Fatalf("custom-safe should NOT show [High Access]: %q", line)
		}
	}

	// Stage custom-unsafe -> shows [High Access] [staged] [this session only], and Security Notice on confirm.
	var tm tea.Model = m
	tm, _ = tm.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	for _, r := range "custom-unsafe" {
		tm, _ = tm.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	stagedPlain := stripModalANSI(mustModel(t, tm).View().Content)
	if !strings.Contains(stagedPlain, "[High Access] [staged] [this session only]") {
		t.Fatalf("expected explicit High Access + staged + scope badges:\n%s", stagedPlain)
	}

	// Cycle scope to .aide.yaml and check badge updates to [.aide.yaml], then profile -> [profile].
	tm, _ = tm.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
	if !strings.Contains(stripModalANSI(mustModel(t, tm).View().Content), "[High Access] [staged] [.aide.yaml]") {
		t.Fatalf("expected [.aide.yaml] scope badge on staged capability:\n%s", mustModel(t, tm).View().Content)
	}
	tm, _ = tm.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
	if !strings.Contains(stripModalANSI(mustModel(t, tm).View().Content), "[High Access] [staged] [profile]") {
		t.Fatalf("expected [profile] scope badge on staged capability:\n%s", mustModel(t, tm).View().Content)
	}

	// Confirmation gate must display Security Notice banner for staged high-access cap.
	tm, _ = tm.Update(tea.KeyPressMsg{Code: 'A', Text: "A"})
	confPlain := stripModalANSI(mustModel(t, tm).View().Content)
	if !strings.Contains(confPlain, "Security Notice: staging high-access tool(s): custom-unsafe") {
		t.Fatalf("confirmation view missing Security Notice banner:\n%s", confPlain)
	}
	if !strings.Contains(confPlain, "Apply scope (s):") || !strings.Contains(confPlain, "[profile]") {
		t.Fatalf("confirmation view missing Apply scope (s): ... [profile]:\n%s", confPlain)
	}

	// ConfigUpdated=true renders restart banner and permits 'A' -> restart even when 0 changes staged.
	reqCfg := testModalRequest(home)
	reqCfg.Cols = 110
	reqCfg.Rows = 30
	reqCfg.ConfigUpdated = true
	var cfgModel tea.Model = modal.NewModel(reqCfg)
	cfgPlain := stripModalANSI(mustModel(t, cfgModel).View().Content)
	if !strings.Contains(cfgPlain, "Config updated — restart session to apply") || !strings.Contains(cfgPlain, "[ A: Restart ]") {
		t.Fatalf("ConfigUpdated view missing banner or Restart badge:\n%s", cfgPlain)
	}
	cfgModel, _ = cfgModel.Update(tea.KeyPressMsg{Code: 'A', Text: "A"})
	if !mustModel(t, cfgModel).Confirming() {
		t.Fatal("expected 'A' with ConfigUpdated=true to open confirmation gate")
	}
	if !strings.Contains(stripModalANSI(mustModel(t, cfgModel).View().Content), "updated on disk (restart session to apply)") {
		t.Fatalf("confirmation view missing disk config update diff line:\n%s", mustModel(t, cfgModel).View().Content)
	}
	cfgModel, cmd := cfgModel.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	if cmd == nil {
		t.Fatal("expected validation command on ConfigUpdated confirm")
	}
	cfgModel, quitCmd := cfgModel.Update(cmd())
	if quitCmd == nil {
		t.Fatal("expected tea.Quit on ConfigUpdated restart confirm")
	}
	if res := mustModel(t, cfgModel).Result(); res.Outcome != modal.OutcomeRestart || res.ChangeSet != nil {
		t.Fatalf("expected OutcomeRestart with nil ChangeSet for disk-only restart, got %+v", res)
	}
}

func TestModalAlignedQuickMenuHighAccessRedBadgeColor(t *testing.T) {
	home := t.TempDir()
	reqColor := testModalRequest(home)
	reqColor.Cols = 110
	reqColor.Rows = 30
	reqColor.CapabilityRegistry = map[string]capability.Capability{
		"aws": capability.Builtins()["aws"],
	}
	t.Setenv("NO_COLOR", "")
	reqColor.InitialTab = "permissions"
	mColor := modal.NewModel(reqColor)
	noColorFalse := false
	wantBadge := tui.NewTheme(tui.ThemeOptions{NoColor: &noColorFalse}).StatusErr.Render("[High Access]")
	if colorView := mColor.View().Content; !strings.Contains(colorView, wantBadge) {
		t.Fatalf("expected red StatusErr-styled %q in color modal view", wantBadge)
	}
}

func TestModalAlignedQuickMenu_CustomizedBuiltinHighAccess(t *testing.T) {
	home := t.TempDir()
	req := testModalRequest(home)
	req.Cols = 110
	req.Rows = 30
	req.CapabilityRegistry = capability.MergedRegistry(map[string]capability.Capability{
		"github": {Name: "github", Writable: []string{"~/prod"}},
		"npm":    {Name: "npm", Writable: []string{"~/.cache/npm-safe"}},
	})

	req.InitialTab = "permissions"
	m := modal.NewModel(req)
	plain := stripModalANSI(m.View().Content)
	for _, line := range strings.Split(plain, "\n") {
		if !strings.Contains(line, "[ ] ") && !strings.Contains(line, "[x] ") {
			continue
		}
		if strings.Contains(line, "github") && !strings.Contains(line, "[High Access]") {
			t.Fatalf("customized github with Writable:[~/prod] missing [High Access]: %q", line)
		}
		if strings.Contains(line, "npm") && strings.Contains(line, "[High Access]") {
			t.Fatalf("npm with safe cache override should NOT show [High Access]: %q", line)
		}
		if strings.Contains(line, " go ") && strings.Contains(line, "[High Access]") {
			t.Fatalf("unmodified builtin go should NOT show [High Access]: %q", line)
		}
	}

	// Stage customized github and press 'A' -> confirmation gate must show Security Notice.
	var tm tea.Model = m
	tm, _ = tm.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	for _, r := range "github" {
		tm, _ = tm.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	if staged := stripModalANSI(mustModel(t, tm).View().Content); !strings.Contains(staged, "[High Access] [staged]") {
		t.Fatalf("expected [High Access] [staged] on customized github:\n%s", staged)
	}
	tm, _ = tm.Update(tea.KeyPressMsg{Code: 'A', Text: "A"})
	confPlain := stripModalANSI(mustModel(t, tm).View().Content)
	if !strings.Contains(confPlain, "Security Notice: staging high-access tool(s): github") {
		t.Fatalf("confirmation gate missing Security Notice for customized github:\n%s", confPlain)
	}
}

func TestModalRun_ResizeHandoffAcrossOpenDashboard(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	inR, inW := io.Pipe()
	defer func() {
		_ = inW.Close()
		_ = inR.Close()
	}()
	var outBuf syncBuffer
	resizeCh := make(chan [2]int, 4)
	defer close(resizeCh)

	var (
		sizeMu  sync.Mutex
		curCols = 80
		curRows = 24
	)
	getSize := func() (int, int) {
		sizeMu.Lock()
		defer sizeMu.Unlock()
		return curCols, curRows
	}
	sendResize := func(w, h int) {
		sizeMu.Lock()
		curCols, curRows = w, h
		sizeMu.Unlock()
		resizeCh <- [2]int{w, h}
	}

	dashSawSize := make(chan [2]int, 1)
	dashDoneOff := make(chan int, 1)

	req := testModalRequest(home)
	req.Cols = 80
	req.Rows = 24
	req.Input = inR
	req.Output = &outBuf
	req.ResizeCh = resizeCh
	req.CurrentSize = getSize
	req.Deps.OpenDashboard = func(_ context.Context) error {
		w, h := getSize()
		dashSawSize <- [2]int{w, h}
		// Simulate terminal resize while inside OpenDashboard (and consume ResizeCh as dashboard does).
		sendResize(68, 20)
		select {
		case <-resizeCh:
		case <-time.After(time.Second):
		}
		dashDoneOff <- len(outBuf.String())
		return nil
	}

	done := make(chan modal.Result, 1)
	errCh := make(chan error, 1)
	go func() {
		res, err := modal.Run(context.Background(), req)
		errCh <- err
		done <- res
	}()

	if snap, ok := outBuf.waitFor(10*time.Second, func(s string) bool {
		return strings.Contains(stripModalANSI(s), "Esc:close")
	}); !ok {
		t.Fatalf("timed out waiting for initial 80x24 modal render:\n%s", stripModalANSI(snap))
	}

	// Resize to 120x34 while modal is open, wait for 120x34 layout, then open dashboard via 'O'.
	offWide := len(outBuf.String())
	sendResize(120, 34)
	if snap, ok := outBuf.waitFor(10*time.Second, func(s string) bool {
		if len(s) <= offWide {
			return false
		}
		plain := stripModalANSI(s[offWide:])
		for _, line := range strings.Split(plain, "\n") {
			if lipgloss.Width(strings.TrimRight(line, "\r")) >= 100 {
				return true
			}
		}
		return false
	}); !ok {
		t.Fatalf("timed out waiting for 120x34 modal redraw:\n%s", stripModalANSI(snap[offWide:]))
	}

	_, _ = inW.Write([]byte{'O'})
	var gotDashSize [2]int
	select {
	case gotDashSize = <-dashSawSize:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for OpenDashboard")
	}
	if gotDashSize != [2]int{120, 34} {
		t.Fatalf("OpenDashboard observed size = %v, want [120 34]", gotDashSize)
	}

	var reenterOff int
	select {
	case reenterOff = <-dashDoneOff:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for OpenDashboard completion")
	}

	// Resumed modal must immediately render at 68x20 (box outerW = 64, never >= 70).
	snap, ok := outBuf.waitFor(3*time.Second, func(s string) bool {
		if len(s) <= reenterOff {
			return false
		}
		return strings.Contains(stripModalANSI(s[reenterOff:]), "Esc:close")
	})
	if !ok {
		t.Fatalf("timed out waiting for resumed modal render:\n%s", stripModalANSI(snap[reenterOff:]))
	}
	resumedPlain := stripModalANSI(snap[reenterOff:])
	for _, line := range strings.Split(resumedPlain, "\n") {
		if w := lipgloss.Width(strings.TrimRight(line, "\r")); w > 68 {
			t.Fatalf("resumed modal rendered line width %d > 68 (expected 68x20 reflow):\n%s", w, resumedPlain)
		}
	}

	_, _ = inW.Write([]byte{0x1B})
	if err := <-errCh; err != nil {
		t.Fatalf("modal.Run error: %v", err)
	}
	if res := <-done; res.Outcome != modal.OutcomeClose {
		t.Fatalf("Outcome = %v, want OutcomeClose", res.Outcome)
	}
}

func TestPermissionsListSanitizesEscapeAndControlSequences(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		CWD:           home,
		ExtraReadable: []string{
			"/tmp/evil-\x1b]52;c;aGVsbG8=\x07-\x1b[31m-\x9b31m-\u009b31m",
		},
	}
	insp := modal.NewInspectFromSessionState(st)
	draft := modal.NewDraftState(st, &insp, nil, home)
	m := modal.NewPermissionsModel(draft, capability.Builtins(), tui.Theme{NoColor: true})
	m, _ = m.Update(tea.KeyPressMsg{Code: ']', Text: "]"})

	zoneMarkerRE := regexp.MustCompile(`\x1b\[[0-9]+z`)
	out := zoneMarkerRE.ReplaceAllString(m.View(100, 24), "")
	for _, bad := range []string{"\x1b", "\x07", "\x9b", "\u009b"} {
		if strings.Contains(out, bad) {
			t.Fatalf("PermissionsModel Paths view contains %q:\n%q", bad, out)
		}
	}
}

func TestModal_PermChatAndSessionsHistoryRelaunch(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Profile:       "work",
		Harness:       "claude",
		ProjectRoot:   "/work/repo-a",
	}
	insp := modal.NewInspectFromSessionState(st)
	insp.Effective.SuggestedCaps = []sessionctl.CapabilitySummary{{Name: "go"}}

	// 1. Tab 1 `Ask` starts unfocused with detected 'go' chip selected; check/confirm stages into DraftState.
	req := modal.Request{
		Cols:         120,
		Rows:         34,
		SessionState: st,
		Deps: modal.Deps{
			Inspect: &insp,
			HomeDir: home,
		},
	}
	var cur tea.Model = modal.NewModel(req)
	if !strings.Contains(stripModalANSI(cur.View().Content), "1 Ask") {
		t.Fatalf("expected 1 Ask tab on initial open")
	}
	// Press Enter on zero-LLM detected 'go' chip -> emits permChatConfirmedMsg -> opens confirm gate.
	var cmd tea.Cmd
	cur, cmd = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd != nil {
		cur, cmd = cur.Update(cmd())
		if cmd != nil {
			cur, _ = cur.Update(cmd())
		}
	}
	m, ok := cur.(modal.Model)
	if !ok {
		t.Fatalf("expected modal.Model, got %T", cur)
	}
	if !m.Draft().HasPendingChanges() {
		t.Fatal("expected permchat confirmation to stage changes into DraftState")
	}

	// 2. Tab 2 Switch (`sessions` legacy alias) opens Switch lazily and cross-dir selection returns OutcomeRelaunchTarget.
	repoB := t.TempDir()
	req2 := modal.Request{
		Cols:           120,
		Rows:           34,
		InitialTab:     "sessions",
		InitialSection: "history",
		SessionState:   st,
		Deps: modal.Deps{
			Inspect: &insp,
			HomeDir: home,
			Sessions: modal.SessionsDeps{
				Discover: func(_ string) ([]sessionctl.Meta, error) { return nil, nil },
				LoadSessions: func(_ context.Context) conversation.ListResult {
					return conversation.ListResult{
						Sessions: []conversation.Session{
							{
								Harness:   "codex",
								SessionID: "sess-codex-77",
								Workspace: repoB,
								Title:     "Cross-dir task",
							},
						},
						ScannedProviders: 1,
					}
				},
			},
		},
	}
	var drainModalCmd func(m tea.Model, c tea.Cmd) tea.Model
	drainModalCmd = func(m tea.Model, c tea.Cmd) tea.Model {
		if c == nil {
			return m
		}
		msg := c()
		if msg == nil {
			return m
		}
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, sub := range batch {
				m = drainModalCmd(m, sub)
			}
			return m
		}
		var next tea.Cmd
		m, next = m.Update(msg)
		return drainModalCmd(m, next)
	}
	var cur2 tea.Model = modal.NewModel(req2)
	cur2 = drainModalCmd(cur2, cur2.Init())
	// Move from Row 0 (+ New conversation) to Row 1 (codex:sess-codex-77), then Enter -> confirm -> Enter -> OutcomeRelaunchTarget.
	cur2, _ = cur2.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	cur2, _ = cur2.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur2, cmd = cur2.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd != nil {
		cur2, _ = cur2.Update(cmd())
	}
	m2, ok := cur2.(modal.Model)
	if !ok {
		t.Fatalf("expected modal.Model, got %T", cur2)
	}
	res := m2.Result()
	if res.Outcome != modal.OutcomeRelaunchTarget || res.RelaunchTarget == nil {
		t.Fatalf("expected OutcomeRelaunchTarget, got %+v", res)
	}
	if res.RelaunchTarget.Harness != "claude" || res.RelaunchTarget.HandoffSource == nil || res.RelaunchTarget.HandoffSource.Harness != "codex" || res.RelaunchTarget.HandoffSource.SessionID != "sess-codex-77" || res.RelaunchTarget.TargetCWD != repoB {
		t.Fatalf("unexpected RelaunchTarget: %+v", res.RelaunchTarget)
	}
}

func TestModal_NoLeakedBubbleZoneMarkersAndAskAgentZoneClickable(t *testing.T) {
	leakedZoneRE := regexp.MustCompile(`(?:\x1b)?\[\d+z`)

	tabs := []struct {
		name     string
		tab      string
		sections []string
	}{
		{name: "ask", tab: "ask", sections: []string{""}},
		{name: "switch", tab: "sessions", sections: []string{""}},
		{name: "tools", tab: "permissions", sections: []string{"capabilities", "paths", "network", "env", "guards"}},
		{name: "runtime", tab: "runtime", sections: []string{""}},
		{name: "status", tab: "status", sections: []string{""}},
		{name: "usage", tab: "usage", sections: []string{""}},
	}

	for _, sz := range [][2]int{{40, 12}, {80, 24}, {120, 36}} {
		for _, tc := range tabs {
			for _, sec := range tc.sections {
				req := testModalRequest(t.TempDir())
				req.Cols = sz[0]
				req.Rows = sz[1]
				req.InitialTab = tc.tab
				req.InitialSection = sec
				m := modal.NewModel(req)
				raw := m.View().Content
				plain := stripModalANSI(raw)
				if match := leakedZoneRE.FindString(raw); match != "" {
					t.Errorf("%s/%s at %dx%d leaked raw bubblezone marker %q in View():\n%s", tc.name, sec, sz[0], sz[1], match, plain)
				}
				if match := leakedZoneRE.FindString(plain); match != "" {
					t.Errorf("%s/%s at %dx%d leaked plain bubblezone marker %q in View():\n%s", tc.name, sec, sz[0], sz[1], match, plain)
				}
			}
		}
	}

	// Verify [?: Ask Agent] on 3 Tools renders cleanly and its click zone switches to 1 Ask.
	req := testModalRequest(t.TempDir())
	req.Cols = 100
	req.Rows = 28
	req.InitialTab = "permissions"
	m := modal.NewModel(req)
	out := m.View().Content
	plain := stripModalANSI(out)
	if !strings.Contains(plain, "[?: Ask Agent]") {
		t.Fatalf("expected [?: Ask Agent] badge on 3 Tools tab:\n%s", plain)
	}
	if match := leakedZoneRE.FindString(plain); match != "" {
		t.Fatalf("leaked bubblezone marker %q on 3 Tools tab:\n%s", match, plain)
	}

	askZoneID := strings.TrimSuffix(m.ScopeZoneID(), "scope-sel") + "ask-agent"
	deadline := time.Now().Add(500 * time.Millisecond)
	var askZone *zone.ZoneInfo
	for time.Now().Before(deadline) {
		if z := zone.Get(askZoneID); !z.IsZero() {
			askZone = z
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if askZone == nil || askZone.IsZero() {
		t.Fatalf("expected registered bubblezone %q for [?: Ask Agent]", askZoneID)
	}

	var tm tea.Model = m
	var cmd tea.Cmd
	tm, cmd = tm.Update(tea.MouseClickMsg{
		X:      askZone.StartX + 1,
		Y:      askZone.StartY,
		Button: tea.MouseLeft,
	})
	if cmd == nil {
		t.Fatal("clicking [?: Ask Agent] did not emit openAskTabMsg cmd")
	}
	tm, _ = tm.Update(cmd())
	afterPlain := stripModalANSI(tm.View().Content)
	if !strings.Contains(afterPlain, "Conversation") {
		t.Fatalf("clicking [?: Ask Agent] did not switch to 1 Ask tab:\n%s", afterPlain)
	}
}

func TestModal_JumpDoneMsgAndSwitchReEntryRefresh(t *testing.T) {
	var discoverCalls atomic.Int32
	req := testModalRequest(t.TempDir())
	req.InitialTab = "switch"
	req.InitialSection = "history"
	req.Deps.Sessions.StateDir = t.TempDir()
	req.Deps.Sessions.Discover = func(string) ([]sessionctl.Meta, error) {
		discoverCalls.Add(1)
		return nil, nil
	}

	m := modal.NewModel(req)
	drainCmd := func(tm tea.Model, cmd tea.Cmd) tea.Model {
		if cmd == nil {
			return tm
		}
		msg := cmd()
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, c := range batch {
				if c != nil {
					tm, _ = tm.Update(c())
				}
			}
			return tm
		}
		tm, _ = tm.Update(msg)
		return tm
	}

	var tm tea.Model = m
	initCmd := m.Init()
	if batch, ok := initCmd().(tea.BatchMsg); ok {
		for _, c := range batch {
			if c == nil {
				continue
			}
			msg := c()
			var nextCmd tea.Cmd
			tm, nextCmd = tm.Update(msg)
			tm = drainCmd(tm, nextCmd)
		}
	}
	firstDiscover := discoverCalls.Load()
	if firstDiscover == 0 {
		t.Fatal("expected initial Discover call on entering 2 Switch")
	}

	// Leave 2 Switch -> 3 Tools -> re-enter 2 Switch: must refresh Discover.
	tm, _ = tm.Update(tea.KeyPressMsg{Code: '3', Text: "3"})
	var reenterCmd tea.Cmd
	tm, reenterCmd = tm.Update(tea.KeyPressMsg{Code: '2', Text: "2"})
	tm = drainCmd(tm, reenterCmd)
	if discoverCalls.Load() <= firstDiscover {
		t.Fatalf("expected Discover refresh on Switch re-entry: before=%d after=%d", firstDiscover, discoverCalls.Load())
	}

	// convsearch.JumpDoneMsg closes the modal cleanly with OutcomeClose.
	tm, quitCmd := tm.Update(convsearch.JumpDoneMsg{})
	if quitCmd == nil {
		t.Fatal("expected tea.Quit on JumpDoneMsg")
	}
	gotModel, ok := tm.(modal.Model)
	if !ok {
		t.Fatalf("unexpected model type %T", tm)
	}
	if res := gotModel.Result(); res.Outcome != modal.OutcomeClose {
		t.Fatalf("Result.Outcome = %v, want OutcomeClose", res.Outcome)
	}
}

func TestModal_RoutesUnmatchedYubiKeyMsgsAndBlocksHotkeys(t *testing.T) {
	gate := make(chan struct{})
	defer func() {
		select {
		case <-gate:
		default:
			close(gate)
		}
	}()
	var calls atomic.Int32

	req := testModalRequest(t.TempDir())
	req.InitialTab = "switch"
	req.InitialSection = "history"
	req.Deps.Sessions.StateDir = t.TempDir()
	req.Deps.Sessions.Discover = func(string) ([]sessionctl.Meta, error) { return nil, nil }
	req.Deps.Sessions.AskFunc = func(ctx context.Context, _, _ string, _ []conversation.Session, _ bool) (agentquery.AskResult, error) {
		if calls.Add(1) == 1 {
			return agentquery.AskResult{}, fmt.Errorf(`secret store "gw" locked: %w`, secrets.ErrNoTTYPrompt)
		}
		select {
		case <-gate:
		case <-ctx.Done():
			return agentquery.AskResult{}, ctx.Err()
		}
		return agentquery.AskResult{Text: "done"}, nil
	}

	m := modal.NewModel(req)
	var tm tea.Model = m
	initCmd := m.Init()
	if batch, ok := initCmd().(tea.BatchMsg); ok {
		for _, c := range batch {
			if c == nil {
				continue
			}
			msg := c()
			var nextCmd tea.Cmd
			tm, nextCmd = tm.Update(msg)
			if nextCmd != nil {
				if nb, ok := nextCmd().(tea.BatchMsg); ok {
					for _, nc := range nb {
						if nc != nil {
							tm, _ = tm.Update(nc())
						}
					}
				} else {
					tm, _ = tm.Update(nextCmd())
				}
			}
		}
	}

	// Unmatched yubikey.DoneMsg (not belonging to applyState) must route cleanly without panic.
	tm, _ = tm.Update(yubikey.DoneMsg{Session: &yubikey.Session{}, Err: errors.New("other")})

	// Activate inline YubiKey modal in Switch via '?' ask returning StoreLockedError.
	tm, _ = tm.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	tm, _ = tm.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	var askCmd tea.Cmd
	tm, askCmd = tm.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if askCmd != nil {
		if batch, ok := askCmd().(tea.BatchMsg); ok {
			for _, c := range batch {
				if c == nil {
					continue
				}
				if msg := c(); msg != nil {
					tm, _ = tm.Update(msg)
				}
			}
		}
	}

	// Ensure modal overlay is shown while the unlock goroutine waits on gate.
	plain := stripModalANSI(tm.View().Content)
	if !strings.Contains(plain, "Unlocking Secrets") {
		t.Fatalf("expected inline YubiKey modal in Switch view:\n%s", plain)
	}

	// Verify tab hotkeys and Shift+O are blocked while child YubiKey modal is active.
	tm, _ = tm.Update(tea.KeyPressMsg{Code: '3', Text: "3"})
	gotAfterTab, ok := tm.(modal.Model)
	if !ok {
		t.Fatalf("unexpected model type %T", tm)
	}
	if gotAfterTab.ActiveTabID() != "switch" {
		t.Fatalf("tab hotkey switched away while YubiKey modal active: got %s", gotAfterTab.ActiveTabID())
	}
	tm, _ = tm.Update(tea.KeyPressMsg{Code: 'O', Text: "O"})
	gotAfterO, ok := tm.(modal.Model)
	if !ok {
		t.Fatalf("unexpected model type %T", tm)
	}
	if gotAfterO.Result().Outcome == modal.OutcomeOpenDashboard {
		t.Fatal("Shift+O must be blocked while YubiKey modal active")
	}

	// Ctrl+C cancels, drains, and closes cleanly.
	close(gate)
	var quitCmd tea.Cmd
	tm, quitCmd = tm.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	gotFinal, ok := tm.(modal.Model)
	if !ok {
		t.Fatalf("unexpected model type %T", tm)
	}
	if quitCmd == nil || gotFinal.Result().Outcome != modal.OutcomeClose {
		t.Fatal("Ctrl+C must cancel+drain and close modal while YubiKey modal active")
	}
}
