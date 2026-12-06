package tui_test

import (
	"errors"
	"strings"
	"testing"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/tui"
)

func TestTabBarNavigationAndNarrowWidth(t *testing.T) {
	t.Parallel()
	th := tui.NewTheme()
	items := []tui.TabItem{
		{ID: "perms", Label: "Permissions", Shortcut: "1"},
		{ID: "runtime", Label: "Runtime", Shortcut: "2", Badge: "*"},
		{ID: "usage", Label: "Usage", Shortcut: "3"},
		{ID: "sessions", Label: "Sessions", Shortcut: "4"},
	}
	tb := tui.NewTabBar(th, items)
	if tb.ActiveIndex() != 0 {
		t.Fatalf("initial active = %d, want 0", tb.ActiveIndex())
	}
	tb.Prev()
	if tb.ActiveIndex() != 3 {
		t.Fatalf("Prev wrapped = %d, want 3", tb.ActiveIndex())
	}
	tb.Next()
	if tb.ActiveIndex() != 0 {
		t.Fatalf("Next wrapped = %d, want 0", tb.ActiveIndex())
	}
	if !tb.SelectByID("runtime") {
		t.Fatal("SelectByID(runtime) returned false")
	}
	if got, ok := tb.ActiveItem(); !ok || got.ID != "runtime" {
		t.Fatalf("ActiveItem = %+v, %v", got, ok)
	}
	if tb.SelectByID("missing") {
		t.Fatal("SelectByID(missing) returned true")
	}
	tb.Select(99)
	tb.Select(-1)

	if out := tb.View(100); !strings.Contains(out, "Permissions") || !strings.Contains(out, "[*]") {
		t.Fatalf("wide TabBar view missing labels: %q", out)
	}
	if out := tb.View(36); out == "" {
		t.Fatal("narrow TabBar view returned empty")
	}
	tb.SetTheme(th)
	tb.SetItems(items[:2])
	if tb.ActiveIndex() != 1 {
		t.Fatalf("clamped active = %d, want 1", tb.ActiveIndex())
	}
	tb.SetItems(nil)
	if _, ok := tb.ActiveItem(); ok {
		t.Fatal("expected no active item on empty TabBar")
	}
	if out := tb.View(40); out != "" {
		t.Fatalf("expected empty view for empty TabBar, got %q", out)
	}
}

func TestFilterListFilteringNavigationAndToggle(t *testing.T) {
	t.Parallel()
	th := tui.NewTheme()
	fl := tui.NewFilterList(th, []tui.ListItem{
		{ID: "ssh", Title: "ssh", Description: "SSH keys", Checkable: true},
		{ID: "aide-control", Title: "aide-control", Badge: "always", Checkable: true, Locked: true, Selected: true},
		{ID: "k8s", Title: "k8s", Description: "Kubernetes", Checkable: true},
	})
	fl.SetSize(40, 2)

	// Toggle unlocked item with Space (on -> off).
	fl, toggled, _ := fl.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	if toggled == nil || toggled.ID != "ssh" || !toggled.Selected {
		t.Fatalf("expected ssh toggled on via Space, got %+v", toggled)
	}
	fl, toggled, _ = fl.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	if toggled == nil || toggled.ID != "ssh" || toggled.Selected {
		t.Fatalf("expected ssh toggled off via Space, got %+v", toggled)
	}

	// Move down to locked item and try toggling (must stay selected).
	fl, _, _ = fl.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	fl, toggled, _ = fl.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	if toggled == nil || !toggled.Selected {
		t.Fatalf("expected locked item to remain selected, got %+v", toggled)
	}

	// Move down to k8s and toggle it with Enter.
	fl, _, _ = fl.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	fl, toggled, _ = fl.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if toggled == nil || toggled.ID != "k8s" || !toggled.Selected {
		t.Fatalf("expected k8s toggled on, got %+v", toggled)
	}

	// Filter with '/' for 'ssh'.
	fl, _, _ = fl.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	if !fl.IsFiltering() {
		t.Fatal("expected IsFiltering() == true after '/'")
	}
	for _, r := range "ssh" {
		fl, _, _ = fl.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	if fl.FilterValue() != "ssh" || len(fl.FilteredItems()) != 1 {
		t.Fatalf("filtered=%v filter=%q", fl.FilteredItems(), fl.FilterValue())
	}
	// Confirm filter with Enter, then ClearFilter restores all items.
	fl, _, _ = fl.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if fl.IsFiltering() {
		t.Fatal("expected filtering=false after Enter")
	}
	if out := fl.View(); !strings.Contains(out, "ssh") {
		t.Fatalf("expected ssh in view: %q", out)
	}
	fl.ClearFilter()
	if len(fl.FilteredItems()) != 3 {
		t.Fatalf("expected 3 items after ClearFilter, got %d", len(fl.FilteredItems()))
	}

	// Paste while filtering re-filters and clamps cursor.
	fl.SetCursor(2)
	fl, _, _ = fl.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	fl, _, _ = fl.Update(tea.PasteMsg{Content: "k8s"})
	if fl.FilterValue() != "k8s" || len(fl.FilteredItems()) != 1 || fl.Cursor() != 0 {
		t.Fatalf("after paste filter=%q len=%d cursor=%d, want k8s/1/0", fl.FilterValue(), len(fl.FilteredItems()), fl.Cursor())
	}
	fl.ClearFilter()

	fl.SetSize(30, 1)
	fl.SetCursor(2)
	if sel, ok := fl.SelectedItem(); !ok || sel.ID != "k8s" {
		t.Fatalf("SelectedItem = %+v, %v", sel, ok)
	}
	fl.SetItems(nil)
	if !strings.Contains(fl.View(), "(none)") {
		t.Fatalf("expected empty placeholder, got %q", fl.View())
	}
}

func TestFilterListAndKeyValueExitOnCtrlCArrowsAndMouse(t *testing.T) {
	t.Parallel()
	th := tui.NewTheme()
	fl := tui.NewFilterList(th, []tui.ListItem{
		{ID: "a", Title: "alpha"},
		{ID: "b", Title: "beta"},
		{ID: "c", Title: "gamma"},
	})
	fl.SetSize(80, 5)

	// Enter filtering mode: hint visible in View().
	fl, _, _ = fl.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	if !fl.IsFiltering() {
		t.Fatal("expected filtering=true")
	}
	if v := fl.View(); !strings.Contains(v, "(Enter/↓:done  Esc:cancel)") {
		t.Fatalf("filter view missing exit hint: %q", v)
	}

	// Down arrow exits filtering and moves cursor.
	fl, _, _ = fl.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if fl.IsFiltering() || fl.Cursor() != 1 {
		t.Fatalf("after Down: filtering=%v cursor=%d, want false/1", fl.IsFiltering(), fl.Cursor())
	}

	// Up arrow while filtering exits filtering and moves cursor up.
	fl, _, _ = fl.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	fl, _, _ = fl.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	if fl.IsFiltering() || fl.Cursor() != 0 {
		t.Fatalf("after Up: filtering=%v cursor=%d, want false/0", fl.IsFiltering(), fl.Cursor())
	}

	// Ctrl+C while filtering clears filter and exits filtering.
	fl, _, _ = fl.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	fl, _, _ = fl.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	fl, _, _ = fl.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if fl.IsFiltering() || fl.FilterValue() != "" || len(fl.FilteredItems()) != 3 {
		t.Fatalf("after Ctrl+C: filtering=%v val=%q len=%d", fl.IsFiltering(), fl.FilterValue(), len(fl.FilteredItems()))
	}

	// Mouse wheel while filtering exits filtering and moves cursor.
	fl, _, _ = fl.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	fl, _, _ = fl.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	if fl.IsFiltering() || fl.Cursor() != 1 {
		t.Fatalf("after wheel while filtering: filtering=%v cursor=%d, want false/1", fl.IsFiltering(), fl.Cursor())
	}

	// KeyValueInput cancels on Ctrl+C.
	kv := tui.NewKeyValueInput(th)
	kv.FocusSingle("Val: ", "x")
	kv, sub, _ := kv.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if !sub.Cancelled || kv.Focused() {
		t.Fatalf("KeyValueInput Ctrl+C: sub=%+v focused=%v, want Cancelled=true focused=false", sub, kv.Focused())
	}
}

func TestSelectorCycling(t *testing.T) {
	t.Parallel()
	th := tui.NewTheme()
	sel := tui.NewSelector(th, "Scope", []tui.SelectorOption{
		{Value: "session", Label: "Session", Hint: "this run"},
		{Value: "project", Label: ".aide.yaml", Hint: "repo"},
		{Value: "profile", Label: "Profile", Hint: "global"},
	})
	if sel.Selected().Value != "session" {
		t.Fatalf("initial = %q", sel.Selected().Value)
	}
	sel, changed := sel.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	if !changed || sel.Selected().Value != "project" {
		t.Fatalf("after Right = %q (changed=%v)", sel.Selected().Value, changed)
	}
	sel, changed = sel.Update(tea.KeyPressMsg{Code: 'h', Text: "h"})
	if !changed || sel.Selected().Value != "session" {
		t.Fatalf("after h = %q (changed=%v)", sel.Selected().Value, changed)
	}
	if out := sel.View(60); !strings.Contains(out, "Scope:") || !strings.Contains(out, "Session") {
		t.Fatalf("unexpected selector view: %q", out)
	}

	boolSel := tui.NewSelector(th, "Auto-approve", []tui.SelectorOption{
		{Value: "false", Label: "Off"},
		{Value: "true", Label: "On"},
	})
	boolSel.SelectValue("true")
	if out := boolSel.View(40); !strings.Contains(out, "[x]") {
		t.Fatalf("expected [x] in boolean selector view: %q", out)
	}
}

func TestKeyValueInputSingleAndPairValidation(t *testing.T) {
	t.Parallel()
	th := tui.NewTheme()
	kv := tui.NewKeyValueInput(th)
	kv.SetWidth(40)
	kv.Validate = func(_, val string) error {
		if val == "bad" {
			return errors.New("invalid value")
		}
		return nil
	}

	kv.FocusSingle("Path: ", "/tmp/dir")
	if !kv.IsCapturing() {
		t.Fatal("expected IsCapturing() == true")
	}
	for _, r := range "bad" {
		kv, _, _ = kv.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	kv, sub, _ := kv.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if sub.Submitted || kv.Error() != "invalid value" || !kv.Focused() {
		t.Fatalf("expected validation error keeping focus, sub=%+v err=%q", sub, kv.Error())
	}
	if out := kv.View(40); !strings.Contains(out, "invalid value") {
		t.Fatalf("expected inline error in View: %q", out)
	}

	kv, sub, _ = kv.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if !sub.Cancelled || kv.Focused() {
		t.Fatalf("expected cancel on Esc, sub=%+v focused=%v", sub, kv.Focused())
	}

	kv.Validate = nil
	kv.FocusPair("Key: ", "FOO", "Val: ", "bar")
	for _, r := range "MY_VAR" {
		kv, _, _ = kv.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	kv, _, _ = kv.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	for _, r := range "123" {
		kv, _, _ = kv.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	kv, sub, _ = kv.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !sub.Submitted || sub.Key != "MY_VAR" || sub.Value != "123" {
		t.Fatalf("expected pair submit MY_VAR=123, got %+v", sub)
	}
}

func TestDiffViewAndBannerSafeAt40x12(t *testing.T) {
	t.Parallel()
	noColor := true
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	dv := tui.NewDiffView(th, []tui.DiffLine{
		{Kind: tui.DiffAdded, Section: "caps", Label: "k8s"},
		{Kind: tui.DiffRemoved, Section: "caps", Label: "aws"},
		{Kind: tui.DiffModified, Section: "network", Label: "none", Detail: "was outbound"},
		{Kind: tui.DiffWarning, Section: "harness", Label: "codex", Detail: "starts fresh conversation"},
		{Kind: tui.DiffUnchanged, Label: "baseline"},
	})
	dv.SetSize(40, 4)
	out := dv.View()
	assertNoSGRColors(t, "DiffView NO_COLOR", out)
	if !strings.Contains(out, "+ caps: k8s") {
		t.Fatalf("DiffView missing added line: %q", out)
	}

	dv.SetLines(nil)
	if !strings.Contains(dv.View(), "no pending changes") {
		t.Fatalf("empty DiffView unexpected: %q", dv.View())
	}

	b := tui.Banner{
		Level:   tui.BannerAction,
		Prefix:  "!",
		Message: "EPERM on /Users/example/very/long/path/to/acme-proto/schema.json",
		Hint:    "Tab to quick-stage",
	}
	rendered := b.Render(th, 40)
	assertNoSGRColors(t, "Banner NO_COLOR", rendered)
	if !strings.Contains(rendered, "Tab to quick-stage") {
		t.Fatalf("Banner missing hint: %q", rendered)
	}
	if empty := (tui.Banner{}).Render(th, 40); empty != "" {
		t.Fatalf("expected empty banner render, got %q", empty)
	}
}

func assertBalancedANSI(t *testing.T, label, s string) {
	t.Helper()
	for lineIdx, line := range strings.Split(s, "\n") {
		inSGR := false
		for i := 0; i < len(line); {
			if line[i] != '\x1b' {
				i++
				continue
			}
			if i+1 >= len(line) || line[i+1] != '[' {
				t.Fatalf("%s line %d: dangling/invalid ESC at byte %d in %q", label, lineIdx, i, line)
			}
			j := i + 2
			for j < len(line) && line[j] >= 0x20 && line[j] <= 0x3F {
				j++
			}
			if j >= len(line) || line[j] < 0x40 || line[j] > 0x7E {
				t.Fatalf("%s line %d: unterminated CSI escape at byte %d in %q", label, lineIdx, i, line)
			}
			if line[j] == 'm' {
				params := line[i+2 : j]
				inSGR = params != "" && params != "0"
			}
			i = j + 1
		}
		if inSGR {
			t.Fatalf("%s line %d: unclosed SGR sequence (missing \\x1b[0m) in %q", label, lineIdx, line)
		}
	}
}

func TestTruncateAndKeyValueInputColorModeANSI(t *testing.T) {
	t.Parallel()
	noColor := false
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	styled := th.Header.Render("This is a very long colored header string that exceeds width")
	if !strings.Contains(styled, "\x1b[") {
		t.Fatalf("expected ANSI sequences in color render, got %q", styled)
	}
	for _, w := range []int{3, 10, 20, 40} {
		tr := tui.Truncate(styled, w)
		assertBalancedANSI(t, "Truncate", tr)
		if gotW := lipgloss.Width(tr); gotW > w {
			t.Fatalf("Truncate(..., %d) visual width = %d > %d: %q", w, gotW, w, tr)
		}
	}

	kv := tui.NewKeyValueInput(th)
	kv.SetWidth(30)
	kv.FocusPair("Env var: ", "FOO", "Value: ", "bar")
	for _, r := range "VERY_LONG_ENVIRONMENT_VARIABLE_NAME_FOR_COLOR_TEST" {
		kv, _, _ = kv.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	kv, _, _ = kv.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	for _, r := range "very_long_value_string_that_must_truncate_cleanly" {
		kv, _, _ = kv.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	for _, w := range []int{20, 30, 40} {
		out := kv.View(w)
		assertBalancedANSI(t, "KeyValueInput.View", out)
	}
}

func TestTruncateClosesOpenZoneMarkersInLIFOOrder(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   string
		maxW int
		want string
	}{
		{
			name: "single open zone",
			in:   "\x1b[1zhello world\x1b[1z",
			maxW: 8,
			want: "\x1b[1zhello...\x1b[1z",
		},
		{
			name: "nested open zones close in LIFO order",
			in:   "\x1b[1zouter \x1b[2zinner text\x1b[2z tail\x1b[1z",
			maxW: 11,
			want: "\x1b[1zouter \x1b[2zin...\x1b[2z\x1b[1z",
		},
		{
			name: "closed zone then open zone closes only open zone",
			in:   "\x1b[1zok\x1b[1z \x1b[2zvery long text\x1b[2z",
			maxW: 8,
			want: "\x1b[1zok\x1b[1z \x1b[2zve...\x1b[2z",
		},
		{
			name: "open SGR and open zone close SGR then zone",
			in:   "\x1b[32m\x1b[7zhello world\x1b[7z\x1b[0m",
			maxW: 8,
			want: "\x1b[32m\x1b[7zhello...\x1b[0m\x1b[7z",
		},
		{
			name: "maxWidth <= 3 without ellipsis still closes open zone",
			in:   "\x1b[5zabcdef\x1b[5z",
			maxW: 3,
			want: "\x1b[5zabc\x1b[5z",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tui.Truncate(tc.in, tc.maxW); got != tc.want {
				t.Fatalf("Truncate(%q, %d) = %q, want %q", tc.in, tc.maxW, got, tc.want)
			}
		})
	}
}

func TestTabBar80ColPreservesLabels(t *testing.T) {
	t.Parallel()
	noColor := false
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})
	tabs := []tui.TabItem{
		{ID: "home", Label: "Home", Shortcut: "0"},
		{ID: "onboarding", Label: "Onboarding", Shortcut: "1"},
		{ID: "profiles", Label: "Profiles", Shortcut: "2"},
		{ID: "caps", Label: "Capabilities", Shortcut: "3"},
		{ID: "provision", Label: "Provision & Doctor", Shortcut: "4"},
		{ID: "settings", Label: "Settings", Shortcut: "5"},
	}
	tb := tui.NewTabBar(th, tabs)

	for _, w := range []int{80, 74, 68} {
		out := tb.View(w)
		if lipgloss.Width(out) > w {
			t.Fatalf("TabBar.View(%d) width = %d > %d: %q", w, lipgloss.Width(out), w, out)
		}
		for _, want := range []string{"0:Home", "1:Onboarding", "2:Profiles", "3:Capabilities", "4:Provision", "5:Settings"} {
			if !strings.Contains(out, want) {
				t.Fatalf("TabBar.View(%d) collapsed label %q: %q", w, want, out)
			}
		}
	}

	out62 := tb.View(62)
	if lipgloss.Width(out62) > 62 {
		t.Fatalf("TabBar.View(62) width = %d > 62", lipgloss.Width(out62))
	}
	if !strings.Contains(out62, "1:Onboa...") {
		t.Fatalf("TabBar.View(62) unexpected compact rendering: %q", out62)
	}

	modalTB := tui.NewTabBar(th, []tui.TabItem{
		{ID: "perms", Label: "Permissions", Shortcut: "1"},
		{ID: "runtime", Label: "Runtime", Shortcut: "2"},
		{ID: "usage", Label: "Usage", Shortcut: "3"},
		{ID: "sessions", Label: "Sessions", Shortcut: "4"},
	})
	out44 := modalTB.View(44)
	if lipgloss.Width(out44) > 44 || !strings.Contains(out44, "1:Permissions") {
		t.Fatalf("modal TabBar.View(44) unexpected rendering (w=%d): %q", lipgloss.Width(out44), out44)
	}
	out40 := modalTB.View(40)
	if lipgloss.Width(out40) > 40 || !strings.Contains(out40, "1:Permi...") {
		t.Fatalf("modal TabBar.View(40) unexpected compact rendering (w=%d): %q", lipgloss.Width(out40), out40)
	}
}

func TestDesignSystemHelpersAndMultiSegmentWidgets(t *testing.T) {
	t.Parallel()
	noColor := false
	thColor := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	noColorTrue := true
	thNoColor := tui.NewTheme(tui.ThemeOptions{NoColor: &noColorTrue})

	// RenderDivider
	div := tui.RenderDivider(thColor, 20)
	if lipgloss.Width(div) != 20 {
		t.Fatalf("RenderDivider width = %d, want 20", lipgloss.Width(div))
	}
	assertNoSGRColors(t, "RenderDivider NO_COLOR", tui.RenderDivider(thNoColor, 20))

	// RenderKeyHints
	hints := tui.RenderKeyHints(thColor, "Enter:select  Tab:next  Esc:close", 40)
	assertBalancedANSI(t, "RenderKeyHints", hints)
	if lipgloss.Width(hints) > 40 {
		t.Fatalf("RenderKeyHints width = %d > 40", lipgloss.Width(hints))
	}
	hintsNC := tui.RenderKeyHints(thNoColor, "Enter:select  Tab:next  Esc:close", 40)
	assertNoSGRColors(t, "RenderKeyHints NO_COLOR", hintsNC)
	if !strings.Contains(hintsNC, "Enter:select  Tab:next") {
		t.Fatalf("RenderKeyHints NO_COLOR missing hints: %q", hintsNC)
	}

	// RenderTitledBox
	for _, focused := range []bool{true, false} {
		box := tui.RenderTitledBox(thColor, "Capabilities", "line1\nline2\nline3\nline4", 30, 3, focused)
		lines := strings.Split(box, "\n")
		if len(lines) != 5 {
			t.Fatalf("RenderTitledBox height = %d, want 5", len(lines))
		}
		for i, l := range lines {
			assertBalancedANSI(t, "RenderTitledBox", l)
			if lipgloss.Width(l) != 30 {
				t.Fatalf("RenderTitledBox line %d width = %d, want 30 (%q)", i, lipgloss.Width(l), l)
			}
		}
	}
	assertNoSGRColors(t, "RenderTitledBox NO_COLOR", tui.RenderTitledBox(thNoColor, "Caps", "a", 20, 2, true))

	// RenderCalloutBox
	cb := tui.RenderCalloutBox(thColor, "Warning", []string{"first line", "second line"}, 54, thColor.StatusWarn)
	cbLines := strings.Split(cb, "\n")
	if len(cbLines) != 4 {
		t.Fatalf("RenderCalloutBox height = %d, want 4", len(cbLines))
	}
	for i, l := range cbLines {
		assertBalancedANSI(t, "RenderCalloutBox", l)
		if lipgloss.Width(l) != 54 {
			t.Fatalf("RenderCalloutBox line %d width = %d, want 54", i, lipgloss.Width(l))
		}
	}
	assertNoSGRColors(t, "RenderCalloutBox NO_COLOR", tui.RenderCalloutBox(thNoColor, "Warn", []string{"msg"}, 54, thNoColor.StatusWarn))

	// Multi-segment FilterList & Selector in color mode
	fl := tui.NewFilterList(thColor, []tui.ListItem{
		{ID: "ssh", Title: "ssh", Badge: "active", Description: "SSH keys", Checkable: true, Selected: true},
		{ID: "k8s", Title: "k8s", Badge: "staged", Description: "Kubernetes", Checkable: true},
		{ID: "aide-control", Title: "aide-control", Badge: "always, locked", Checkable: true, Locked: true, Selected: true},
	})
	fl.SetSize(70, 4)
	flView := fl.View()
	for i, l := range strings.Split(flView, "\n") {
		assertBalancedANSI(t, "FilterList.View color", l)
		if lipgloss.Width(l) > 70 {
			t.Fatalf("FilterList line %d width = %d > 70", i, lipgloss.Width(l))
		}
	}
	if !strings.Contains(flView, "\x1b[") {
		t.Fatalf("expected ANSI styling in color FilterList.View: %q", flView)
	}

	sel := tui.NewSelector(thColor, "Scope", []tui.SelectorOption{{Value: "session", Label: "Session", Hint: "this run"}})
	assertBalancedANSI(t, "Selector enum color", sel.View(60))
	boolSel := tui.NewSelector(thColor, "Auto", []tui.SelectorOption{{Value: "false", Label: "Off"}, {Value: "true", Label: "On"}})
	boolSel.SelectValue("true")
	assertBalancedANSI(t, "Selector bool color", boolSel.View(50))
}

func TestFilterListNonSelectableHeadersAndBadgeAlignment(t *testing.T) {
	t.Parallel()
	items := []tui.ListItem{
		{ID: "hdr-root", Title: "~", NonSelectable: true},
		{ID: "hdr-cfg", Prefix: "├─ ", Title: ".config", NonSelectable: true},
		{ID: "a", Prefix: "│  ├─ ", Title: "agenix", Badge: "RO"},
		{ID: "b", Prefix: "│  └─ ", Title: "ghostty", Badge: "RW staged"},
		{ID: "hdr-ssh", Prefix: "└─ ", Title: ".ssh", NonSelectable: true},
		{ID: "c", Prefix: "   └─ ", Title: "id_ed25519", Badge: "LOCKED never_allow", Locked: true},
	}

	noColorFalse := false
	thColor := tui.NewTheme(tui.ThemeOptions{NoColor: &noColorFalse})
	noColorTrue := true
	thNoColor := tui.NewTheme(tui.ThemeOptions{NoColor: &noColorTrue})

	for _, tc := range []struct {
		name  string
		theme tui.Theme
	}{
		{"color", thColor},
		{"nocolor", thNoColor},
	} {
		fl := tui.NewFilterList(tc.theme, items)
		fl.AlignBadgesAcrossAll = true
		fl.SetSize(64, 6)

		// Initial cursor skips headers 0 and 1 and lands on item "a" (index 2).
		sel, ok := fl.SelectedItem()
		if !ok || sel.ID != "a" || fl.Cursor() != 2 {
			t.Fatalf("%s: initial selection = (%+v, %v, cursor=%d), want a at 2", tc.name, sel, ok, fl.Cursor())
		}

		// Moving down skips header "hdr-ssh" (4) to land on "c" (5).
		fl, _, _ = fl.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		if sel, _ := fl.SelectedItem(); sel.ID != "b" {
			t.Fatalf("%s: after 1st Down = %q, want b", tc.name, sel.ID)
		}
		fl, _, _ = fl.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		if sel, _ := fl.SelectedItem(); sel.ID != "c" || fl.Cursor() != 5 {
			t.Fatalf("%s: after 2nd Down = %q (cursor=%d), want c (5)", tc.name, sel.ID, fl.Cursor())
		}

		// Moving up skips header "hdr-ssh" back to "b".
		fl, _, _ = fl.Update(tea.KeyPressMsg{Code: tea.KeyUp})
		if sel, _ := fl.SelectedItem(); sel.ID != "b" {
			t.Fatalf("%s: after Up = %q, want b", tc.name, sel.ID)
		}

		// SelectByID rejects header IDs and jumps to valid selectable IDs.
		if fl.SelectByID("hdr-root") {
			t.Fatalf("%s: SelectByID should refuse NonSelectable header", tc.name)
		}
		if !fl.SelectByID("c") || fl.Cursor() != 5 {
			t.Fatalf("%s: SelectByID(c) failed, cursor=%d", tc.name, fl.Cursor())
		}

		// g jumps back to first selectable ("a") and keeps root header "~" visible at top.
		fl, _, _ = fl.Update(tea.KeyPressMsg{Code: 'g', Text: "g"})
		if sel, _ := fl.SelectedItem(); sel.ID != "a" {
			t.Fatalf("%s: after g = %q, want a", tc.name, sel.ID)
		}

		view := fl.View()
		if tc.name == "color" {
			assertBalancedANSI(t, "FilterList tree color", view)
		}
		lines := strings.Split(view, "\n")
		if len(lines) != 6 || !strings.Contains(lines[0], "~") {
			t.Fatalf("%s: expected root header ~ visible on row 0, got:\n%s", tc.name, view)
		}

		// Verify every badged row aligns '[' at the exact same visual column.
		badgeCol := -1
		for idx, line := range lines {
			if lipgloss.Width(line) > 64 {
				t.Fatalf("%s: line %d exceeded width 64: %d (%q)", tc.name, idx, lipgloss.Width(line), line)
			}
			plain := stripANSI(line)
			if pos := strings.Index(plain, "["); pos >= 0 {
				col := lipgloss.Width(plain[:pos])
				if badgeCol == -1 {
					badgeCol = col
				} else if col != badgeCol {
					t.Fatalf("%s: misaligned badge on line %d (col %d != %d):\n%s", tc.name, idx, col, badgeCol, view)
				}
			}
		}
		if badgeCol < 0 {
			t.Fatalf("%s: no badges found in view:\n%s", tc.name, view)
		}

		// Verify scrolling with smaller viewport keeps the exact same badge column.
		fl.SetSize(64, 3)
		fl.SelectByID("c")
		scrolledView := fl.View()
		for _, line := range strings.Split(scrolledView, "\n") {
			plain := stripANSI(line)
			if pos := strings.Index(plain, "["); pos >= 0 {
				if col := lipgloss.Width(plain[:pos]); col != badgeCol {
					t.Fatalf("%s: badge column drifted on scroll (%d != %d):\n%s", tc.name, col, badgeCol, scrolledView)
				}
			}
		}
	}
}

func stripANSI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '\x1b' && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && (s[j] < 0x40 || s[j] > 0x7E) {
				j++
			}
			if j < len(s) {
				i = j + 1
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func TestWrapTextNarrowWidths(t *testing.T) {
	t.Parallel()
	input := "network: none (was outbound) /Users/example/very/long/path"
	for _, w := range []int{80, 40, 18, 4, 1} {
		lines := tui.WrapText(input, w)
		if len(lines) == 0 {
			t.Fatalf("WrapText(..., %d) returned empty slice", w)
		}
		for i, line := range lines {
			if got := lipgloss.Width(line); got > w {
				t.Fatalf("WrapText(..., %d) line %d width = %d > %d: %q", w, i, got, w, line)
			}
		}
		joined := strings.Join(lines, "")
		for _, tok := range []string{"network:", "none", "(was", "outbound)", "/Users/example/very/long/path"} {
			if !strings.Contains(joined, tok) {
				t.Fatalf("WrapText(..., %d) lost token %q in %q", w, tok, joined)
			}
		}
	}
	if lines := tui.WrapText("abc", 0); len(lines) != 3 {
		t.Fatalf("WrapText(\"abc\", 0) = %q, want 3 single-char lines", lines)
	}
}

func TestDiffViewWrapAtNarrowViewports(t *testing.T) {
	t.Parallel()
	noColor := false
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	diffLines := []tui.DiffLine{
		{Kind: tui.DiffAdded, Section: "caps", Label: "k8s"},
		{Kind: tui.DiffModified, Section: "network", Label: "none", Detail: "was outbound"},
		{Kind: tui.DiffWarning, Section: "harness", Label: "codex", Detail: "starts fresh conversation"},
	}

	for _, tc := range []struct {
		width  int
		height int
	}{
		{80, 24},
		{40, 12},
		{18, 8},
	} {
		dv := tui.NewDiffView(th, diffLines)
		dv.Wrap = true
		dv.SetSize(tc.width, tc.height)
		out := dv.View()
		lines := strings.Split(out, "\n")
		if len(lines) > tc.height {
			t.Fatalf("DiffView %dx%d rendered %d lines > %d", tc.width, tc.height, len(lines), tc.height)
		}
		for i, line := range lines {
			if got := lipgloss.Width(line); got > tc.width {
				t.Fatalf("DiffView %dx%d line %d width = %d > %d: %q", tc.width, tc.height, i, got, tc.width, line)
			}
		}

		// Verify all content is preserved when given enough height to display all wrapped lines.
		dvFull := tui.NewDiffView(th, diffLines)
		dvFull.Wrap = true
		dvFull.SetSize(tc.width, 40)
		fullOut := stripANSI(dvFull.View())
		for i, line := range strings.Split(fullOut, "\n") {
			if got := lipgloss.Width(line); got > tc.width {
				t.Fatalf("DiffView full %d line %d width = %d > %d: %q", tc.width, i, got, tc.width, line)
			}
		}
		collapsed := strings.Join(strings.Fields(fullOut), " ")
		for _, want := range []string{"+ caps: k8s", "~ network: none (was outbound)", "! harness: codex (starts fresh conversation)"} {
			if !strings.Contains(collapsed, want) {
				t.Fatalf("DiffView Wrap=true width=%d missing %q in %q", tc.width, want, collapsed)
			}
		}
	}

	// Empty DiffView with Wrap=true at narrow width 18 must also stay within 18 cols.
	dvEmpty := tui.NewDiffView(th, nil)
	dvEmpty.Wrap = true
	dvEmpty.SetSize(18, 8)
	for i, line := range strings.Split(dvEmpty.View(), "\n") {
		if got := lipgloss.Width(line); got > 18 {
			t.Fatalf("empty DiffView width=18 line %d width = %d > 18: %q", i, got, line)
		}
	}

	// Default Wrap=false preserves single-line truncation behavior.
	dvDefault := tui.NewDiffView(th, []tui.DiffLine{
		{Kind: tui.DiffWarning, Section: "harness", Label: "codex", Detail: "starts fresh conversation"},
	})
	dvDefault.SetSize(24, 4)
	if !strings.Contains(stripANSI(dvDefault.View()), "...") {
		t.Fatalf("default Wrap=false DiffView should truncate long lines: %q", dvDefault.View())
	}
}

func TestKeyValueInputFocusSecret(t *testing.T) {
	t.Parallel()
	th := tui.NewTheme()
	kv := tui.NewKeyValueInput(th)
	kv.SetWidth(40)

	typeText := func(s string) {
		for _, r := range s {
			kv, _, _ = kv.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		}
	}

	// 1. FocusSecret masks rendered text and submit returns value + resets EchoMode + wipes value.
	kv.FocusSecret("API Key: ", "sk-...")
	if kv.EchoMode() != textinput.EchoPassword {
		t.Fatalf("EchoMode after FocusSecret = %v, want EchoPassword", kv.EchoMode())
	}
	typeText("sk-secret-token")
	view := stripANSI(kv.View(40))
	if strings.Contains(view, "sk-secret-token") {
		t.Fatalf("FocusSecret view leaked raw secret: %q", view)
	}
	if !strings.Contains(view, "•") {
		t.Fatalf("FocusSecret view missing mask character '•': %q", view)
	}

	var sub tui.KeyValueSubmit
	kv, sub, _ = kv.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !sub.Submitted || sub.Value != "sk-secret-token" {
		t.Fatalf("FocusSecret submit = %+v, want Submitted=true Value=sk-secret-token", sub)
	}
	if kv.Focused() || kv.EchoMode() != textinput.EchoNormal || kv.Value() != "" {
		t.Fatalf("after submit: focused=%v echo=%v val=%q, want false/EchoNormal/empty", kv.Focused(), kv.EchoMode(), kv.Value())
	}

	// 2. Cancel (Esc) resets EchoMode and wipes buffered value.
	kv.FocusSecret("API Key: ", "sk-...")
	typeText("do-not-keep")
	kv, sub, _ = kv.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if !sub.Cancelled {
		t.Fatalf("expected Cancelled=true on Esc, got %+v", sub)
	}
	if kv.Focused() || kv.EchoMode() != textinput.EchoNormal || kv.Value() != "" {
		t.Fatalf("after cancel: focused=%v echo=%v val=%q, want false/EchoNormal/empty", kv.Focused(), kv.EchoMode(), kv.Value())
	}

	// 3. Blur resets EchoMode and wipes buffered value.
	kv.FocusSecret("API Key: ", "sk-...")
	typeText("blurred-secret")
	kv.Blur()
	if kv.Focused() || kv.EchoMode() != textinput.EchoNormal || kv.Value() != "" {
		t.Fatalf("after Blur: focused=%v echo=%v val=%q, want false/EchoNormal/empty", kv.Focused(), kv.EchoMode(), kv.Value())
	}

	// 4. FocusSingle after FocusSecret resets EchoMode and renders unmasked.
	kv.FocusSecret("API Key: ", "sk-...")
	typeText("leaked")
	kv.FocusSingle("Plain: ", "abc")
	if kv.EchoMode() != textinput.EchoNormal || kv.Value() != "" {
		t.Fatalf("after FocusSingle: echo=%v val=%q, want EchoNormal/empty", kv.EchoMode(), kv.Value())
	}
	typeText("visible-val")
	if v := stripANSI(kv.View(40)); !strings.Contains(v, "visible-val") {
		t.Fatalf("FocusSingle view should render unmasked text, got: %q", v)
	}

	// 5. FocusPair after FocusSecret resets EchoMode and renders value unmasked.
	kv.FocusSecret("API Key: ", "sk-...")
	typeText("leaked")
	kv.FocusPair("Key: ", "K", "Val: ", "V")
	if kv.EchoMode() != textinput.EchoNormal || kv.Value() != "" {
		t.Fatalf("after FocusPair: echo=%v val=%q, want EchoNormal/empty", kv.EchoMode(), kv.Value())
	}
	kv, _, _ = kv.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	typeText("plain-pair-val")
	if v := stripANSI(kv.View(40)); !strings.Contains(v, "plain-pair-val") {
		t.Fatalf("FocusPair view should render unmasked value, got: %q", v)
	}
}
