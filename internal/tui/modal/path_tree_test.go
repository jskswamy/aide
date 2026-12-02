package modal_test

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/modal"
	"github.com/muesli/termenv"
)

func stripANSISeqs(s string) string {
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

func extractCapRowOrder(view string) []string {
	var names []string
	for _, line := range strings.Split(view, "\n") {
		plain := stripANSISeqs(line)
		var rest string
		switch {
		case strings.Contains(plain, "[x] "):
			_, rest, _ = strings.Cut(plain, "[x] ")
		case strings.Contains(plain, "[ ] "):
			_, rest, _ = strings.Cut(plain, "[ ] ")
		default:
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) > 0 {
			names = append(names, fields[0])
		}
	}
	return names
}

func TestPermissionsModel_CapToggleDoesNotReorderList(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		CWD:           home,
	}
	reg := map[string]capability.Capability{
		"aws":    {Name: "aws", Description: "AWS CLI"},
		"beads":  {Name: "beads", Description: "Issue tracker"},
		"docker": {Name: "docker", Description: "Docker CLI"},
		"github": {Name: "github", Description: "GitHub CLI"},
		"go":     {Name: "go", Description: "Go toolchain"},
	}
	insp := modal.NewInspectFromSessionState(st)
	insp.Available.Capabilities = nil
	insp.Effective.ActiveCaps = []sessionctl.CapabilitySummary{
		{Name: "beads", Source: "context config"},
		{Name: "go", Source: "context config"},
	}
	insp.Effective.SuggestedCaps = []sessionctl.CapabilitySummary{
		{Name: "github", Source: "detected"},
	}

	draft := modal.NewDraftState(st, &insp, nil, home)
	m := modal.NewPermissionsModel(draft, reg, tui.NewTheme())

	wantOrder := []string{"github", "beads", "go", "aws", "docker"}
	gotBefore := extractCapRowOrder(m.View(88, 24))
	if strings.Join(gotBefore, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("initial cap order = %v, want %v", gotBefore, wantOrder)
	}

	// 1. Toggle suggested cap "github" ON -> must stay at index 0 (not jump into active group).
	m = sendKeys(m, tea.KeyMsg{Type: tea.KeySpace})
	if !draft.IsCapabilityEffective("github") {
		t.Fatal("expected github enabled after Space")
	}
	outAfterSuggest := m.View(88, 24)
	if got := extractCapRowOrder(outAfterSuggest); strings.Join(got, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("order changed after toggling suggested cap: got %v, want %v", got, wantOrder)
	}
	if !strings.Contains(outAfterSuggest, "> [x] github") || !strings.Contains(outAfterSuggest, "[staged]") {
		t.Fatalf("expected github checked and staged in place:\n%s", outAfterSuggest)
	}

	// 2. Move down to baseline-active "beads" and toggle OFF -> must stay at index 1.
	m = sendKeys(m, tea.KeyMsg{Type: tea.KeyDown}, tea.KeyMsg{Type: tea.KeySpace})
	if draft.IsCapabilityEffective("beads") {
		t.Fatal("expected beads disabled after Space")
	}
	if got := extractCapRowOrder(m.View(88, 24)); strings.Join(got, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("order changed after toggling baseline-active cap off: got %v, want %v", got, wantOrder)
	}

	// 3. Move down to inactive "docker" (index 4) and toggle ON -> must stay at index 4.
	m = sendKeys(m, tea.KeyMsg{Type: tea.KeyDown}, tea.KeyMsg{Type: tea.KeyDown}, tea.KeyMsg{Type: tea.KeyDown}, tea.KeyMsg{Type: tea.KeySpace})
	if !draft.IsCapabilityEffective("docker") {
		t.Fatal("expected docker enabled after Space")
	}
	if got := extractCapRowOrder(m.View(88, 24)); strings.Join(got, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("order changed after toggling inactive cap on: got %v, want %v", got, wantOrder)
	}
}

func TestPermissionsModel_PathTreeHierarchyAlignmentFilterAndDeepCap(t *testing.T) {
	t.Parallel()
	home := "/Users/alice"
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		CWD:           home,
	}
	insp := modal.NewInspectFromSessionState(st)
	insp.Effective.ReadablePaths = []string{
		filepath.Join(home, ".claude"),
		filepath.Join(home, ".config/agenix"),
		filepath.Join(home, ".config/aide/secrets"),
		filepath.Join(home, ".config/ghostty"),
		filepath.Join(home, "source/github.com/jskswamy/aide"),
		filepath.Join(home, "source/github.com/tails-mpt"),
		filepath.Join(home, "source/github.com/tails-mpt/tailsctl"),
		"/etc/nix",
	}
	insp.Effective.WritablePaths = []string{
		filepath.Join(home, "Library/Application Support/rex"),
		filepath.Join(home, "Library/Application Support/rex/server.sock"),
		filepath.Join(home, "Library/Application Support/rtk/profiles/default"),
	}
	insp.Effective.NeverAllow = []string{
		filepath.Join(home, ".ssh"),
	}

	var buf bytes.Buffer
	noColor := false
	prof := termenv.TrueColor
	thColor := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor, Output: &buf, ColorProfile: &prof})

	draft := modal.NewDraftState(st, &insp, nil, home)
	m := modal.NewPermissionsModel(draft, capability.Builtins(), thColor)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 30})
	m = sendKeys(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}}) // Paths section

	view := m.View(80, 30)
	assertBalancedANSI(t, "PathTree color 80x30", view)
	plain := stripANSISeqs(view)

	// Single-child chains must be compressed cleanly.
	for _, want := range []string{
		"├─ .config",
		"aide/secrets",
		"rtk/profiles/default",
		"source/github.com",
		"tails-mpt",
		"tailsctl",
		"/etc/nix",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected compressed tree item %q in:\n%s", want, plain)
		}
	}

	// All badge columns inside the list body must align to the exact same visual column.
	badgeCol := -1
	for _, line := range strings.Split(plain, "\n") {
		if strings.HasPrefix(line, "Section:") || strings.HasPrefix(line, "Permissions") ||
			strings.HasPrefix(line, "─") || strings.HasPrefix(line, "▎") || strings.Contains(line, "space:RO/RW") {
			continue
		}
		if pos := strings.Index(line, "["); pos >= 0 {
			col := lipgloss.Width(line[:pos])
			if badgeCol == -1 {
				badgeCol = col
			} else if col != badgeCol {
				t.Fatalf("misaligned path tree badge (col %d != %d):\n%s", col, badgeCol, plain)
			}
		}
	}
	if badgeCol < 0 {
		t.Fatalf("no path badges rendered:\n%s", plain)
	}

	// Navigating to a nested leaf must display its FULL tilde path in the bottom detail bar.
	m = sendKeys(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
	for _, r := range "server.sock" {
		m = sendKeys(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	m = sendKeys(m, tea.KeyMsg{Type: tea.KeyEnter})
	filteredPlain := stripANSISeqs(m.View(80, 24))
	if !strings.Contains(filteredPlain, "~/Library/Application Support/rex/server.sock") {
		t.Fatalf("expected full tilde path in filtered tree/detail:\n%s", filteredPlain)
	}
	// Single matching leaf must compress cleanly with no dangling pipe connectors.
	for _, line := range strings.Split(filteredPlain, "\n") {
		if strings.Contains(line, "server.sock") && strings.Contains(line, "[RW]") {
			if strings.Contains(line, "│") || strings.Contains(line, "├─") {
				t.Fatalf("unexpected dangling tree connector on single filtered match: %q", line)
			}
		}
	}

	// Clear filter and verify narrow (48x16) uses compact 2-char connectors without overflowing.
	m.ClearActiveFilter()
	narrow := m.View(48, 16)
	assertBalancedANSI(t, "PathTree color 48x16", narrow)
	for i, line := range strings.Split(narrow, "\n") {
		if lipgloss.Width(line) > 48 {
			t.Fatalf("narrow path tree line %d exceeded 48 cols (%d): %q", i, lipgloss.Width(line), stripANSISeqs(line))
		}
	}
	narrowPlain := stripANSISeqs(narrow)
	if !strings.Contains(narrowPlain, "├ ") && !strings.Contains(narrowPlain, "└ ") {
		t.Fatalf("expected compact 2-char tree connectors at 48 cols:\n%s", narrowPlain)
	}
}

func TestPermissionsModel_PathTreeDeepBranchingCapsIndentAndPreservesTail(t *testing.T) {
	t.Parallel()
	home := "/Users/alice"
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		CWD:           home,
	}
	insp := modal.NewInspectFromSessionState(st)
	// Create 8 genuine branching levels under ~ to trigger the width-aware maxDepth cap.
	insp.Effective.ReadablePaths = []string{
		filepath.Join(home, "l1/s1"),
		filepath.Join(home, "l1/l2/s2"),
		filepath.Join(home, "l1/l2/l3/s3"),
		filepath.Join(home, "l1/l2/l3/l4/s4"),
		filepath.Join(home, "l1/l2/l3/l4/l5/s5"),
		filepath.Join(home, "l1/l2/l3/l4/l5/l6/s6"),
		filepath.Join(home, "l1/l2/l3/l4/l5/l6/l7/s7"),
		filepath.Join(home, "l1/l2/l3/l4/l5/l6/l7/l8/deep-leaf-one.yaml"),
		filepath.Join(home, "l1/l2/l3/l4/l5/l6/l7/l8/deep-leaf-two.yaml"),
	}

	draft := modal.NewDraftState(st, &insp, nil, home)
	m := modal.NewPermissionsModel(draft, capability.Builtins(), tui.NewTheme())
	m, _ = m.Update(tea.WindowSizeMsg{Width: 68, Height: 26})
	m = sendKeys(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}})

	view := m.View(68, 26)
	for _, want := range []string{"deep-leaf-one.yaml", "deep-leaf-two.yaml"} {
		if !strings.Contains(view, want) {
			t.Fatalf("deep tree lost tail filename %q:\n%s", want, view)
		}
	}
	// Verify every rendered line respects width and no tree row indents past maxDepth (6 * 3 = 18 + 2 cursor = 20).
	foundDeepRow := false
	for i, line := range strings.Split(view, "\n") {
		if lipgloss.Width(line) > 68 {
			t.Fatalf("deep tree line %d exceeded 68 cols (%d): %q", i, lipgloss.Width(line), line)
		}
		plain := stripANSISeqs(line)
		if strings.Contains(plain, "[RO]") {
			if idx := strings.Index(plain, "l7/l8/deep-leaf-one.yaml"); idx >= 0 {
				foundDeepRow = true
				if col := lipgloss.Width(plain[:idx]); col > 20 {
					t.Fatalf("deep leaf indent was not capped (visual col %d > 20): %q", col, plain)
				}
			}
		}
	}
	if !foundDeepRow {
		t.Fatalf("expected flattened deep leaf row l7/l8/deep-leaf-one.yaml [RO] in:\n%s", view)
	}
}

func TestPermissionsModel_PathTreeAddAndToggleKeepsCursorOnPath(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		CWD:           home,
	}
	insp := modal.NewInspectFromSessionState(st)
	insp.Effective.ReadablePaths = []string{
		filepath.Join(home, "alpha"),
		filepath.Join(home, "zeta"),
	}
	draft := modal.NewDraftState(st, &insp, nil, home)
	m := modal.NewPermissionsModel(draft, capability.Builtins(), tui.NewTheme())
	m = sendKeys(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}})

	// Add a new RO path "~/middle" -> cursor should land directly on "middle" in the tree.
	m = sendKeys(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	for _, r := range "~/middle" {
		m = sendKeys(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	m = sendKeys(m, tea.KeyMsg{Type: tea.KeyEnter})
	v1 := m.View(80, 22)
	if !strings.Contains(v1, "> ├─ middle") || !strings.Contains(v1, "[RO staged]") {
		t.Fatalf("expected cursor on newly staged ~/middle [RO staged]:\n%s", v1)
	}

	// Press Space to upgrade ~/middle from RO -> RW staged: cursor must stay on middle.
	m = sendKeys(m, tea.KeyMsg{Type: tea.KeySpace})
	v2 := m.View(80, 22)
	if !strings.Contains(v2, "> ├─ middle") || !strings.Contains(v2, "[RW staged]") {
		t.Fatalf("expected cursor to stay on upgraded ~/middle [RW staged]:\n%s", v2)
	}
}

func TestPermissionsModel_PathTreeDeduplicatesTrailingSlashAndROPlusRW(t *testing.T) {
	t.Parallel()
	home := "/Users/alice"
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		CWD:           home,
	}
	insp := modal.NewInspectFromSessionState(st)
	insp.Effective.ReadablePaths = []string{
		filepath.Join(home, ".config/bivouac"),
	}
	insp.Effective.WritablePaths = []string{
		filepath.Join(home, ".config/bivouac") + "/",
		filepath.Join(home, "work/repo"),
		filepath.Join(home, "work/repo") + "/",
	}

	draft := modal.NewDraftState(st, &insp, nil, home)
	m := modal.NewPermissionsModel(draft, capability.Builtins(), tui.NewTheme())
	m = sendKeys(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}})

	view := m.View(80, 20)
	if cnt := strings.Count(view, "bivouac"); cnt != 2 { // once in tree row, once in detail bar
		t.Fatalf("expected bivouac once in tree (plus detail bar), got count=%d in:\n%s", cnt, view)
	}
	if !strings.Contains(view, ".config/bivouac") || !strings.Contains(view, "[RW]") {
		t.Fatalf("expected deduplicated .config/bivouac [RW] in:\n%s", view)
	}
	if strings.Contains(view, "[RO]") {
		t.Fatalf("expected RW to supersede redundant RO on same path:\n%s", view)
	}
	if cnt := strings.Count(view, "work/repo"); cnt != 1 {
		t.Fatalf("expected trailing-slash duplicate work/repo collapsed to 1 row, got %d in:\n%s", cnt, view)
	}
}

func TestPermissionsModel_PathTreeFilterDoesNotResurrectSupersededRO(t *testing.T) {
	t.Parallel()
	home := "/Users/alice"
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		CWD:           home,
	}
	insp := modal.NewInspectFromSessionState(st)
	insp.Effective.ReadablePaths = []string{
		"/tmp/shared",
		"/tmp/only-ro",
	}
	insp.Effective.WritablePaths = []string{
		"/tmp/shared",
	}

	draft := modal.NewDraftState(st, &insp, nil, home)
	m := modal.NewPermissionsModel(draft, capability.Builtins(), tui.NewTheme())
	m = sendKeys(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}})

	// Filter by "RO": /tmp/shared is effectively RW and must NOT appear as RO.
	m = sendKeys(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}},
		tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'R'}},
		tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'O'}},
		tea.KeyMsg{Type: tea.KeyEnter},
	)
	view := m.View(80, 20)
	if strings.Contains(view, "shared") {
		t.Fatalf("RO filter resurrected superseded RO rule for writable /tmp/shared:\n%s", view)
	}
	if !strings.Contains(view, "/tmp/only-ro") || !strings.Contains(view, "[RO]") {
		t.Fatalf("expected /tmp/only-ro [RO] in filtered view:\n%s", view)
	}
}

func TestPermissionsModel_PathTreeNarrowWidthPreservesEndingsAndBadgeGap(t *testing.T) {
	t.Parallel()
	home := "/Users/alice"
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		CWD:           home,
	}
	insp := modal.NewInspectFromSessionState(st)
	insp.Effective.ReadablePaths = []string{
		filepath.Join(home, ".config/very-long-shared-prefix-file-one"),
		filepath.Join(home, ".config/very-long-shared-prefix-file-two"),
	}
	insp.Effective.NeverAllow = []string{
		filepath.Join(home, ".ssh"),
	}

	draft := modal.NewDraftState(st, &insp, nil, home)
	m := modal.NewPermissionsModel(draft, capability.Builtins(), tui.NewTheme())
	m = sendKeys(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}})

	// At 32 cols with [LOCKED never_allow], both 2nd-level files must preserve distinct endings.
	narrow := stripANSISeqs(m.View(32, 16))
	if !strings.Contains(narrow, "one") || !strings.Contains(narrow, "two") {
		t.Fatalf("narrow 32-col view lost filename endings:\n%s", narrow)
	}
	for i, line := range strings.Split(narrow, "\n") {
		if lipgloss.Width(line) > 32 {
			t.Fatalf("narrow line %d exceeded 32 cols (%d): %q", i, lipgloss.Width(line), line)
		}
	}

	// At normal width (60 cols) with a long path hitting the badge column, keep >=2 spaces before badge.
	insp.Effective.ReadablePaths = append(insp.Effective.ReadablePaths,
		filepath.Join(home, ".config/extraordinarily-long-filename-that-reaches-the-badge-column.yaml"),
	)
	draft2 := modal.NewDraftState(st, &insp, nil, home)
	m2 := modal.NewPermissionsModel(draft2, capability.Builtins(), tui.NewTheme())
	m2 = sendKeys(m2, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}})
	wide := stripANSISeqs(m2.View(60, 20))
	for _, line := range strings.Split(wide, "\n") {
		if idx := strings.Index(line, "[RO]"); idx > 0 {
			if idx < 2 || line[idx-2:idx] != "  " {
				t.Fatalf("expected at least 2 spaces before [RO] badge in %q\nfull view:\n%s", line, wide)
			}
		}
	}
}

func TestPermissionsModel_PathTreeWeakerStagedDoesNotHideStrongerBaseline(t *testing.T) {
	t.Parallel()
	home := "/Users/alice"
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		CWD:           home,
	}
	insp := modal.NewInspectFromSessionState(st)
	insp.Effective.WritablePaths = []string{
		filepath.Join(home, "work"),
	}
	insp.Effective.DeniedPaths = []string{
		filepath.Join(home, "secret"),
	}

	draft := modal.NewDraftState(st, &insp, nil, home)
	// Stage weaker rules on top of stronger inherited baseline rules.
	if err := draft.AddPath(modal.PathKindRead, filepath.Join(home, "work")); err != nil {
		t.Fatalf("AddPath(read, work) error: %v", err)
	}
	if err := draft.AddPath(modal.PathKindWrite, filepath.Join(home, "secret")); err != nil {
		t.Fatalf("AddPath(write, secret) error: %v", err)
	}

	m := modal.NewPermissionsModel(draft, capability.Builtins(), tui.NewTheme())
	m = sendKeys(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}})
	view := stripANSISeqs(m.View(88, 20))

	if !strings.Contains(view, "[RW (+RO staged)]") {
		t.Fatalf("expected inherited RW to remain primary with pending +RO staged note:\n%s", view)
	}
	if strings.Contains(view, "[RO staged]") {
		t.Fatalf("staged RO must not hide inherited RW grant:\n%s", view)
	}
	if !strings.Contains(view, "[DENY (+RW staged)]") {
		t.Fatalf("expected inherited DENY to remain primary with pending +RW staged note:\n%s", view)
	}
	if strings.Contains(view, "[RW staged]") {
		t.Fatalf("staged RW must not hide inherited DENY rule:\n%s", view)
	}

	// Pressing 'd' on secret [DENY (+RW staged)] must unstage ExtraWritable cleanly without error.
	m = sendKeys(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	if len(draft.ChangeSet.ExtraWritable) != 0 {
		t.Fatalf("expected ExtraWritable unstaged on first 'd', got %v", draft.ChangeSet.ExtraWritable)
	}
	afterSecretD := stripANSISeqs(m.View(88, 20))
	if strings.Contains(afterSecretD, "+RW staged") || strings.Contains(afterSecretD, "inherited denied") {
		t.Fatalf("expected secret back to clean [DENY] without error:\n%s", afterSecretD)
	}

	// Move down to work [RW (+RO staged)]: first 'd' removes ExtraReadable without adding a deny.
	m = sendKeys(m, tea.KeyMsg{Type: tea.KeyDown}, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	if len(draft.ChangeSet.ExtraReadable) != 0 {
		t.Fatalf("expected ExtraReadable unstaged on first 'd', got %v", draft.ChangeSet.ExtraReadable)
	}
	if len(draft.ChangeSet.ExtraDenied) != 0 {
		t.Fatalf("first 'd' on RW (+RO staged) must not add a deny, got ExtraDenied=%v", draft.ChangeSet.ExtraDenied)
	}
	afterWorkD := stripANSISeqs(m.View(88, 20))
	if strings.Contains(afterWorkD, "+RO staged") {
		t.Fatalf("expected work back to clean [RW]:\n%s", afterWorkD)
	}

	// Second 'd' on clean baseline work [RW] demotes it to ExtraDenied as usual.
	m = sendKeys(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	if len(draft.ChangeSet.ExtraDenied) != 1 {
		t.Fatalf("second 'd' on baseline work should demote to ExtraDenied, got %v", draft.ChangeSet.ExtraDenied)
	}
	if afterDeny := stripANSISeqs(m.View(88, 20)); !strings.Contains(afterDeny, "[DENY staged]") {
		t.Fatalf("expected work to show [DENY staged] after second 'd':\n%s", afterDeny)
	}
}
