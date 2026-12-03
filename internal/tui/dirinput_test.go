package tui_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/tui"
)

func setupDirTree(t *testing.T) (homeDir, cwd string) {
	t.Helper()
	homeDir = t.TempDir()
	for _, rel := range []string{
		"work/repo/sub-a",
		"work/repo/sub-b",
		"work/review",
		"work/.hidden",
		"docs",
	} {
		if err := os.MkdirAll(filepath.Join(homeDir, rel), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(homeDir, "work", "readme.txt"), []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	cwd = filepath.Join(homeDir, "work")
	return homeDir, cwd
}

func typeRunes(kv tui.KeyValueInput, s string) tui.KeyValueInput {
	for _, r := range s {
		kv, _, _ = kv.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	return kv
}

func TestSuggestDirectories_HomeRelativeAbsoluteAndHidden(t *testing.T) {
	t.Parallel()
	homeDir, cwd := setupDirTree(t)

	// Home tilde prefix matching multiple dirs, ignoring files and hidden dirs.
	sugs, exists := tui.SuggestDirectories("~/work/re", homeDir, cwd, 6)
	if exists {
		t.Fatal("expected ~/work/re not to exist as dir")
	}
	want := []string{"~/work/repo/", "~/work/review/"}
	if !slices.Equal(sugs, want) {
		t.Fatalf("SuggestDirectories(~/work/re) = %v, want %v", sugs, want)
	}

	// Trailing slash on existing dir lists subdirectories.
	sugs, exists = tui.SuggestDirectories("~/work/repo/", homeDir, cwd, 6)
	if !exists {
		t.Fatal("expected ~/work/repo/ to exist")
	}
	wantSub := []string{"~/work/repo/sub-a/", "~/work/repo/sub-b/"}
	if !slices.Equal(sugs, wantSub) {
		t.Fatalf("SuggestDirectories(~/work/repo/) = %v, want %v", sugs, wantSub)
	}

	// Relative path against cwd preserves relative style.
	sugs, exists = tui.SuggestDirectories("repo/sub-", homeDir, cwd, 6)
	if exists {
		t.Fatal("expected repo/sub- not to exist")
	}
	wantRel := []string{"repo/sub-a/", "repo/sub-b/"}
	if !slices.Equal(sugs, wantRel) {
		t.Fatalf("SuggestDirectories(repo/sub-) = %v, want %v", sugs, wantRel)
	}

	// Absolute path preserves absolute prefix.
	absPrefix := filepath.Join(homeDir, "work", "re")
	sugs, _ = tui.SuggestDirectories(absPrefix, homeDir, cwd, 6)
	wantAbs := []string{
		filepath.Join(homeDir, "work", "repo") + "/",
		filepath.Join(homeDir, "work", "review") + "/",
	}
	if !slices.Equal(sugs, wantAbs) {
		t.Fatalf("SuggestDirectories(abs) = %v, want %v", sugs, wantAbs)
	}

	// Hidden directories appear only when prefix starts with '.'.
	sugs, _ = tui.SuggestDirectories("~/work/.", homeDir, cwd, 6)
	if !slices.Equal(sugs, []string{"~/work/.hidden/"}) {
		t.Fatalf("SuggestDirectories(~/work/.) = %v, want [~/work/.hidden/]", sugs)
	}
}

func TestKeyValueInputFocusPath_TabCompleteCycleAndStatus(t *testing.T) {
	t.Parallel()
	homeDir, cwd := setupDirTree(t)
	noColor := true
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	kv := tui.NewKeyValueInput(th)
	kv.SetWidth(80)
	kv.FocusPath("Read path: ", "~/dir", homeDir, cwd)

	kv = typeRunes(kv, "~/work/re")
	if kv.DirExists() {
		t.Fatal("expected DirExists=false for partial ~/work/re")
	}
	if view := stripANSI(kv.View(80)); !strings.Contains(view, "[new path]") || !strings.Contains(view, "~/work/repo/") || !strings.Contains(view, "(Enter:apply  Esc:cancel)") {
		t.Fatalf("unexpected FocusPath partial view:\n%s", view)
	}

	// Cycle Down/Ctrl+N and Up/Ctrl+P across suggestions.
	kv, _, _ = kv.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if kv.SelectedIndex() != 1 {
		t.Fatalf("SelectedIndex after Down = %d, want 1", kv.SelectedIndex())
	}
	kv, _, _ = kv.Update(tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl})
	if kv.SelectedIndex() != 0 {
		t.Fatalf("SelectedIndex after Ctrl+P = %d, want 0", kv.SelectedIndex())
	}

	// Tab completes ~/work/repo/ and immediately recalculates subdirectories.
	kv, _, _ = kv.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if kv.Value() != "~/work/repo/" {
		t.Fatalf("Value after Tab = %q, want ~/work/repo/", kv.Value())
	}
	if !kv.DirExists() {
		t.Fatal("expected DirExists=true after Tab completed ~/work/repo/")
	}
	wantSub := []string{"~/work/repo/sub-a/", "~/work/repo/sub-b/"}
	if !slices.Equal(kv.Suggestions(), wantSub) {
		t.Fatalf("Suggestions after Tab = %v, want %v", kv.Suggestions(), wantSub)
	}
	if view := stripANSI(kv.View(80)); !strings.Contains(view, "[✓ exists]") || !strings.Contains(view, "~/work/repo/sub-a/") {
		t.Fatalf("unexpected FocusPath completed view:\n%s", view)
	}

	// Ctrl+N selects sub-b, Tab completes, Enter submits.
	kv, _, _ = kv.Update(tea.KeyPressMsg{Code: 'n', Mod: tea.ModCtrl})
	kv, _, _ = kv.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if kv.Value() != "~/work/repo/sub-b/" {
		t.Fatalf("Value after 2nd Tab = %q, want ~/work/repo/sub-b/", kv.Value())
	}
	kv, sub, _ := kv.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !sub.Submitted || sub.Value != "~/work/repo/sub-b/" {
		t.Fatalf("unexpected submit result: %+v", sub)
	}

	// Ctrl+C cancels DirInput cleanly.
	kv.FocusPath("Read path: ", "~/dir", homeDir, cwd)
	kv, sub, _ = kv.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if !sub.Cancelled || kv.Focused() {
		t.Fatalf("DirInput Ctrl+C: sub=%+v focused=%v, want Cancelled=true focused=false", sub, kv.Focused())
	}
}

func TestDirInput_PasteRefreshesSuggestions(t *testing.T) {
	t.Parallel()
	homeDir, cwd := setupDirTree(t)
	noColor := true
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	d := tui.NewDirInput(th, homeDir, cwd)
	d.SetWidth(80)
	d.Focus("Path: ", "~/dir")

	d, _, _ = d.Update(tea.PasteMsg{Content: "~/work/re"})
	if d.Value() != "~/work/re" {
		t.Fatalf("Value after paste = %q, want ~/work/re", d.Value())
	}
	want := []string{"~/work/repo/", "~/work/review/"}
	if !slices.Equal(d.Suggestions(), want) {
		t.Fatalf("Suggestions after paste = %v, want %v", d.Suggestions(), want)
	}
	if d.DirExists() {
		t.Fatal("expected DirExists=false for partial pasted path")
	}

	d.Focus("Path: ", "~/dir")
	d, _, _ = d.Update(tea.PasteMsg{Content: "~/work/repo/"})
	if !d.DirExists() {
		t.Fatal("expected DirExists=true for existing pasted dir")
	}
	wantSub := []string{"~/work/repo/sub-a/", "~/work/repo/sub-b/"}
	if !slices.Equal(d.Suggestions(), wantSub) {
		t.Fatalf("Suggestions after existing dir paste = %v, want %v", d.Suggestions(), wantSub)
	}
}

func TestFilterListVimTopBottomAndHalfPage(t *testing.T) {
	t.Parallel()
	th := tui.NewTheme()
	items := make([]tui.ListItem, 10)
	for i := range items {
		items[i] = tui.ListItem{ID: string(rune('a' + i)), Title: string(rune('a' + i))}
	}
	fl := tui.NewFilterList(th, items)
	fl.SetSize(40, 4)

	fl, _, _ = fl.Update(tea.KeyPressMsg{Code: 'G', Text: "G"})
	if fl.Cursor() != 9 {
		t.Fatalf("Cursor after G = %d, want 9", fl.Cursor())
	}
	fl, _, _ = fl.Update(tea.KeyPressMsg{Code: 'g', Text: "g"})
	if fl.Cursor() != 0 {
		t.Fatalf("Cursor after g = %d, want 0", fl.Cursor())
	}
	fl, _, _ = fl.Update(tea.KeyPressMsg{Code: 'd', Mod: tea.ModCtrl})
	if fl.Cursor() != 2 {
		t.Fatalf("Cursor after Ctrl+D = %d, want 2", fl.Cursor())
	}
	fl, _, _ = fl.Update(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	if fl.Cursor() != 0 {
		t.Fatalf("Cursor after Ctrl+U = %d, want 0", fl.Cursor())
	}
}

func TestNewAideHuhKeyMapAndTheme(t *testing.T) {
	t.Parallel()
	km := tui.NewAideHuhKeyMap()
	if !slices.Contains(km.Quit.Keys(), "esc") {
		t.Fatalf("expected esc in Quit keys, got %v", km.Quit.Keys())
	}
	if !slices.Contains(km.Select.Filter.Keys(), "/") || !slices.Contains(km.Select.Down.Keys(), "j") {
		t.Fatalf("Select missing / or j bindings: filter=%v down=%v", km.Select.Filter.Keys(), km.Select.Down.Keys())
	}
	if !slices.Contains(km.MultiSelect.Toggle.Keys(), "space") || !slices.Contains(km.MultiSelect.Up.Keys(), "k") {
		t.Fatalf("MultiSelect missing space or k bindings: toggle=%v up=%v", km.MultiSelect.Toggle.Keys(), km.MultiSelect.Up.Keys())
	}

	noColor := true
	if th := tui.NewAideHuhTheme(tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})); th == nil {
		t.Fatal("NewAideHuhTheme(NoColor) returned nil")
	}
	color := false
	if th := tui.NewAideHuhTheme(tui.NewTheme(tui.ThemeOptions{NoColor: &color})); th == nil {
		t.Fatal("NewAideHuhTheme(color) returned nil")
	}
}
