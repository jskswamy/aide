package tui_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/tui"
)

func keyRune(r rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: r, Text: string(r)}
}

func keyCode(code rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: code}
}

func typeString(ps tui.PropertySheet, s string) tui.PropertySheet {
	for _, r := range s {
		ps, _ = ps.Update(keyRune(r))
	}
	return ps
}

func TestPropertySheetNavigationSkipsSubheaders(t *testing.T) {
	t.Parallel()
	ps := tui.NewPropertySheet(tui.NewTheme())
	ps.SetRows([]tui.PropertyRow{
		{ID: "h1", Kind: tui.RowSubheader, Label: "General"},
		{ID: "r1", Kind: tui.RowToggle, Label: "Network"},
		{ID: "h2", Kind: tui.RowSubheader, Label: "Paths"},
		{ID: "h3", Kind: tui.RowSubheader, Label: "Extra"},
		{ID: "r2", Kind: tui.RowText, Label: "Name", Value: "dev"},
		{ID: "r3", Kind: tui.RowAction, Label: "Apply"},
	})

	if ps.Cursor() != 1 {
		t.Fatalf("initial cursor = %d, want 1 (skipping leading subheader)", ps.Cursor())
	}
	if sel, ok := ps.SelectedRow(); !ok || sel.ID != "r1" {
		t.Fatalf("SelectedRow = (%+v, %v), want r1", sel, ok)
	}

	// j skips consecutive subheaders h2, h3 and lands on r2 (index 4).
	ps, _ = ps.Update(keyRune('j'))
	if ps.Cursor() != 4 {
		t.Fatalf("after j: cursor = %d, want 4", ps.Cursor())
	}
	// down moves to r3 (index 5).
	ps, _ = ps.Update(keyCode(tea.KeyDown))
	if ps.Cursor() != 5 {
		t.Fatalf("after down: cursor = %d, want 5", ps.Cursor())
	}
	// k moves back to r2 (index 4), then up skips subheaders back to r1 (index 1).
	ps, _ = ps.Update(keyRune('k'))
	if ps.Cursor() != 4 {
		t.Fatalf("after k: cursor = %d, want 4", ps.Cursor())
	}
	ps, _ = ps.Update(keyCode(tea.KeyUp))
	if ps.Cursor() != 1 {
		t.Fatalf("after up: cursor = %d, want 1", ps.Cursor())
	}
	// Mouse wheel down/up also skips subheaders.
	ps, _ = ps.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	if ps.Cursor() != 4 {
		t.Fatalf("after wheel down: cursor = %d, want 4", ps.Cursor())
	}
	ps, _ = ps.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})
	if ps.Cursor() != 1 {
		t.Fatalf("after wheel up: cursor = %d, want 1", ps.Cursor())
	}
	// pgdown / pgup land on focusable bounds.
	ps, _ = ps.Update(keyCode(tea.KeyPgDown))
	if ps.Cursor() != 5 {
		t.Fatalf("after pgdown: cursor = %d, want 5", ps.Cursor())
	}
	ps, _ = ps.Update(keyCode(tea.KeyPgUp))
	if ps.Cursor() != 1 {
		t.Fatalf("after pgup: cursor = %d, want 1", ps.Cursor())
	}
	// SetCursor on a subheader snaps to nearest focusable row.
	ps.SetCursor(2)
	if ps.Cursor() != 4 {
		t.Fatalf("SetCursor(2) = %d, want 4", ps.Cursor())
	}
}

func TestPropertySheetToggleAndCycle(t *testing.T) {
	t.Parallel()
	var toggleCalls []bool
	var cycleCalls []string
	toggleErr := false

	ps := tui.NewPropertySheet(tui.NewTheme())
	ps.SetRows([]tui.PropertyRow{
		{
			ID:      "net",
			Kind:    tui.RowToggle,
			Label:   "Allow Network",
			BoolVal: false,
			OnToggle: func(next bool) error {
				if toggleErr {
					return errors.New("toggle blocked")
				}
				toggleCalls = append(toggleCalls, next)
				return nil
			},
		},
		{
			ID:      "mode",
			Kind:    tui.RowCycle,
			Label:   "Mode",
			Value:   "default",
			Options: []string{"default", "inline", "disabled"},
			OnCycle: func(opt string) error {
				cycleCalls = append(cycleCalls, opt)
				return nil
			},
		},
	})

	// Space toggles false -> true.
	ps, _ = ps.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	if sel, _ := ps.SelectedRow(); !sel.BoolVal {
		t.Fatal("expected BoolVal=true after Space")
	}
	// Enter toggles true -> false.
	ps, _ = ps.Update(keyCode(tea.KeyEnter))
	if sel, _ := ps.SelectedRow(); sel.BoolVal {
		t.Fatal("expected BoolVal=false after Enter")
	}
	if len(toggleCalls) != 2 || !toggleCalls[0] || toggleCalls[1] {
		t.Fatalf("toggleCalls = %v, want [true false]", toggleCalls)
	}

	// Error retains message and leaves BoolVal unchanged.
	toggleErr = true
	ps, _ = ps.Update(keyCode(tea.KeyEnter))
	if ps.ErrMsg() != "toggle blocked" {
		t.Fatalf("ErrMsg() = %q, want %q", ps.ErrMsg(), "toggle blocked")
	}
	if sel, _ := ps.SelectedRow(); sel.BoolVal {
		t.Fatal("expected BoolVal unchanged on OnToggle error")
	}
	ps.ClearErr()
	if ps.ErrMsg() != "" {
		t.Fatalf("ErrMsg() after ClearErr = %q, want empty", ps.ErrMsg())
	}

	// Move to RowCycle and test right, left, Enter.
	ps, _ = ps.Update(keyRune('j'))
	ps, _ = ps.Update(keyCode(tea.KeyRight))
	if sel, _ := ps.SelectedRow(); sel.Value != "inline" {
		t.Fatalf("after right: Value = %q, want inline", sel.Value)
	}
	ps, _ = ps.Update(keyCode(tea.KeyLeft))
	if sel, _ := ps.SelectedRow(); sel.Value != "default" {
		t.Fatalf("after left: Value = %q, want default", sel.Value)
	}
	ps, _ = ps.Update(keyCode(tea.KeyLeft))
	if sel, _ := ps.SelectedRow(); sel.Value != "disabled" {
		t.Fatalf("after left wrap: Value = %q, want disabled", sel.Value)
	}
	ps, _ = ps.Update(keyCode(tea.KeyEnter))
	if sel, _ := ps.SelectedRow(); sel.Value != "default" {
		t.Fatalf("after Enter wrap: Value = %q, want default", sel.Value)
	}
	wantCycles := []string{"inline", "default", "disabled", "default"}
	if strings.Join(cycleCalls, ",") != strings.Join(wantCycles, ",") {
		t.Fatalf("cycleCalls = %v, want %v", cycleCalls, wantCycles)
	}
}

func TestPropertySheetInlineEditTextPathSecret(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	subDir := filepath.Join(tmpDir, "workspace")
	if err := os.Mkdir(subDir, 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	var gotText, gotPath, gotSecret string
	failText := false

	ps := tui.NewPropertySheet(tui.NewTheme())
	ps.SetPathContext(tmpDir, tmpDir)
	ps.SetRows([]tui.PropertyRow{
		{
			ID:          "name",
			Kind:        tui.RowText,
			Label:       "Name",
			Value:       "dev",
			Placeholder: "profile name",
			OnSubmit: func(val string) error {
				if failText {
					return errors.New("invalid name")
				}
				gotText = val
				return nil
			},
		},
		{
			ID:          "folder",
			Kind:        tui.RowPath,
			Label:       "Folder",
			Placeholder: "/path/to/dir",
			OnSubmit: func(val string) error {
				gotPath = val
				return nil
			},
		},
		{
			ID:          "token",
			Kind:        tui.RowSecret,
			Label:       "API Token",
			Value:       "super-secret-plaintext",
			Placeholder: "sk-...",
			OnSubmit: func(val string) error {
				gotSecret = val
				return nil
			},
		},
	})

	// RowSecret must never show plaintext in View even if Value is non-empty.
	if v := ps.View(80, 12); strings.Contains(v, "super-secret-plaintext") {
		t.Fatalf("RowSecret leaked plaintext in View: %q", v)
	}

	// RowText: Enter opens inline editor, submit invokes OnSubmit.
	ps, _ = ps.Update(keyCode(tea.KeyEnter))
	if !ps.IsEditing() {
		t.Fatal("expected IsEditing() == true for RowText")
	}
	ps = typeString(ps, "-prod")
	ps, _ = ps.Update(keyCode(tea.KeyEnter))
	if ps.IsEditing() {
		t.Fatal("expected IsEditing() == false after submit")
	}
	if gotText != "dev-prod" {
		t.Fatalf("gotText = %q, want %q", gotText, "dev-prod")
	}

	// RowText error retention on OnSubmit failure.
	failText = true
	ps, _ = ps.Update(keyCode(tea.KeyEnter))
	ps = typeString(ps, "!")
	ps, _ = ps.Update(keyCode(tea.KeyEnter))
	if ps.ErrMsg() != "invalid name" {
		t.Fatalf("ErrMsg() = %q, want %q", ps.ErrMsg(), "invalid name")
	}
	if v := ps.View(80, 12); !strings.Contains(v, "invalid name") {
		t.Fatalf("expected error message in View: %q", v)
	}

	// Esc cancel blurs and clears error.
	ps, _ = ps.Update(keyCode(tea.KeyEnter))
	if !ps.IsEditing() {
		t.Fatal("expected IsEditing() == true")
	}
	ps, _ = ps.Update(keyCode(tea.KeyEsc))
	if ps.IsEditing() {
		t.Fatal("expected IsEditing() == false after Esc")
	}
	if ps.ErrMsg() != "" {
		t.Fatalf("expected ErrMsg cleared on Esc, got %q", ps.ErrMsg())
	}

	// RowPath: Enter opens DirInput path mode, typing + Enter submits.
	ps, _ = ps.Update(keyRune('j'))
	ps, _ = ps.Update(keyCode(tea.KeyEnter))
	if !ps.IsEditing() {
		t.Fatal("expected IsEditing() == true for RowPath")
	}
	ps = typeString(ps, "work")
	if v := ps.View(80, 12); !strings.Contains(v, "workspace/") {
		t.Fatalf("expected DirInput suggestion 'workspace/' in View: %q", v)
	}
	ps, _ = ps.Update(keyCode(tea.KeyEnter))
	if ps.IsEditing() {
		t.Fatal("expected IsEditing() == false after RowPath submit")
	}
	if gotPath != "work" {
		t.Fatalf("gotPath = %q, want %q", gotPath, "work")
	}

	// RowSecret: Enter opens masked input, plaintext never appears in View.
	ps, _ = ps.Update(keyRune('j'))
	ps, _ = ps.Update(keyCode(tea.KeyEnter))
	if !ps.IsEditing() {
		t.Fatal("expected IsEditing() == true for RowSecret")
	}
	ps = typeString(ps, "sk-top-secret")
	if v := ps.View(80, 12); strings.Contains(v, "sk-top-secret") {
		t.Fatalf("RowSecret leaked typed plaintext during editing: %q", v)
	}
	ps, _ = ps.Update(keyCode(tea.KeyEnter))
	if ps.IsEditing() {
		t.Fatal("expected IsEditing() == false after RowSecret submit")
	}
	if gotSecret != "sk-top-secret" {
		t.Fatalf("gotSecret = %q, want %q", gotSecret, "sk-top-secret")
	}
	if v := ps.View(80, 12); strings.Contains(v, "sk-top-secret") {
		t.Fatalf("RowSecret leaked plaintext after submit: %q", v)
	}
}

func TestPropertySheetActionRemovableAndReadOnly(t *testing.T) {
	t.Parallel()
	type actionMsg struct{}
	actionFired := false
	removed := false
	roMutated := false

	ps := tui.NewPropertySheet(tui.NewTheme())
	ps.SetRows([]tui.PropertyRow{
		{
			ID:       "act",
			Kind:     tui.RowAction,
			Label:    "Fork to Inline",
			ReadOnly: true, // RowAction must still fire when ReadOnly is true.
			OnAction: func() tea.Cmd {
				actionFired = true
				return func() tea.Msg { return actionMsg{} }
			},
		},
		{
			ID:        "extra",
			Kind:      tui.RowPath,
			Label:     "Extra Folder",
			Value:     "/tmp/data",
			Removable: true,
			OnRemove: func() error {
				removed = true
				return nil
			},
		},
		{
			ID:        "ro-toggle",
			Kind:      tui.RowToggle,
			Label:     "Locked Guard",
			BoolVal:   true,
			ReadOnly:  true,
			Removable: true,
			OnToggle:  func(bool) error { roMutated = true; return nil },
			OnRemove:  func() error { roMutated = true; return nil },
		},
		{
			ID:       "ro-cycle",
			Kind:     tui.RowCycle,
			Label:    "Locked Mode",
			Value:    "strict",
			Options:  []string{"strict", "relaxed"},
			ReadOnly: true,
			OnCycle:  func(string) error { roMutated = true; return nil },
		},
		{
			ID:       "ro-text",
			Kind:     tui.RowText,
			Label:    "Locked Name",
			Value:    "default",
			ReadOnly: true,
			OnSubmit: func(string) error { roMutated = true; return nil },
		},
	})

	// RowAction fires even with ReadOnly: true.
	var cmd tea.Cmd
	ps, cmd = ps.Update(keyCode(tea.KeyEnter))
	if !actionFired || cmd == nil {
		t.Fatalf("RowAction failed: fired=%v cmd=%v", actionFired, cmd)
	}
	if _, ok := cmd().(actionMsg); !ok {
		t.Fatalf("unexpected cmd msg type: %T", cmd())
	}

	// Removable row invokes OnRemove on 'x'.
	ps, _ = ps.Update(keyRune('j'))
	ps, _ = ps.Update(keyRune('x'))
	if !removed {
		t.Fatal("expected OnRemove to be invoked on 'x'")
	}

	// ReadOnly toggle blocks Space, Enter, and 'x'.
	ps, _ = ps.Update(keyRune('j'))
	ps, _ = ps.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	ps, _ = ps.Update(keyCode(tea.KeyEnter))
	ps, _ = ps.Update(keyRune('x'))

	// ReadOnly cycle blocks left/right/Enter.
	ps, _ = ps.Update(keyRune('j'))
	ps, _ = ps.Update(keyCode(tea.KeyLeft))
	ps, _ = ps.Update(keyCode(tea.KeyRight))
	ps, _ = ps.Update(keyCode(tea.KeyEnter))

	// ReadOnly text blocks Enter (must not enter editing mode).
	ps, _ = ps.Update(keyRune('j'))
	ps, _ = ps.Update(keyCode(tea.KeyEnter))
	if ps.IsEditing() {
		t.Fatal("ReadOnly RowText must not open inline editor")
	}
	if roMutated {
		t.Fatal("ReadOnly rows must block all mutations")
	}
}

func TestPropertySheetViewScrollAndWidthClamping(t *testing.T) {
	t.Parallel()
	noColor := true
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})
	ps := tui.NewPropertySheet(th)

	rows := []tui.PropertyRow{
		{ID: "h1", Kind: tui.RowSubheader, Label: "Sandbox Policy"},
		{ID: "mode", Kind: tui.RowCycle, Label: "Mode", Value: "inline", Options: []string{"default", "inline"}, Badge: "active", Hint: "controls sandbox backend"},
		{ID: "net", Kind: tui.RowToggle, Label: "Allow Network", BoolVal: true},
		{ID: "dir1", Kind: tui.RowPath, Label: "Extra", Value: "/very/long/filesystem/path/to/some/workspace/directory", Removable: true},
	}
	for i := range 20 {
		rows = append(rows, tui.PropertyRow{
			ID:      "item-" + string(rune('a'+i)),
			Kind:    tui.RowToggle,
			Label:   "Guard option with a long descriptive label",
			BoolVal: i%2 == 0,
		})
	}
	ps.SetRows(rows)

	for _, tc := range []struct {
		name   string
		width  int
		height int
	}{
		{"standard-80x24", 80, 24},
		{"narrow-40x12", 40, 12},
	} {
		view := ps.View(tc.width, tc.height)
		lines := strings.Split(view, "\n")
		if len(lines) > tc.height {
			t.Errorf("%s: got %d lines, want <= %d", tc.name, len(lines), tc.height)
		}
		for i, line := range lines {
			if w := lipgloss.Width(line); w > tc.width {
				t.Errorf("%s line %d width = %d, want <= %d (%q)", tc.name, i, w, tc.width, line)
			}
		}
		if !strings.Contains(view, "> ") {
			t.Errorf("%s: missing cursor marker '>' in view", tc.name)
		}
		if !strings.Contains(view, "< inline >") {
			t.Errorf("%s: missing cycle value '< inline >' in view", tc.name)
		}
		if !strings.Contains(view, "[x]") {
			t.Errorf("%s: missing toggle '[x]' in view", tc.name)
		}
		if tc.width >= 80 && !strings.Contains(view, "[x:remove]") {
			t.Errorf("%s: missing '[x:remove]' hint in wide view", tc.name)
		}
	}

	// Scroll down past height=12 and verify cursor stays visible.
	for range 18 {
		ps, _ = ps.Update(keyRune('j'))
	}
	scrolled := ps.View(40, 12)
	if !strings.Contains(scrolled, tui.CursorGlyph) {
		t.Fatalf("scrolled 40x12 view missing cursor marker: %q", scrolled)
	}
	if lines := strings.Split(scrolled, "\n"); len(lines) > 12 {
		t.Fatalf("scrolled 40x12 view has %d lines, want <= 12", len(lines))
	}
}

func TestPropertySheetWrapAndSubheadingBar(t *testing.T) {
	t.Parallel()
	noColor := false
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})
	ps := tui.NewPropertySheet(th)
	ps.Wrap = true
	ps.UseSubheadingBar = true
	ps.SetRows([]tui.PropertyRow{
		{ID: "h1", Kind: tui.RowSubheader, Label: "Built-In Protections"},
		{ID: "p1", Kind: tui.RowPath, Label: "Settings Path", Value: "/Users/alice/source/github.com/acme/very-long-workspace-directory", Badge: "active"},
		{ID: "g1", Kind: tui.RowToggle, Label: "Dev credentials", BoolVal: true, Badge: "protected", Hint: "Block cloud/database/package credentials (~/.aws, ~/.kube)"},
	})

	view := ps.View(48, 12)
	lines := strings.Split(view, "\n")
	if len(lines) > 12 {
		t.Fatalf("wrapped view exceeded height 12: %d", len(lines))
	}
	for i, l := range lines {
		if w := lipgloss.Width(l); w > 48 {
			t.Fatalf("wrapped line %d width %d > 48: %q", i, w, l)
		}
	}
	if strings.Contains(view, "...") {
		t.Fatalf("wrapped PropertySheet truncated with '...':\n%s", view)
	}
	if !strings.Contains(view, "very-long-workspace-directory") || !strings.Contains(view, "~/.kube") {
		t.Fatalf("wrapped PropertySheet missing full wrapped path or hint:\n%s", view)
	}
}

func TestPropertySheetWrappedScrollBadgeAndNoColor(t *testing.T) {
	t.Parallel()
	noColor := true
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})
	ps := tui.NewPropertySheet(th)
	ps.Wrap = true

	var rows []tui.PropertyRow
	for i := range 10 {
		rows = append(rows, tui.PropertyRow{
			ID:       "r-" + string(rune('a'+i)),
			Kind:     tui.RowText,
			Label:    "設定項目",
			Value:    "/workspace/path/日本語テスト/directory/item-" + string(rune('a'+i)),
			OnSubmit: func(string) error { return nil },
		})
	}
	ps.SetRows(rows)

	top := ps.View(30, 8)
	if !strings.Contains(top, "↓ 1-") {
		t.Fatalf("expected FormatScrollBadge downward indicator at top:\n%s", top)
	}
	assertNoSGRColors(t, "PropertySheet wrapped top NO_COLOR", top)
	for i, l := range strings.Split(top, "\n") {
		if w := lipgloss.Width(l); w > 30 {
			t.Fatalf("top wrapped line %d width %d > 30: %q", i, w, l)
		}
	}

	for range 4 {
		ps, _ = ps.Update(keyRune('j'))
	}
	mid := ps.View(30, 8)
	if !strings.Contains(mid, "↑↓ ") && !strings.Contains(mid, "↑ ") {
		t.Fatalf("expected FormatScrollBadge mid/up indicator after scrolling:\n%s", mid)
	}
	assertNoSGRColors(t, "PropertySheet wrapped mid NO_COLOR", mid)

	for range 5 {
		ps, _ = ps.Update(keyRune('j'))
	}
	bot := ps.View(30, 8)
	if !strings.Contains(bot, "↑ ") {
		t.Fatalf("expected FormatScrollBadge upward indicator at bottom:\n%s", bot)
	}
	assertNoSGRColors(t, "PropertySheet wrapped bot NO_COLOR", bot)
}
