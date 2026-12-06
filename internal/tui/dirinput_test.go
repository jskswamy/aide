package tui_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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

func typeDirRunes(d tui.DirInput, s string) tui.DirInput {
	for _, r := range s {
		d, _, _ = d.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	return d
}

type staticSuggestSource struct {
	fn func(query string) []tui.SuggestionItem
}

func (s staticSuggestSource) Suggest(query string) []tui.SuggestionItem {
	return s.fn(query)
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

func TestSuggestPathEntries_IncludeFilesBoundedAndBrokenSymlinks(t *testing.T) {
	t.Parallel()
	homeDir, cwd := setupDirTree(t)

	// Broken symlink should be ignored gracefully without error/panic.
	if err := os.Symlink("/nonexistent/target", filepath.Join(cwd, "broken-link")); err != nil {
		t.Fatal(err)
	}

	// includeFiles=false excludes readme.txt and broken-link.
	cands, exists := tui.SuggestPathEntries("~/work/r", homeDir, cwd, 10, false)
	if exists {
		t.Fatal("expected ~/work/r not to exist")
	}
	if len(cands) != 2 || cands[0].Text != "~/work/repo/" || cands[1].Text != "~/work/review/" {
		t.Fatalf("includeFiles=false got %+v", cands)
	}

	// includeFiles=true includes readme.txt without trailing slash and marks exists=true for it.
	cands, _ = tui.SuggestPathEntries("~/work/r", homeDir, cwd, 10, true)
	wantWithFile := []tui.PathCandidate{
		{Text: "~/work/readme.txt", IsDir: false},
		{Text: "~/work/repo/", IsDir: true},
		{Text: "~/work/review/", IsDir: true},
	}
	if !slices.Equal(cands, wantWithFile) {
		t.Fatalf("includeFiles=true got %+v, want %+v", cands, wantWithFile)
	}
	_, fileExists := tui.SuggestPathEntries("~/work/readme.txt", homeDir, cwd, 10, true)
	if !fileExists {
		t.Fatal("expected exists=true for regular file when includeFiles=true")
	}

	// Unreadable directory fails gracefully without crashing.
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		lockedDir := filepath.Join(homeDir, "locked")
		if err := os.MkdirAll(filepath.Join(lockedDir, "secret"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(lockedDir, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(lockedDir, 0o755) })
		lockedSugs, _ := tui.SuggestDirectories("~/locked/", homeDir, cwd, 10)
		if len(lockedSugs) != 0 {
			t.Fatalf("expected 0 suggestions for unreadable dir, got %v", lockedSugs)
		}
	}

	// Bounded File.ReadDir(256) cap: directory with 300 entries yields at most 256.
	hugeDir := filepath.Join(homeDir, "huge")
	if err := os.MkdirAll(hugeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range 300 {
		if err := os.Mkdir(filepath.Join(hugeDir, fmt.Sprintf("d-%03d", i)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	bounded, _ := tui.SuggestDirectories("~/huge/", homeDir, cwd, 300)
	if len(bounded) > 256 {
		t.Fatalf("SuggestDirectories returned %d entries, expected <= 256 cap", len(bounded))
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
	if view := stripANSI(kv.View(80)); !strings.Contains(view, "[new path]") || !strings.Contains(view, "~/work/repo/") || !strings.Contains(view, "(Enter:apply  Esc:hide)") {
		t.Fatalf("unexpected FocusPath partial view:\n%s", view)
	}

	// Ctrl+P must NOT cycle (removed for multiplexer safety).
	kv, _, _ = kv.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if kv.SelectedIndex() != 1 {
		t.Fatalf("SelectedIndex after Down = %d, want 1", kv.SelectedIndex())
	}
	kv, _, _ = kv.Update(tea.KeyPressMsg{Code: 'p', Mod: tea.ModCtrl})
	if kv.SelectedIndex() != 1 {
		t.Fatalf("SelectedIndex after Ctrl+P = %d, want 1 (Ctrl+P must be unbound)", kv.SelectedIndex())
	}
	// Shift+Tab cycles backward cleanly.
	kv, _, _ = kv.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if kv.SelectedIndex() != 0 {
		t.Fatalf("SelectedIndex after Shift+Tab = %d, want 0", kv.SelectedIndex())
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

	// Ctrl+C cancels DirInput cleanly even when suggestions are visible.
	kv.FocusPath("Read path: ", "~/dir", homeDir, cwd)
	kv, sub, _ = kv.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if !sub.Cancelled || kv.Focused() {
		t.Fatalf("DirInput Ctrl+C: sub=%+v focused=%v, want Cancelled=true focused=false", sub, kv.Focused())
	}
}

func TestDirInput_TwoStepEscAndLiteralGlobEnter(t *testing.T) {
	t.Parallel()
	homeDir, cwd := setupDirTree(t)
	noColor := true
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	d := tui.NewDirInput(th, homeDir, cwd)
	d.SetWidth(80)
	d.Focus("Path: ", "~/dir")
	d = typeDirRunes(d, "~/work/re")
	if !d.SuggestionsVisible() || len(d.Suggestions()) != 2 {
		t.Fatalf("expected visible suggestions, got visible=%v sugs=%v", d.SuggestionsVisible(), d.Suggestions())
	}

	// First Esc hides suggestion list without losing input focus.
	d, sub, _ := d.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if sub.Cancelled || !d.Focused() || d.SuggestionsVisible() {
		t.Fatalf("1st Esc: sub=%+v focused=%v visible=%v, want not cancelled, focused, hidden", sub, d.Focused(), d.SuggestionsVisible())
	}
	if d.Value() != "~/work/re" {
		t.Fatalf("1st Esc altered input value to %q", d.Value())
	}
	// Tab while suggestions are hidden must not complete a hidden item.
	d, _, _ = d.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if d.Value() != "~/work/re" {
		t.Fatalf("Tab while hidden altered value to %q", d.Value())
	}
	if view := stripANSI(d.View(80)); !strings.Contains(view, "Esc:cancel") || strings.Contains(view, "~/work/repo/") {
		t.Fatalf("expected hidden suggestions and Esc:cancel hint, got:\n%s", view)
	}

	// Second Esc cancels input completely.
	d, sub, _ = d.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if !sub.Cancelled || d.Focused() {
		t.Fatalf("2nd Esc: sub=%+v focused=%v, want Cancelled=true focused=false", sub, d.Focused())
	}

	// Enter always submits literal glob patterns like ~/work/** even if source returns items.
	d.SetSuggestionSource(staticSuggestSource{fn: func(_ string) []tui.SuggestionItem {
		return []tui.SuggestionItem{{Text: "~/work/repo/"}}
	}})
	d.Focus("Path: ", "~/dir")
	d = typeDirRunes(d, "~/work/**")
	d, sub, _ = d.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !sub.Submitted || sub.Value != "~/work/**" {
		t.Fatalf("Enter should submit literal ~/work/**, got %+v", sub)
	}

	// IncludeFiles=true lists regular files in DirInput.
	d = tui.NewDirInput(th, homeDir, cwd)
	d.IncludeFiles = true
	d.SetWidth(80)
	d.Focus("Path: ", "~/file")
	d = typeDirRunes(d, "~/work/read")
	if !slices.Equal(d.Suggestions(), []string{"~/work/readme.txt"}) {
		t.Fatalf("IncludeFiles=true suggestions = %v, want [~/work/readme.txt]", d.Suggestions())
	}
}

func TestDirInput_SuggestionSourceBlockedTabAndStatusBadge(t *testing.T) {
	t.Parallel()
	noColor := true
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	d := tui.NewDirInput(th, "/home/u", "/home/u")
	d.SetWidth(100)
	d.SetSuggestionSource(staticSuggestSource{fn: func(query string) []tui.SuggestionItem {
		all := []tui.SuggestionItem{
			{Text: "ANTHROPIC_API_KEY", Badge: "secret key", Blocked: true, BlockReason: "pinned provider credential"},
			{Text: "AWS_REGION", Badge: "cloud"},
			{Text: "BAD\x1b_VAR", Badge: "tag\nline"},
		}
		if query == "" {
			return all
		}
		var out []tui.SuggestionItem
		for _, it := range all {
			if strings.HasPrefix(it.Text, query) {
				out = append(out, it)
			}
		}
		return out
	}})
	d.Focus("Env var: ", "AWS_*")

	// Non-filesystem SuggestionSource hides [new path]/[✓ exists] by default.
	rawView := d.View(140)
	v := stripANSI(rawView)
	if strings.Contains(v, "[new path]") || strings.Contains(v, "[✓ exists]") {
		t.Fatalf("expected [new path]/[✓ exists] hidden for SuggestionSource, got:\n%s", v)
	}
	if !strings.Contains(v, "ANTHROPIC_API_KEY [secret key] [blocked]") || !strings.Contains(v, "pinned provider credential") {
		t.Fatalf("expected blocked item badge and reason in view:\n%s", v)
	}
	if !strings.Contains(v, "BAD_VAR [tagline]") {
		t.Fatalf("expected SanitizeText to strip ESC/control chars from BAD_VAR, got:\n%s", v)
	}

	// Tab on blocked suggestion refuses completion and sets inline error.
	d, _, _ = d.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if d.Value() != "" {
		t.Fatalf("Tab completed blocked item into value %q", d.Value())
	}
	if d.Error() != "pinned provider credential" {
		t.Fatalf("Error() = %q, want %q", d.Error(), "pinned provider credential")
	}

	// Cycling down selects AWS_REGION (non-blocked) and clears Tab error; Tab completes it.
	d, _, _ = d.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	if d.Error() != "" {
		t.Fatalf("expected Error cleared on navigation, got %q", d.Error())
	}
	d, _, _ = d.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if d.Value() != "AWS_REGION" {
		t.Fatalf("Value after Tab on non-blocked item = %q, want AWS_REGION", d.Value())
	}

	// Custom status badge function renders sanitized custom badge (stripping ESC/newlines).
	d.SetStatusBadgeFunc(func(val string) string {
		return "[env\x1b:\n" + val + "]"
	})
	v2 := stripANSI(d.View(100))
	if !strings.Contains(v2, "[env:"+d.Value()+"]") {
		t.Fatalf("unexpected custom status badge view:\n%s", v2)
	}

	// Enter submits literal glob pattern AWS_*.
	d.SetValue("AWS_*")
	_, sub, _ := d.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !sub.Submitted || sub.Value != "AWS_*" {
		t.Fatalf("Enter should submit literal AWS_*, got %+v", sub)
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
