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
	"github.com/jskswamy/aide/internal/session"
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
		LookPath:           func(file string) (string, error) { return "/usr/bin/" + file, nil },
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

	// Mutate draft via withUndo, then popUndo restores prior draft.
	if err := m.state.withUndo("Removed ~/.old", func() error {
		return m.state.mutateStage(func(draft *config.Config) error {
			draft.NeverAllow = nil
			return nil
		})
	}); err != nil {
		t.Fatalf("withUndo/mutateStage failed: %v", err)
	}
	if got := m.state.undoDescription(); got != "Removed ~/.old" {
		t.Fatalf("undoDescription() = %q, want %q", got, "Removed ~/.old")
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
	if err := m.state.withUndo("Added ~/.extra", func() error {
		return m.state.mutateStage(func(draft *config.Config) error {
			draft.NeverAllow = append(draft.NeverAllow, "~/.extra")
			return nil
		})
	}); err != nil {
		t.Fatalf("withUndo/mutateStage failed: %v", err)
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
	if err := m.state.withUndo("Added ~/.profile-edit", func() error {
		return m.state.mutateStage(func(draft *config.Config) error {
			draft.NeverAllow = append(draft.NeverAllow, "~/.profile-edit")
			return nil
		})
	}); err != nil {
		t.Fatalf("withUndo/mutateStage failed: %v", err)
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
	roModel.state.stage = newConfigStage(roCfg, configDir)
	roModel.state.stage.readOnlyReason = "Configuration is read-only"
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

func TestToolEditorUndo_PreservedOnReadOnlyAndFailedMutation(t *testing.T) {
	t.Parallel()

	home, configDir, deps := setupRuleComposerTestConfig(t)
	sandboxYAML := strings.Join([]string{
		"capabilities:",
		"  corp-tool:",
		"    description: Corp tool",
		"    readable:",
		"      - ~/old-dir",
		"    env_allow:",
		"      - OLD_VAR",
		"  ssh:",
		"    description: Custom ssh desc",
		"    ports: [2222]",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(configDir, "sandbox.yaml"), []byte(sandboxYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Read-only mode refuses toolEditorModel mutations without populating undoDescription.
	roModel := NewModel(Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		InitialRoute: RouteProfileTools,
		Deps:         deps,
	})
	roCfg := roModel.state.draftConfig().Clone()
	roModel.state.stage = newConfigStage(roCfg, configDir)
	roModel.state.stage.readOnlyReason = "Configuration is read-only"
	roModel.state.syncCfgFromStage()
	_ = roModel.syncAllViews()
	roModel.tools.editor.OpenEdit("corp-tool", false, "default")
	if err := roModel.tools.editor.setEnabledOnProfile(true); err == nil {
		t.Fatal("expected read-only error from setEnabledOnProfile")
	}
	roModel.tools.editor.cycleSelectedFolderPerm()
	roModel.tools.editor.deleteSelectedRow()
	if got := roModel.state.undoDescription(); got != "" {
		t.Fatalf("read-only toolEditorModel populated undoDescription = %q, want empty", got)
	}

	// 2. Rename corp-tool -> corp-sdk so both undoDescription and undoPrevName are populated.
	m := NewModel(Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		InitialRoute: RouteProfileTools,
		Deps:         deps,
	})
	m.tools.editor.OpenEdit("corp-tool", false, "default")
	m.tools.editor.applyMetaSubmit("corp-sdk", "Renamed corp tool")
	wantUndo := "Updated metadata for corp-tool"
	if got := m.state.undoDescription(); got != wantUndo {
		t.Fatalf("undoDescription() = %q, want %q", got, wantUndo)
	}
	if m.tools.editor.undoPrevName != "corp-tool" {
		t.Fatalf("undoPrevName = %q, want %q", m.tools.editor.undoPrevName, "corp-tool")
	}

	// 3. Simulate save lock so mutateStage/mutateProfile fail across all mutation handlers.
	m.state.activeCommit = &commitSession{}
	checkPreserved := func(op string) {
		t.Helper()
		if m.state.undoDescription() != wantUndo {
			t.Fatalf("%s overwrote undoDescription: got %q, want %q", op, m.state.undoDescription(), wantUndo)
		}
		if m.tools.editor.undoPrevName != "corp-tool" {
			t.Fatalf("%s overwrote undoPrevName: got %q, want %q", op, m.tools.editor.undoPrevName, "corp-tool")
		}
	}

	if err := m.tools.editor.setEnabledOnProfile(true); err == nil {
		t.Fatal("expected setEnabledOnProfile failure under activeCommit")
	}
	checkPreserved("setEnabledOnProfile")

	if err := m.tools.editor.updateExtends("aws"); err == nil {
		t.Fatal("expected updateExtends failure under activeCommit")
	}
	checkPreserved("updateExtends")

	if err := m.tools.editor.updateCombines("docker"); err == nil {
		t.Fatal("expected updateCombines failure under activeCommit")
	}
	checkPreserved("updateCombines")

	if err := m.tools.editor.updatePorts("22, 2222"); err == nil {
		t.Fatal("expected updatePorts failure under activeCommit")
	}
	checkPreserved("updatePorts")

	m.tools.editor.applyMetaSubmit("corp-sdk-2", "Desc 2")
	if m.tools.editor.errMsg == "" {
		t.Fatal("expected applyMetaSubmit failure under activeCommit")
	}
	checkPreserved("applyMetaSubmit(custom)")

	m.tools.editor.applyFolderComposerSubmit(ruleComposerResult{
		Submitted:  true,
		Closed:     true,
		Value:      "~/new-dir",
		Domain:     ruleDomainFolder,
		FolderPerm: permReadOnly,
	})
	if m.tools.editor.errMsg == "" {
		t.Fatal("expected applyFolderComposerSubmit failure under activeCommit")
	}
	checkPreserved("applyFolderComposerSubmit")

	m.tools.editor.applyEnvComposerSubmit(ruleComposerResult{
		Submitted:   true,
		Closed:      true,
		Value:       "NEW_VAR",
		Domain:      ruleDomainEnv,
		EnvPolarity: PolarityAllow,
	})
	if m.tools.editor.errMsg == "" {
		t.Fatal("expected applyEnvComposerSubmit failure under activeCommit")
	}
	checkPreserved("applyEnvComposerSubmit")

	m.tools.editor.errMsg = ""
	m.tools.editor.tab = toolTabFolders
	m.tools.editor.cycleSelectedFolderPerm()
	if m.tools.editor.errMsg == "" {
		t.Fatal("expected cycleSelectedFolderPerm failure under activeCommit")
	}
	checkPreserved("cycleSelectedFolderPerm")

	m.tools.editor.errMsg = ""
	m.tools.editor.deleteSelectedRow()
	if m.tools.editor.errMsg == "" {
		t.Fatal("expected deleteSelectedRow(folder) failure under activeCommit")
	}
	checkPreserved("deleteSelectedRow(folder)")

	m.tools.editor.errMsg = ""
	m.tools.editor.tab = toolTabEnv
	m.tools.editor.deleteSelectedRow()
	if m.tools.editor.errMsg == "" {
		t.Fatal("expected deleteSelectedRow(env) failure under activeCommit")
	}
	checkPreserved("deleteSelectedRow(env)")

	// Unlock and verify preserved undo + undoPrevName cleanly reverts corp-sdk -> corp-tool.
	m.state.activeCommit = nil
	m.tools.editor.performUndo()
	if m.tools.editor.toolName != "corp-tool" || m.tools.editor.origName != "corp-tool" {
		t.Fatalf("after performUndo: toolName=%q origName=%q, want corp-tool", m.tools.editor.toolName, m.tools.editor.origName)
	}
	if _, ok := m.state.draftConfig().Capabilities["corp-tool"]; !ok {
		t.Fatalf("expected corp-tool restored in Capabilities, got %+v", m.state.draftConfig().Capabilities)
	}

	// 4. Built-in description override and resetBuiltinOverrides also preserve prior undo on failure.
	m.tools.editor.OpenEdit("ssh", true, "default")
	m.tools.editor.applyMetaSubmit("", "First override")
	wantBuiltinUndo := "Updated description for ssh"
	if got := m.state.undoDescription(); got != wantBuiltinUndo {
		t.Fatalf("built-in undoDescription = %q, want %q", got, wantBuiltinUndo)
	}
	m.state.activeCommit = &commitSession{}
	m.tools.editor.applyMetaSubmit("", "Second override")
	if m.tools.editor.errMsg == "" || m.state.undoDescription() != wantBuiltinUndo {
		t.Fatalf("failed built-in applyMetaSubmit: err=%q undo=%q, want %q", m.tools.editor.errMsg, m.state.undoDescription(), wantBuiltinUndo)
	}
	m.tools.editor.errMsg = ""
	m.tools.editor.resetBuiltinOverrides()
	if m.tools.editor.errMsg == "" || m.state.undoDescription() != wantBuiltinUndo {
		t.Fatalf("failed resetBuiltinOverrides: err=%q undo=%q, want %q", m.tools.editor.errMsg, m.state.undoDescription(), wantBuiltinUndo)
	}
	m.state.activeCommit = nil
}

func TestToolEditor_CustomFolderBucketIDsAndDuplicatePath(t *testing.T) {
	t.Parallel()

	home, configDir, deps := setupRuleComposerTestConfig(t)
	sandboxYAML := strings.Join([]string{
		"capabilities:",
		"  dup-tool:",
		"    description: Duplicate path buckets",
		"    readable:",
		"      - ~/alpha",
		"      - ~/shared-dup",
		"    writable:",
		"      - ~/shared-dup",
		"    deny:",
		"      - ~/blocked-only",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(configDir, "sandbox.yaml"), []byte(sandboxYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	m := NewModel(Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		InitialRoute: RouteProfileTools,
		Deps:         deps,
	})
	m.tools.editor.OpenEdit("dup-tool", false, "default")

	items := m.tools.editor.folderList.Items()
	gotIDs := make([]string, len(items))
	for i, it := range items {
		gotIDs[i] = it.ID
	}
	wantIDs := []string{
		"custom:ro:~/alpha",
		"custom:ro:~/shared-dup",
		"custom:rw:~/shared-dup",
		"custom:deny:~/blocked-only",
	}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("folderList IDs = %v, want %v", gotIDs, wantIDs)
	}

	// Select the RW duplicate row and cycle Space -> BLOCKED; selection must stay on custom:deny:~/shared-dup, not jump to custom:ro:~/shared-dup.
	if !m.tools.editor.folderList.SelectByID("custom:rw:~/shared-dup") {
		t.Fatal("failed to select custom:rw:~/shared-dup")
	}
	m.tools.editor.cycleSelectedFolderPerm()
	sel, ok := m.tools.editor.folderList.SelectedItem()
	if !ok || sel.ID != "custom:deny:~/shared-dup" {
		t.Fatalf("after cycling duplicate RW row: selected=%+v (ok=%v), want ID custom:deny:~/shared-dup", sel, ok)
	}

	// Cycling ~/alpha across RO -> RW -> BLOCKED -> RO preserves selection on ~/alpha even when ~/shared-dup precedes it in Writable/Deny.
	if !m.tools.editor.folderList.SelectByID("custom:ro:~/alpha") {
		t.Fatal("failed to select custom:ro:~/alpha")
	}
	for _, wantID := range []string{"custom:rw:~/alpha", "custom:deny:~/alpha", "custom:ro:~/alpha"} {
		m.tools.editor.cycleSelectedFolderPerm()
		curSel, ok := m.tools.editor.folderList.SelectedItem()
		if !ok || curSel.ID != wantID {
			t.Fatalf("cycling ~/alpha: selected=%+v (ok=%v), want ID %s", curSel, ok, wantID)
		}
	}
}

func TestUndoCleared_CommandPaletteDiscardAndPresetCreateRename(t *testing.T) {
	t.Parallel()

	home, configDir, deps := setupRuleComposerTestConfig(t)
	sandboxYAML := strings.Join([]string{
		"never_allow:",
		"  - ~/.old",
		"sandboxes:",
		"  strict:",
		"    readable_extra:",
		"      - ~/old-dir",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(configDir, "sandbox.yaml"), []byte(sandboxYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Command Palette act:discard clears stale undo and transient banners.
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
		Submitted:     true,
		Closed:        true,
		Value:         "~/missing-staged-dir",
		Domain:        ruleDomainFolder,
		FolderPerm:    permReadOnly,
		MissingOnDisk: true,
	})
	if m.state.undoDescription() == "" || !m.isStageDirty() || m.access.warnMsg == "" {
		t.Fatalf("expected dirty stage, undo entry, and warnMsg before act:discard")
	}
	nextTM, _ := m.runPaletteItem(paletteCmd{id: "act:discard", label: "Discard Unsaved Changes"})
	m = mustModalModel(t, nextTM)
	if m.isStageDirty() {
		t.Fatal("expected clean stage after act:discard")
	}
	if got := m.state.undoDescription(); got != "" {
		t.Fatalf("act:discard left stale undoDescription = %q", got)
	}
	if m.access.warnMsg != "" {
		t.Fatalf("act:discard left stale access.warnMsg = %q", m.access.warnMsg)
	}
	if m.toast != "Discarded staged changes" {
		t.Fatalf("act:discard toast = %q, want %q", m.toast, "Discarded staged changes")
	}
	// Pressing 'u' after discard must be a no-op.
	uTM, _ := m.Update(tea.KeyPressMsg{Code: 'u', Text: "u"})
	m = mustModalModel(t, uTM)
	if m.isStageDirty() {
		t.Fatal("pressing u after act:discard resurrected discarded changes")
	}

	// 2. modalNewPreset create clears stale pre-modal rule undo so 'u' cannot wipe the new preset.
	_ = m.activateRoute(RouteSharedPresets, true)
	m.presets.focusRight = true
	m.presets.SelectPreset("strict")
	if !m.presets.panel.folderList.SelectByID("ro:~/old-dir") {
		t.Fatal("expected ro:~/old-dir in strict preset")
	}
	m.presets.removeSelectedRule()
	if m.state.undoDescription() == "" {
		t.Fatal("expected undo entry after removing ~/old-dir from strict")
	}
	m.presets.focusRight = false
	m.openNewPresetModal(openNewPresetModalMsg{})
	for _, r := range "fresh-preset" {
		tm, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = mustModalModel(t, tm)
	}
	tm, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = mustModalModel(t, tm)
	if got := m.state.undoDescription(); got != "" {
		t.Fatalf("modalNewPreset create left stale undoDescription = %q", got)
	}
	if _, ok := m.state.draftConfig().Sandboxes["fresh-preset"]; !ok {
		t.Fatalf("expected fresh-preset in Sandboxes")
	}
	// Pressing 'u' on Isolation Presets must NOT wipe out fresh-preset.
	uTM, _ = m.Update(tea.KeyPressMsg{Code: 'u', Text: "u"})
	m = mustModalModel(t, uTM)
	if _, ok := m.state.draftConfig().Sandboxes["fresh-preset"]; !ok {
		t.Fatal("pressing u after creating preset wiped out fresh-preset via stale undo")
	}

	// 3. modalNewPreset rename clears stale pre-modal undo so 'u' cannot revert/wipe the renamed preset.
	m.presets.SelectPreset("strict")
	m.presets.focusRight = true
	m.presets.applyComposerResult(ruleComposerResult{
		Submitted:  true,
		Closed:     true,
		Value:      "~/new-dir",
		Domain:     ruleDomainFolder,
		FolderPerm: permReadOnly,
	})
	if m.state.undoDescription() == "" {
		t.Fatal("expected undo entry before preset rename")
	}
	m.presets.focusRight = false
	m.openNewPresetModal(openNewPresetModalMsg{renameTarget: "strict"})
	for range len("strict") {
		tm, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
		m = mustModalModel(t, tm)
	}
	for _, r := range "strict-v2" {
		tm, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = mustModalModel(t, tm)
	}
	tm, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = mustModalModel(t, tm)
	if got := m.state.undoDescription(); got != "" {
		t.Fatalf("modalNewPreset rename left stale undoDescription = %q", got)
	}
	if _, ok := m.state.draftConfig().Sandboxes["strict-v2"]; !ok {
		t.Fatal("expected strict-v2 in Sandboxes")
	}
	uTM, _ = m.Update(tea.KeyPressMsg{Code: 'u', Text: "u"})
	m = mustModalModel(t, uTM)
	if _, ok := m.state.draftConfig().Sandboxes["strict-v2"]; !ok {
		t.Fatal("pressing u after renaming preset reverted strict-v2 via stale undo")
	}

	// 4. Failed modalNewPreset (under activeCommit) preserves any valid prior undo.
	m.presets.SelectPreset("strict-v2")
	m.presets.focusRight = true
	m.presets.applyComposerResult(ruleComposerResult{
		Submitted:  true,
		Closed:     true,
		Value:      "~/delta",
		Domain:     ruleDomainFolder,
		FolderPerm: permReadOnly,
	})
	wantUndoBeforeModalFail := m.state.undoDescription()
	if wantUndoBeforeModalFail == "" {
		t.Fatal("expected undo entry before failed modalNewPreset")
	}
	m.presets.focusRight = false
	m.openNewPresetModal(openNewPresetModalMsg{})
	for _, r := range "blocked-preset" {
		tm, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = mustModalModel(t, tm)
	}
	m.state.activeCommit = &commitSession{}
	tm, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = mustModalModel(t, tm)
	m.state.activeCommit = nil
	if m.modalErr == "" || m.state.undoDescription() != wantUndoBeforeModalFail {
		t.Fatalf("failed modalNewPreset: modalErr=%q undo=%q, want %q", m.modalErr, m.state.undoDescription(), wantUndoBeforeModalFail)
	}
}

func TestInlineRuleComposer_StatusBadgeMemoizedAcrossRepaints(t *testing.T) {
	t.Parallel()

	home, configDir, _ := setupRuleComposerTestConfig(t)
	memoDir := filepath.Join(home, "memo-ephemeral")
	if err := os.MkdirAll(memoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	state := newDashboardState(Config{
		ConfigDir: configDir,
		CWD:       home,
		HomeDir:   home,
	})
	useColor := false
	theme := tui.NewTheme(tui.ThemeOptions{NoColor: &useColor})

	c := newInlineRuleComposer(theme)
	c.Open(state, ruleComposerSpec{
		ZonePrefix:         "rc-",
		Domain:             ruleDomainFolder,
		AllowedFolderPerms: []folderRulePerm{permReadOnly, permReadWrite},
		InitialFolderPerm:  permReadOnly,
	})
	c = typeComposerRunes(c, state, "~/memo-ephemeral")
	if plain := renderComposerPlain(c.RenderBlocks(theme, 80, 3)); !strings.Contains(plain, "[✓ exists]") {
		t.Fatalf("expected [✓ exists] after typing existing directory:\n%s", plain)
	}

	// Remove directory from disk behind composer's back; non-input updates and RenderBlocks must use cached badge without os.Stat.
	if err := os.RemoveAll(memoDir); err != nil {
		t.Fatal(err)
	}
	c, _, _ = c.Update(struct{}{}, state)
	if plain := renderComposerPlain(c.RenderBlocks(theme, 80, 3)); !strings.Contains(plain, "[✓ exists]") {
		t.Fatalf("RenderBlocks/non-input Update re-statted disk instead of using memoized badge:\n%s", plain)
	}

	// Mode cycle refreshes memoized badge to reflect current disk state [! not found].
	c, _, _ = c.Update(tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl}, state)
	if plain := renderComposerPlain(c.RenderBlocks(theme, 80, 3)); !strings.Contains(plain, "[! not found]") {
		t.Fatalf("expected mode change to refresh status badge to [! not found]:\n%s", plain)
	}

	// Recreating directory and editing input value refreshes memoized badge back to [✓ exists].
	if err := os.MkdirAll(memoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	c = typeComposerRunes(c, state, "/")
	if plain := renderComposerPlain(c.RenderBlocks(theme, 80, 3)); !strings.Contains(plain, "[✓ exists]") {
		t.Fatalf("expected value change to refresh status badge to [✓ exists]:\n%s", plain)
	}

	c.Close()
	if c.cachedStatusBadge != "" {
		t.Fatalf("expected Close() to clear cachedStatusBadge, got %q", c.cachedStatusBadge)
	}
}

func TestInlineRuleComposer_NormalizesDollarHomeOnSubmit(t *testing.T) {
	t.Parallel()

	home, configDir, _ := setupRuleComposerTestConfig(t)
	if err := os.MkdirAll(filepath.Join(home, "work"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".kube", "prod-config"), 0o755); err != nil {
		t.Fatal(err)
	}
	state := newDashboardState(Config{
		ConfigDir: configDir,
		CWD:       home,
		HomeDir:   home,
	})
	useColor := false
	theme := tui.NewTheme(tui.ThemeOptions{NoColor: &useColor})

	cases := []struct {
		name string
		raw  string
		want string
	}{
		{name: "dollar HOME subpath", raw: "$HOME/.kube/prod-config", want: "~/.kube/prod-config"},
		{name: "braced HOME subpath", raw: "${HOME}/work", want: "~/work"},
	}

	for _, tc := range cases {
		c := newInlineRuleComposer(theme)
		c.Open(state, ruleComposerSpec{
			ZonePrefix:         "rc-",
			Domain:             ruleDomainFolder,
			AllowedFolderPerms: []folderRulePerm{permReadOnly, permReadWrite, permBlocked},
			InitialFolderPerm:  permBlocked,
		})
		c = typeComposerRunes(c, state, tc.raw)
		var res ruleComposerResult
		c, res, _ = c.Update(tea.KeyPressMsg{Code: tea.KeyEnter}, state)
		if !res.Submitted {
			t.Fatalf("%s: expected submission for %q (err=%q)", tc.name, tc.raw, c.input.Error())
		}
		if res.Value != tc.want {
			t.Fatalf("%s: submitted Value = %q, want %q", tc.name, res.Value, tc.want)
		}
	}

	for _, bare := range []struct {
		raw  string
		want string
	}{
		{"$HOME", "~"},
		{"${HOME}", "~"},
		{"$HOME/", "~/"},
		{"${HOME}/", "~/"},
	} {
		if got := normalizeDollarHomePrefix(bare.raw); got != bare.want {
			t.Fatalf("normalizeDollarHomePrefix(%q) = %q, want %q", bare.raw, got, bare.want)
		}
	}

	// Control-plane $HOME path must still be rejected on Allow.
	c := newInlineRuleComposer(theme)
	c.Open(state, ruleComposerSpec{
		ZonePrefix:         "rc-",
		Domain:             ruleDomainFolder,
		AllowedFolderPerms: []folderRulePerm{permReadOnly, permReadWrite},
		InitialFolderPerm:  permReadWrite,
	})
	c = typeComposerRunes(c, state, "$HOME/.config/aide")
	var res ruleComposerResult
	c, res, _ = c.Update(tea.KeyPressMsg{Code: tea.KeyEnter}, state)
	if res.Submitted || c.input.Error() == "" {
		t.Fatalf("expected Allow $HOME/.config/aide to be blocked, got submitted=%v err=%q", res.Submitted, c.input.Error())
	}
}

func TestSwitchProfileDeleteAndSetDefault_ClearUndo(t *testing.T) {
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

	// Record an undoable rule mutation on Access, then delete "work" via Switch Profile (p -> j -> D -> y).
	m.access.applyComposerResult("default", ruleComposerResult{
		Submitted:  true,
		Closed:     true,
		Value:      "~/alpha",
		Domain:     ruleDomainFolder,
		FolderPerm: permReadOnly,
	})
	if m.state.undoDescription() == "" {
		t.Fatal("expected undoDescription before Switch Profile delete")
	}
	m.openProfileSwitcher()
	// Select "work" (sorted: "default", "work").
	tm, _ := m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	m = mustModalModel(t, tm)
	tm, _ = m.Update(tea.KeyPressMsg{Code: 'D', Text: "D"})
	m = mustModalModel(t, tm)
	tm, _ = m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	m = mustModalModel(t, tm)

	if _, exists := m.state.draftConfig().Contexts["work"]; exists {
		t.Fatal("expected work profile to be deleted")
	}
	if got := m.state.undoDescription(); got != "" {
		t.Fatalf("profile delete left stale undoDescription = %q", got)
	}
	if m.access.infoMsg != "" || m.access.warnMsg != "" || m.access.errMsg != "" {
		t.Fatalf("profile delete left stale canvas banners: info=%q warn=%q err=%q", m.access.infoMsg, m.access.warnMsg, m.access.errMsg)
	}
	// Pressing 'u' must be a no-op and must NOT resurrect deleted "work" profile.
	tm, _ = m.Update(tea.KeyPressMsg{Code: 'u', Text: "u"})
	m = mustModalModel(t, tm)
	if _, exists := m.state.draftConfig().Contexts["work"]; exists {
		t.Fatal("pressing u after profile delete resurrected deleted profile via stale undo")
	}

	// Re-create "staging" profile, record undo, then set "staging" as default in Switch Profile ('s').
	if err := m.state.mutateStage(func(draft *config.Config) error {
		draft.Contexts["staging"] = config.Context{Agent: "claude"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_ = m.syncAllViews()
	m.access.applyComposerResult("default", ruleComposerResult{
		Submitted:  true,
		Closed:     true,
		Value:      "~/beta",
		Domain:     ruleDomainFolder,
		FolderPerm: permReadOnly,
	})
	if m.state.undoDescription() == "" {
		t.Fatal("expected undoDescription before setDefaultFromSwitcher")
	}
	m.openProfileSwitcher()
	// Sorted contexts: "default", "staging" -> 'j' selects "staging", 's' sets default.
	tm, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	m = mustModalModel(t, tm)
	tm, _ = m.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
	m = mustModalModel(t, tm)
	tm, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	m = mustModalModel(t, tm)

	if m.state.draftConfig().DefaultContext != "staging" {
		t.Fatalf("DefaultContext = %q, want staging", m.state.draftConfig().DefaultContext)
	}
	if got := m.state.undoDescription(); got != "" {
		t.Fatalf("setDefaultFromSwitcher left stale undoDescription = %q", got)
	}
	tm, _ = m.Update(tea.KeyPressMsg{Code: 'u', Text: "u"})
	m = mustModalModel(t, tm)
	if m.state.draftConfig().DefaultContext != "staging" {
		t.Fatalf("pressing u after setDefaultFromSwitcher reverted DefaultContext to %q", m.state.draftConfig().DefaultContext)
	}
}

func TestReviewDiscard_ClearsTransientUndoBanner(t *testing.T) {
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
	m.focus = FocusCanvas
	m.access.applyComposerResult("default", ruleComposerResult{
		Submitted:     true,
		Closed:        true,
		Value:         "~/missing-staged-dir",
		Domain:        ruleDomainFolder,
		FolderPerm:    permReadOnly,
		MissingOnDisk: true,
	})
	if !strings.Contains(m.access.warnMsg, "press u to undo") {
		t.Fatalf("expected 'press u to undo' banner before discard, got warn=%q info=%q", m.access.warnMsg, m.access.infoMsg)
	}

	// Open Review & Save ('w'), trigger Discard ('X'), confirm ('y').
	tm, _ := m.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
	m = mustModalModel(t, tm)
	tm, _ = m.Update(tea.KeyPressMsg{Code: 'X', Text: "X"})
	m = mustModalModel(t, tm)
	tm, _ = m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	m = mustModalModel(t, tm)

	if m.isStageDirty() {
		t.Fatal("expected clean stage after w -> X -> y discard")
	}
	if m.access.infoMsg != "" || m.access.warnMsg != "" || m.access.errMsg != "" {
		t.Fatalf("expected transient banners cleared after discard, got info=%q warn=%q err=%q",
			m.access.infoMsg, m.access.warnMsg, m.access.errMsg)
	}
	if strings.Contains(m.View().Content, "press u to undo") {
		t.Fatalf("stale 'press u to undo' banner remained visible after discard:\n%s", m.View().Content)
	}
}

func TestViewMethods_UseCachedChecksWithoutDiskIO(t *testing.T) {
	t.Parallel()

	home, configDir, deps := setupRuleComposerTestConfig(t)
	m := NewModel(Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		InitialRoute: RouteProfileOverview,
		Deps:         deps,
	})

	// 1. Overview & sidebarBadge read cached issues without calling Stage.Validate/LookPath inside View().
	m.overview.cachedIssues = []profileHealthIssue{{msg: "cached sentinel issue", fixRoute: RouteSystemHealth}}
	m.overview.cachedProfile = "default"
	m.overview.cachedKeyStates = map[string]providerKeyStatus{"corp": keyStateSaved}
	if got := m.sidebarBadge(m.state.draftConfig(), RouteSystemHealth); got != "!1" {
		t.Fatalf("sidebarBadge(RouteSystemHealth) = %q, want !1 from cache", got)
	}
	if ovrView := m.overview.View(100, 30, "default", nil); !strings.Contains(ovrView, "cached sentinel issue") {
		t.Fatalf("overview.View did not read cachedIssues:\n%s", ovrView)
	}
	// SyncWithDoctor refreshes cache cleanly from live state + doctor report.
	docRep := doctor.NewReport("test", nil, []doctor.Finding{{
		ID:      "config.unknown-agent",
		Profile: "default",
		Message: "synced doctor finding",
	}})
	m.health.docLoaded = true
	m.health.report = docRep
	tm, _ := m.Update(doctorLoadedMsg{report: docRep})
	m = mustModalModel(t, tm)
	if ovrView := m.overview.View(100, 30, "default", &docRep); !strings.Contains(ovrView, "synced doctor finding") {
		t.Fatalf("doctorLoadedMsg did not refresh cached overview issues:\n%s", ovrView)
	}

	// 2. providersModel.View reads cached keyStates map rather than secrets.KeyNames on disk.
	if err := m.state.mutateProfile("default", func(c *config.Context) error {
		c.Gateways = map[string]config.GatewayConfig{
			"corp": {
				URL:   "https://api.example.com/v1",
				API:   "openai-chat",
				Store: "default",
				Key:   "CORP_API_KEY",
			},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m.providers.SyncFromState("default")
	m.providers.keyStates["corp"] = keyStateSaved
	if pv := m.providers.View(100, 30, "default"); !strings.Contains(pv, "Update Key") {
		t.Fatalf("providersModel.View did not read cached keyStates:\n%s", pv)
	}

	// 3. accessModel.View reads cachedLandlockOverlaps rather than calling PolicyFromConfig per frame,
	// summarizes long overlap lists on 80x24, and yields vertical space while the inline composer is open on 80x24.
	m.access.SyncFromState("default")
	m.access.cachedLandlockOverlaps = []string{
		"~/overlap-1", "~/overlap-2", "~/overlap-3", "~/overlap-4",
		"~/overlap-5", "~/overlap-6", "~/overlap-7", "~/overlap-8",
	}
	if av := m.access.View(100, 30, "default"); !strings.Contains(av, "~/overlap-8") {
		t.Fatalf("accessModel.View(100,30) did not render full cachedLandlockOverlaps:\n%s", av)
	}
	if avCompact := m.access.View(76, 20, "default"); !strings.Contains(avCompact, "(+6 more)") {
		t.Fatalf("accessModel.View(76,20) should summarize long Landlock overlaps:\n%s", avCompact)
	}
	m.access, _ = m.access.openAddComposerForActive("default", PolarityAllow)
	m.access.panel.composer = typeComposerRunes(m.access.panel.composer, m.state, "~/")
	avComp80x24 := m.access.View(76, 20, "default")
	if !strings.Contains(avComp80x24, "alpha") || !strings.Contains(avComp80x24, "▎ Folder Rules") {
		t.Fatalf("80x24 access composer with Landlock overlaps must keep directory suggestions and Folder Rules visible:\n%s", avComp80x24)
	}
}

func TestAccessSpaceToggle_RejectsAideControlWriteAndSkipsUndo(t *testing.T) {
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
	m.activeProfile = "default"
	m.syncAllViews()

	// Add ~/.config/aide as Read-Only in Access & Isolation, clear undo from the add,
	// close the composer, then press Space to try flipping it to Read & Write.
	var tm tea.Model = m
	tm, _ = tm.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	m = mustModalModel(t, tm)
	for _, r := range "~/.config/aide" {
		tm, _ = m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
		m = mustModalModel(t, tm)
	}
	tm, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = mustModalModel(t, tm)
	tm, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEsc}) // close composer
	m = mustModalModel(t, tm)
	m.state.clearUndo()

	tm, _ = m.Update(tea.KeyPressMsg{Code: ' ', Text: " "})
	m = mustModalModel(t, tm)

	if !strings.Contains(m.access.errMsg, "aide-control") {
		t.Fatalf("expected inline aide-control error on Space toggle, got errMsg=%q", m.access.errMsg)
	}
	if gotUndo := m.state.undoDescription(); gotUndo != "" {
		t.Fatalf("expected no undo recorded on rejected Space toggle, got %q", gotUndo)
	}
	sp := m.state.draftConfig().Contexts["default"].Sandbox.Inline
	if slices.Contains(sp.WritableExtra, "~/.config/aide") || !slices.Contains(sp.ReadableExtra, "~/.config/aide") {
		t.Fatalf("rejected Space toggle mutated sandbox buckets: ro=%v rw=%v", sp.ReadableExtra, sp.WritableExtra)
	}

	// Same guard applies in Isolation Presets via shared policyPanel.toggleSelectedFolder.
	if err := m.state.mutateStage(func(draft *config.Config) error {
		if draft.Sandboxes == nil {
			draft.Sandboxes = map[string]config.SandboxPolicy{}
		}
		draft.Sandboxes["strict"] = config.SandboxPolicy{ReadableExtra: []string{"~/.config/aide"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m.state.clearUndo()
	tm, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	m = mustModalModel(t, tm)
	for range 2 {
		tm, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
		m = mustModalModel(t, tm)
	}
	if m.ActiveRoute() != RouteSharedPresets {
		t.Fatalf("expected RouteSharedPresets, got %s", m.ActiveRoute())
	}
	tm, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // enter RouteSharedPresets canvas
	m = mustModalModel(t, tm)
	tm, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // focus right panel (Folders)
	m = mustModalModel(t, tm)
	m.presets.panel.selectRuleByValue(ruleDomainFolder, PolarityAllow, false, "~/.config/aide")
	tm, _ = m.Update(tea.KeyPressMsg{Code: ' ', Text: " "})
	m = mustModalModel(t, tm)
	if !strings.Contains(m.presets.errMsg, "aide-control") {
		t.Fatalf("expected inline aide-control error on Isolation Presets Space toggle, got errMsg=%q", m.presets.errMsg)
	}
	if gotUndo := m.state.undoDescription(); gotUndo != "" {
		t.Fatalf("expected no undo recorded on rejected Isolation Presets Space toggle, got %q", gotUndo)
	}
}

func TestValidateComposerFolderRule_BlocksAncestorsAndEnvScrubOverlap(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")
	if err := os.MkdirAll(filepath.Join(cfgDir, "secrets"), 0o755); err != nil {
		t.Fatal(err)
	}
	vars := session.PathVars{Home: home, ConfigDir: cfgDir, ProjectRoot: home}
	src := PathSegmentSource{
		Polarity:    PolarityAllow,
		Write:       false,
		HomeDir:     home,
		CWD:         home,
		ConfigDir:   cfgDir,
		ProjectRoot: home,
	}

	// Finding 5: Enter submission on "~/" or "~/.config/" must remain blocked by CheckControlPlanePath.
	for _, anc := range []string{"~/", "~/.config/"} {
		err := validateComposerFolderRule(src, anc, PolarityAllow, home, home, vars)
		if err == nil || !strings.Contains(err.Error(), "aide-control") {
			t.Fatalf("validateComposerFolderRule(%q) = %v, want aide-control block", anc, err)
		}
	}

	// Finding 6: CORP_* wildcard must be rejected when exact CORP_SECRET is in scrub_env.
	if err := validateComposerEnvRule("CORP_*", PolarityAllow, nil, []string{"CORP_SECRET"}); err == nil {
		t.Fatal("expected validateComposerEnvRule('CORP_*') to fail when CORP_SECRET is in scrub_env")
	}
	if err := validateEnvAllowPattern("CORP_*", nil, []string{"CORP_SECRET"}); err == nil {
		t.Fatal("expected validateEnvAllowPattern('CORP_*') to fail when CORP_SECRET is in scrub_env")
	}
}

func TestApplyRuleToPolicy_DeduplicatesAcrossBuckets(t *testing.T) {
	t.Parallel()

	sp := &config.SandboxPolicy{
		Readable:      []string{"~/legacy-ro"},
		ReadableExtra: []string{"~/docs"},
		Writable:      []string{"~/legacy-rw"},
		EnvAllow:      []string{"MY_VAR"},
	}

	// Re-adding READ-ONLY ~/docs as BLOCKED, and legacy ~/legacy-ro as READ & WRITE, leaves no duplicates.
	if err := applyRuleToPolicy(sp, ruleDomainFolder, PolarityBlock, false, "~/docs"); err != nil {
		t.Fatal(err)
	}
	if err := applyRuleToPolicy(sp, ruleDomainFolder, PolarityAllow, true, "~/legacy-ro"); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(sp.ReadableExtra, "~/docs") || !slices.Contains(sp.DeniedExtra, "~/docs") {
		t.Fatalf("expected ~/docs moved from ReadableExtra to DeniedExtra: ro=%v denied=%v", sp.ReadableExtra, sp.DeniedExtra)
	}
	if slices.Contains(sp.Readable, "~/legacy-ro") || !slices.Contains(sp.WritableExtra, "~/legacy-ro") {
		t.Fatalf("expected ~/legacy-ro moved from Readable to WritableExtra: legRO=%v rw=%v", sp.Readable, sp.WritableExtra)
	}

	// Re-adding allowed env MY_VAR as blocked moves it cleanly from EnvAllow to EnvDeny.
	if err := applyRuleToPolicy(sp, ruleDomainEnv, PolarityBlock, false, "MY_VAR"); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(sp.EnvAllow, "MY_VAR") || !slices.Contains(sp.EnvDeny, "MY_VAR") {
		t.Fatalf("expected MY_VAR moved from EnvAllow to EnvDeny: allow=%v deny=%v", sp.EnvAllow, sp.EnvDeny)
	}
}
