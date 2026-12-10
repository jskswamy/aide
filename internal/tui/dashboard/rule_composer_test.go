package dashboard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/tui"
	zone "github.com/lrstanley/bubblezone/v2"
)

func TestModalFrameDimsScalesOnDesktopPreserves80x24(t *testing.T) {
	t.Parallel()

	boxW, boxH, _, _, _, _ := tui.ModalFrameDims(80, 24)
	if boxW != 76 || boxH != 20 {
		t.Fatalf("ModalFrameDims(80, 24) = (%d, %d), want (76, 20)", boxW, boxH)
	}

	boxW, boxH, _, _, _, _ = tui.ModalFrameDims(160, 48)
	if boxW != 104 || boxH != 32 {
		t.Fatalf("ModalFrameDims(160, 48) = (%d, %d), want (104, 32)", boxW, boxH)
	}
}

func TestPathExistenceBadge_LiteralGlobDanglingSymlinkAndTemplate(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	homeDir := filepath.Join(tmp, "home")
	cwdDir := filepath.Join(tmp, "cwd")
	realDir := filepath.Join(homeDir, "real-dir")
	realFile := filepath.Join(homeDir, "real-file.txt")
	cwdSubDir := filepath.Join(cwdDir, "rel-sub")
	linkPath := filepath.Join(homeDir, "dangling-link")

	for _, dir := range []string{realDir, cwdSubDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("MkdirAll(%q): %v", dir, err)
		}
	}
	if err := os.WriteFile(realFile, []byte("ok"), 0o600); err != nil {
		t.Fatalf("WriteFile(%q): %v", realFile, err)
	}
	if err := os.Symlink(filepath.Join(tmp, "nope"), linkPath); err != nil {
		t.Fatalf("Symlink(%q): %v", linkPath, err)
	}

	cases := []struct {
		name        string
		rawPath     string
		wantLabel   string
		wantMissing bool
	}{
		{name: "existing dir", rawPath: "~/real-dir", wantLabel: "✓ exists", wantMissing: false},
		{name: "existing file", rawPath: "~/real-file.txt", wantLabel: "✓ file", wantMissing: false},
		{name: "missing path", rawPath: "~/.interanl-cli", wantLabel: "! not found", wantMissing: true},
		{name: "dangling symlink", rawPath: "~/dangling-link", wantLabel: "! not found", wantMissing: true},
		{name: "glob subtree", rawPath: "~/real-dir/**", wantLabel: "✓ base exists", wantMissing: false},
		{name: "glob middle segment", rawPath: "~/real-dir/*/certs", wantLabel: "✓ base exists", wantMissing: false},
		{name: "glob missing base", rawPath: "~/typo-dir/**", wantLabel: "! not found", wantMissing: true},
		{name: "dollar HOME expansion", rawPath: "$HOME/real-dir", wantLabel: "✓ exists", wantMissing: false},
		{name: "braced HOME expansion", rawPath: "${HOME}/real-dir", wantLabel: "✓ exists", wantMissing: false},
		{name: "relative path against cwd", rawPath: "rel-sub", wantLabel: "✓ exists", wantMissing: false},
		{name: "template path", rawPath: "{{ .project_root }}/bin", wantLabel: "template", wantMissing: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotLabel, gotMissing := pathExistenceBadge(tc.rawPath, homeDir, cwdDir)
			if gotLabel != tc.wantLabel || gotMissing != tc.wantMissing {
				t.Errorf("pathExistenceBadge(%q, %q, %q) = (%q, %v), want (%q, %v)",
					tc.rawPath, homeDir, cwdDir, gotLabel, gotMissing, tc.wantLabel, tc.wantMissing)
			}
		})
	}
}

func TestEnvKeyPresenceBadge_NeverRetainsValues(t *testing.T) {
	t.Parallel()

	environ := func() []string {
		return []string{"CORP_URL=https://secret", "CORP_REGION=us-east-1", " PlainInvalid "}
	}
	hostKeys := snapshotHostEnvKeySet(environ)
	if len(hostKeys) != 2 || !hostKeys["CORP_URL"] || !hostKeys["CORP_REGION"] {
		t.Fatalf("snapshotHostEnvKeySet returned unexpected keys: %#v", hostKeys)
	}

	cases := []struct {
		pattern string
		want    string
	}{
		{"CORP_URL", "✓ set"},
		{"MISSING_VAR", "unset in shell"},
		{"CORP_*", "pattern · 2 set"},
		{"OTHER_*", "pattern"},
	}

	for _, tc := range cases {
		if got := envKeyPresenceBadge(tc.pattern, hostKeys); got != tc.want {
			t.Errorf("envKeyPresenceBadge(%q) = %q, want %q", tc.pattern, got, tc.want)
		}
	}
}

func setupRuleComposerTestConfig(t *testing.T) (home, configDir string, deps Deps) {
	t.Helper()
	home = t.TempDir()
	configDir = filepath.Join(home, ".config", "aide")
	for _, dir := range []string{
		filepath.Join(configDir, "profiles"),
		filepath.Join(configDir, "secrets"),
		filepath.Join(home, "old-dir"),
		filepath.Join(home, "new-dir"),
		filepath.Join(home, "alpha"),
		filepath.Join(home, "beta"),
		filepath.Join(home, "gamma"),
		filepath.Join(home, "delta"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("MkdirAll(%q): %v", dir, err)
		}
	}
	cfgYAML := "default_profile: default\nagents:\n  claude:\n    binary: claude\n"
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	sandboxYAML := strings.Join([]string{
		"never_allow:",
		"  - ~/.old",
		"never_allow_env:",
		"  - CORP_SECRET_*",
		"scrub_env:",
		"  - SCRUB_*",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(configDir, "sandbox.yaml"), []byte(sandboxYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, prof := range []string{"default", "work"} {
		if err := os.WriteFile(filepath.Join(configDir, "profiles", prof+".yaml"), []byte("agent: claude\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	deps = Deps{
		DiscoverAgeKey:     func() (*secrets.AgeIdentity, error) { return nil, os.ErrNotExist },
		DiscoverRecipients: func() ([]secrets.AgeRecipient, error) { return nil, nil },
		DiscoverYubiKey:    func() ([]string, error) { return nil, nil },
		ScanAgents:         func() []string { return []string{"claude"} },
		LoadDoctor: func(_ context.Context, _, _, _ string) (doctor.Report, error) {
			return doctor.Report{}, nil
		},
	}
	return home, configDir, deps
}

func typeComposerRunes(c inlineRuleComposer, state *dashboardState, s string) inlineRuleComposer {
	for _, r := range s {
		c, _, _ = c.Update(tea.KeyPressMsg{Code: r, Text: string(r)}, state)
	}
	return c
}

func renderComposerPlain(blocks []bodyBlock) string {
	var lines []string
	for _, b := range blocks {
		lines = append(lines, b.lines...)
	}
	re := regexp.MustCompile(`\x1b\[[0-9;]*(?:[A-Za-z]|z)`)
	return re.ReplaceAllString(strings.Join(lines, "\n"), "")
}

func TestDashboardStateUndo_RecordPopAndClearOnRouteOrProfileSwitch(t *testing.T) {
	t.Parallel()

	home, configDir, deps := setupRuleComposerTestConfig(t)
	m := NewModel(Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		InitialRoute: RouteProfileAccess,
		Deps:         deps,
	})

	if got := m.state.undoDescription(); got != "" {
		t.Fatalf("initial undoDescription() = %q, want empty", got)
	}
	if desc, err := m.state.popUndo(); err != nil || desc != "" {
		t.Fatalf("initial popUndo() = (%q, %v), want (\"\", nil)", desc, err)
	}

	// Mutate draft after recording undo, then popUndo restores prior draft.
	m.state.recordUndo("Removed ~/.old")
	if got := m.state.undoDescription(); got != "Removed ~/.old" {
		t.Fatalf("undoDescription() = %q, want %q", got, "Removed ~/.old")
	}
	if err := m.state.mutateStage(func(draft *config.Config) error {
		draft.NeverAllow = nil
		return nil
	}); err != nil {
		t.Fatalf("mutateStage failed: %v", err)
	}
	if len(m.state.draftConfig().NeverAllow) != 0 {
		t.Fatalf("expected empty NeverAllow after mutation, got %v", m.state.draftConfig().NeverAllow)
	}

	desc, err := m.state.popUndo()
	if err != nil {
		t.Fatalf("popUndo() error = %v", err)
	}
	if desc != "Removed ~/.old" {
		t.Fatalf("popUndo() desc = %q, want %q", desc, "Removed ~/.old")
	}
	if m.state.undoDescription() != "" {
		t.Fatalf("undoDescription() after pop = %q, want empty", m.state.undoDescription())
	}
	if !slices.Equal(m.state.draftConfig().NeverAllow, []string{"~/.old"}) {
		t.Fatalf("restored NeverAllow = %v, want [~/.old]", m.state.draftConfig().NeverAllow)
	}
	if m.state.stage.Dirty() {
		t.Fatalf("expected clean stage after restoring baseline via popUndo")
	}

	// Switching route clears undo; same-route activateRoute preserves undo.
	m.state.recordUndo("Added ~/.extra")
	if err := m.state.mutateStage(func(draft *config.Config) error {
		draft.NeverAllow = append(draft.NeverAllow, "~/.extra")
		return nil
	}); err != nil {
		t.Fatalf("mutateStage failed: %v", err)
	}
	_ = m.activateRoute(RouteProfileAccess, true)
	if got := m.state.undoDescription(); got != "Added ~/.extra" {
		t.Fatalf("same-route activateRoute cleared undo: got %q", got)
	}
	_ = m.activateRoute(RouteSharedBlocked, true)
	if got := m.state.undoDescription(); got != "" {
		t.Fatalf("cross-route activateRoute did not clear undo: got %q", got)
	}
	revBefore := m.state.stageRevision()
	if desc, err := m.state.popUndo(); err != nil || desc != "" {
		t.Fatalf("popUndo after route switch = (%q, %v), want (\"\", nil)", desc, err)
	}
	if m.state.stageRevision() != revBefore {
		t.Fatalf("popUndo after route switch mutated stage (rev %d -> %d)", revBefore, m.state.stageRevision())
	}

	// Switching active profile clears undo.
	m.state.recordUndo("Added ~/.profile-edit")
	if err := m.state.mutateStage(func(draft *config.Config) error {
		draft.NeverAllow = append(draft.NeverAllow, "~/.profile-edit")
		return nil
	}); err != nil {
		t.Fatalf("mutateStage failed: %v", err)
	}
	_ = m.switchActiveProfile("work", "")
	if got := m.state.undoDescription(); got != "" {
		t.Fatalf("switchActiveProfile did not clear undo: got %q", got)
	}
	revBefore = m.state.stageRevision()
	if desc, err := m.state.popUndo(); err != nil || desc != "" {
		t.Fatalf("popUndo after profile switch = (%q, %v), want (\"\", nil)", desc, err)
	}
	if m.state.stageRevision() != revBefore {
		t.Fatalf("popUndo after profile switch mutated stage (rev %d -> %d)", revBefore, m.state.stageRevision())
	}
}

func TestInlineRuleComposer_RapidAddEditModeCycleAndControlPlaneGuard(t *testing.T) {
	t.Parallel()

	home, configDir, _ := setupRuleComposerTestConfig(t)
	state := newDashboardState(Config{
		ConfigDir: configDir,
		CWD:       home,
		HomeDir:   home,
	})
	useColor := false
	theme := tui.NewTheme(tui.ThemeOptions{NoColor: &useColor})
	noColorFlag := true
	noColorTheme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColorFlag})

	c := newInlineRuleComposer(theme)
	c.Open(state, ruleComposerSpec{
		ZonePrefix:         "rc-",
		Domain:             ruleDomainFolder,
		AllowedFolderPerms: []folderRulePerm{permReadOnly, permReadWrite, permBlocked},
		InitialFolderPerm:  permReadOnly,
	})
	if !c.Active() {
		t.Fatal("expected composer Active() after Open")
	}

	// 1. Rapid-add missing path -> Submitted=true, Closed=false, MissingOnDisk=true, input cleared, stays active.
	c = typeComposerRunes(c, state, "~/.nonexistent-typo")
	var res ruleComposerResult
	c, res, _ = c.Update(tea.KeyPressMsg{Code: tea.KeyEnter}, state)
	if !res.Submitted || res.Closed || res.Value != "~/.nonexistent-typo" || res.Domain != ruleDomainFolder || res.FolderPerm != permReadOnly || !res.MissingOnDisk || res.IsEdit {
		t.Fatalf("rapid-add result = %+v, want Submitted=true Closed=false FolderPerm=permReadOnly MissingOnDisk=true", res)
	}
	if c.input.Value() != "" || !c.Active() {
		t.Fatalf("expected cleared input and active composer after rapid-add, got val=%q active=%v", c.input.Value(), c.Active())
	}

	// 2. Ctrl+T cycles permReadOnly -> permReadWrite, F2 -> permBlocked, Alt+M -> permReadOnly, Ctrl+T -> permReadWrite.
	c, _, _ = c.Update(tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl}, state)
	if c.folderPerm != permReadWrite {
		t.Fatalf("after Ctrl+T folderPerm = %v, want permReadWrite", c.folderPerm)
	}
	c, _, _ = c.Update(tea.KeyPressMsg{Code: tea.KeyF2}, state)
	if c.folderPerm != permBlocked {
		t.Fatalf("after F2 folderPerm = %v, want permBlocked", c.folderPerm)
	}
	c, _, _ = c.Update(tea.KeyPressMsg{Code: 'm', Mod: tea.ModAlt}, state)
	if c.folderPerm != permReadOnly {
		t.Fatalf("after Alt+M folderPerm = %v, want permReadOnly", c.folderPerm)
	}
	c, _, _ = c.Update(tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl}, state)
	if c.folderPerm != permReadWrite {
		t.Fatalf("after second Ctrl+T folderPerm = %v, want permReadWrite", c.folderPerm)
	}

	// 3. Control-plane write guard blocks ~/.config/aide/keys inline.
	c = typeComposerRunes(c, state, "~/.config/aide/keys")
	c, res, _ = c.Update(tea.KeyPressMsg{Code: tea.KeyEnter}, state)
	if res.Submitted || res.Closed || !c.Active() {
		t.Fatalf("expected control-plane path blocked inline, got res=%+v active=%v", res, c.Active())
	}
	rendered := renderComposerPlain(c.RenderBlocks(theme, 76, 2))
	if !strings.Contains(rendered, "aide-control") {
		t.Fatalf("expected rendered inline error mentioning aide-control, got:\n%s", rendered)
	}

	// Verify NO_COLOR parity and bounded suggestion rows + single cursor.
	noColorBlocks := c.RenderBlocks(noColorTheme, 76, 2)
	var noColorRaw []string
	for _, b := range noColorBlocks {
		noColorRaw = append(noColorRaw, b.lines...)
	}
	noColorJoin := strings.Join(noColorRaw, "\n")
	sgrColorRE := regexp.MustCompile(`\x1b\[[0-9;]*(?:3[0-7]|4[0-7]|9[0-7]|10[0-7]|(?:38|48);[0-9;]+)m`)
	if sgrColorRE.MatchString(noColorJoin) {
		t.Fatalf("NO_COLOR RenderBlocks emitted SGR color codes:\n%q", noColorJoin)
	}
	if !strings.Contains(renderComposerPlain(noColorBlocks), "[Read & Write]") {
		t.Fatalf("expected [Read & Write] active bracket in NO_COLOR mode:\n%s", renderComposerPlain(noColorBlocks))
	}
	if strings.Count(renderComposerPlain(noColorBlocks), tui.CursorGlyph) > 1 {
		t.Fatalf("expected at most 1 cursor glyph in composer RenderBlocks:\n%s", renderComposerPlain(noColorBlocks))
	}

	// 4. Clear input to "" + Enter -> Closed=true, Submitted=false, Active()=false.
	for range 25 {
		c, _, _ = c.Update(tea.KeyPressMsg{Code: tea.KeyBackspace}, state)
	}
	if c.input.Value() != "" {
		t.Fatalf("expected empty input after backspaces, got %q", c.input.Value())
	}
	c, res, _ = c.Update(tea.KeyPressMsg{Code: tea.KeyEnter}, state)
	if !res.Closed || res.Submitted || c.Active() {
		t.Fatalf("blank Enter should close composer, got res=%+v active=%v", res, c.Active())
	}

	// 5. Two-step HandleEsc: interacted suggestions dismiss first, second HandleEsc closes.
	c.Open(state, ruleComposerSpec{
		ZonePrefix:         "rc-",
		Domain:             ruleDomainFolder,
		AllowedFolderPerms: []folderRulePerm{permReadOnly, permReadWrite},
		InitialFolderPerm:  permReadOnly,
	})
	c = typeComposerRunes(c, state, "~/")
	if !c.input.SuggestionsVisible() {
		t.Fatalf("expected visible suggestions for ~/")
	}
	// Verify maxSuggestRows bounding (0 vs 2).
	zeroPlain := renderComposerPlain(c.RenderBlocks(theme, 76, 0))
	if strings.Contains(zeroPlain, "alpha/") {
		t.Fatalf("maxSuggestRows=0 should hide suggestion rows:\n%s", zeroPlain)
	}
	if !c.HandleEsc() || !c.Active() || c.input.SuggestionsVisible() {
		t.Fatalf("1st HandleEsc should hide suggestions and keep composer active")
	}
	if !c.HandleEsc() || c.Active() {
		t.Fatalf("2nd HandleEsc should close composer")
	}

	// 6. Edit mode: pre-filled value, submitting replacement returns Submitted=true, Closed=true, IsEdit=true.
	c.Open(state, ruleComposerSpec{
		ZonePrefix:         "rc-",
		Domain:             ruleDomainFolder,
		AllowedFolderPerms: []folderRulePerm{permReadOnly, permReadWrite, permBlocked},
		InitialFolderPerm:  permReadOnly,
		IsEdit:             true,
		InitialValue:       "~/old-dir",
		ExcludeSelf:        "~/old-dir",
	})
	if c.input.Value() != "~/old-dir" {
		t.Fatalf("edit InitialValue = %q, want ~/old-dir", c.input.Value())
	}
	for range len("~/old-dir") {
		c, _, _ = c.Update(tea.KeyPressMsg{Code: tea.KeyBackspace}, state)
	}
	c = typeComposerRunes(c, state, "~/new-dir")
	c, res, _ = c.Update(tea.KeyPressMsg{Code: tea.KeyEnter}, state)
	if !res.Submitted || !res.Closed || !res.IsEdit || res.Value != "~/new-dir" || res.MissingOnDisk || c.Active() {
		t.Fatalf("edit submit = %+v active=%v, want Submitted=true Closed=true IsEdit=true MissingOnDisk=false active=false", res, c.Active())
	}
}

func TestInlineRuleComposer_EnvMouseModeSwitchAndExcludeSelf(t *testing.T) {
	home, configDir, _ := setupRuleComposerTestConfig(t)
	state := newDashboardState(Config{
		ConfigDir: configDir,
		CWD:       home,
		HomeDir:   home,
	})
	tui.EnsureZoneManager()
	useColor := false
	theme := tui.NewTheme(tui.ThemeOptions{NoColor: &useColor})

	c := newInlineRuleComposer(theme)
	c.Open(state, ruleComposerSpec{
		ZonePrefix:           "envrc-",
		Domain:               ruleDomainEnv,
		AllowedEnvPolarities: []RulePolarity{PolarityAllow, PolarityBlock},
		InitialEnvPolarity:   PolarityAllow,
	})

	// Pinned and never_allow_env blocked on PolarityAllow.
	c = typeComposerRunes(c, state, "CORP_SECRET_TOKEN")
	var res ruleComposerResult
	c, res, _ = c.Update(tea.KeyPressMsg{Code: tea.KeyEnter}, state)
	if res.Submitted || !c.Active() || !strings.Contains(c.input.Error(), "Always Blocked") {
		t.Fatalf("expected Always Blocked conflict on PolarityAllow, got res=%+v err=%q", res, c.input.Error())
	}

	// Scan rendered mode pills and click mode-1 ("Block").
	blocks := c.RenderBlocks(theme, 80, 3)
	var rawLines []string
	for _, b := range blocks {
		rawLines = append(rawLines, b.lines...)
	}
	scanned := zone.Scan(strings.Join(rawLines, "\n"))
	WaitZoneForTest(t, "envrc-mode-1")
	z := zone.Get("envrc-mode-1")
	_ = scanned
	c, _, _ = c.Update(tea.MouseClickMsg{X: z.StartX, Y: z.StartY, Button: tea.MouseLeft}, state)
	if c.envPolarity != PolarityBlock {
		t.Fatalf("clicking envrc-mode-1 gave polarity=%v, want PolarityBlock", c.envPolarity)
	}

	// Submitting on PolarityBlock succeeds and stays open in rapid-add.
	c, res, _ = c.Update(tea.KeyPressMsg{Code: tea.KeyEnter}, state)
	if !res.Submitted || res.Closed || res.Domain != ruleDomainEnv || res.EnvPolarity != PolarityBlock || res.Value != "CORP_SECRET_TOKEN" {
		t.Fatalf("env block rapid-add result = %+v", res)
	}
	c.Close()
	if c.Active() {
		t.Fatal("expected composer inactive after Close()")
	}

	// ExcludeSelf avoids self-conflict when editing in place.
	c.Open(state, ruleComposerSpec{
		ZonePrefix:           "envrc-",
		Domain:               ruleDomainEnv,
		AllowedEnvPolarities: []RulePolarity{PolarityAllow},
		InitialEnvPolarity:   PolarityAllow,
		IsEdit:               true,
		InitialValue:         "CORP_SECRET_*",
		ExcludeSelf:          "CORP_SECRET_*",
	})
	c, res, _ = c.Update(tea.KeyPressMsg{Code: tea.KeyEnter}, state)
	if !res.Submitted || !res.Closed || res.Value != "CORP_SECRET_*" {
		t.Fatalf("ExcludeSelf edit submit = %+v, want Submitted=true Closed=true", res)
	}
}

func TestAccessUndo_PreservedOnReadOnlyAndFailedMutation(t *testing.T) {
	t.Parallel()

	home, configDir, deps := setupRuleComposerTestConfig(t)

	// 1. Pressing 'C' on Access & Isolation in read-only mode must not populate undoDescription or show [Undo (u)].
	roModel := NewModel(Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		InitialRoute: RouteProfileAccess,
		Deps:         deps,
	})
	roCfg := roModel.state.draftConfig().Clone()
	roCfg.LegacyMonolithic = true
	roModel.state.stage = newConfigStage(roCfg, configDir)
	roModel.state.syncCfgFromStage()
	_ = roModel.syncAllViews()

	next, _ := roModel.Update(tea.KeyPressMsg{Code: 'C', Text: "C"})
	roAfter, ok := next.(Model)
	if !ok {
		t.Fatalf("unexpected model type %T", next)
	}
	if got := roAfter.state.undoDescription(); got != "" {
		t.Fatalf("read-only C toggle populated undoDescription = %q, want empty", got)
	}
	if roAfter.access.errMsg == "" {
		t.Fatalf("expected read-only error message on C toggle")
	}
	if strings.Contains(roAfter.View().Content, "[Undo (u)]") {
		t.Fatalf("unexpected [Undo (u)] rendered after refused read-only C toggle")
	}

	// 2. When a valid undo entry already exists, failed mutations must not overwrite undoDescription or undoCfg.
	m := NewModel(Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		InitialRoute: RouteProfileAccess,
		Deps:         deps,
	})
	m.access.applyComposerResult("default", ruleComposerResult{
		Submitted:  true,
		Closed:     true,
		Value:      "~/existing-before-failure",
		Domain:     ruleDomainFolder,
		FolderPerm: permReadOnly,
	})
	wantUndo := m.state.undoDescription()
	if wantUndo == "" {
		t.Fatalf("expected valid undo entry after adding rule")
	}

	// Simulate in-flight save lock so mutateStage returns an error across Access/Blocked/Presets & withUndo.
	m.state.activeCommit = &commitSession{}
	m.access.toggleCleanEnvPosture("default")
	if m.access.errMsg == "" {
		t.Fatalf("expected error from toggleCleanEnvPosture while save is locked")
	}
	if got := m.state.undoDescription(); got != wantUndo {
		t.Fatalf("failed toggleCleanEnvPosture overwrote undoDescription: got %q, want %q", got, wantUndo)
	}
	_, _, errMsg, _, _ := m.access.panel.applyComposerResult(ruleComposerResult{
		Submitted:  true,
		Closed:     true,
		Value:      "~/should-not-overwrite",
		Domain:     ruleDomainFolder,
		FolderPerm: permReadOnly,
	}, "default", func(func(*config.SandboxPolicy) error) error {
		return errors.New("simulated mutate failure")
	})
	if errMsg == "" {
		t.Fatalf("expected simulated mutate failure error")
	}
	if got := m.state.undoDescription(); got != wantUndo {
		t.Fatalf("failed applyComposerResult overwrote undoDescription: got %q, want %q", got, wantUndo)
	}
	m.state.activeCommit = nil

	// Popping the preserved valid undo must still cleanly revert the earlier rule.
	if desc, err := m.state.popUndo(); err != nil || desc != wantUndo {
		t.Fatalf("popUndo() = (%q, %v), want (%q, nil)", desc, err, wantUndo)
	}
	if ctx := m.state.draftConfig().Contexts["default"]; ctx.Sandbox != nil && ctx.Sandbox.Inline != nil && len(ctx.Sandbox.Inline.ReadableExtra) > 0 {
		t.Fatalf("expected popUndo to revert earlier rule cleanly, got %+v", ctx.Sandbox.Inline.ReadableExtra)
	}
}

func TestReloadAll_ClearsWarnMsgAcrossViews(t *testing.T) {
	t.Parallel()

	home, configDir, deps := setupRuleComposerTestConfig(t)
	m := NewModel(Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		InitialRoute: RouteProfileAccess,
		Deps:         deps,
	})

	// Add a non-existent folder to populate access.warnMsg with "press u to undo if mistyped".
	m.access.applyComposerResult("default", ruleComposerResult{
		Submitted:     true,
		Closed:        true,
		Value:         "~/missing-warn-path",
		Domain:        ruleDomainFolder,
		FolderPerm:    permReadOnly,
		MissingOnDisk: true,
	})
	if !strings.Contains(m.access.warnMsg, "press u to undo") {
		t.Fatalf("expected access.warnMsg to contain undo hint, got %q", m.access.warnMsg)
	}
	m.blocked.warnMsg = "stale blocked warning"
	m.presets.warnMsg = "stale presets warning"

	_ = m.reloadAll("Saved configuration ✓")
	if m.access.warnMsg != "" || m.blocked.warnMsg != "" || m.presets.warnMsg != "" || m.tools.editor.warnMsg != "" {
		t.Fatalf("reloadAll left non-empty warnMsg: access=%q blocked=%q presets=%q editor=%q",
			m.access.warnMsg, m.blocked.warnMsg, m.presets.warnMsg, m.tools.editor.warnMsg)
	}
	if got := m.state.undoDescription(); got != "" {
		t.Fatalf("expected reloadAll to clear undoDescription, got %q", got)
	}
	if strings.Contains(m.View().Content, "press u to undo") {
		t.Fatalf("stale warn banner remained visible after reloadAll:\n%s", m.View().Content)
	}
}
