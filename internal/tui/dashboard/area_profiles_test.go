package dashboard_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/tui/dashboard"
)

func TestProfilesCRUDSaveAndMatchTest(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	configDir := filepath.Join(home, ".config", "aide")
	writeTestConfig(t, configDir)
	workDir := filepath.Join(home, "work-repo")
	if err := os.MkdirAll(workDir, 0o750); err != nil {
		t.Fatal(err)
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   configDir,
		CWD:         workDir,
		HomeDir:     home,
		Cols:        110,
		Rows:        32,
		InitialArea: dashboard.AreaProfiles,
		Deps:        testStubDeps(),
	})

	// Create new profile "work" with agent "codex".
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	cur = sendRunes(t, cur, "work")
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})
	cur = sendRunes(t, cur, "codex")
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})

	// Focus right pane ('f'), switch to Match Rules (']'), add path rule ('a').
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'f'}})
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}})
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	cur = sendRunes(t, cur, workDir)
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})

	// Add remote rule ('g') with scp-style URL -> canonicalized.
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'g'}})
	cur = sendRunes(t, cur, "git@github.com:acme/api.git")
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})

	// Test CWD match ('t') -> should match "work".
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'t'}})
	if !strings.Contains(cur.View(), "Match: work") {
		t.Fatalf("expected Match: work in view, got:\n%s", cur.View())
	}

	// Switch to Gateways section (']', ']') and add ollama preset gateway via guided huh.Form.
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}})
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}})
	var cmd tea.Cmd
	cur, cmd = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'+'}})
	cur = stepHuhCmd(t, cur, cmd)
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
	cur = sendRunes(t, cur, "ollama")
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter}) // accept filter
	for range 7 {                                       // Preset -> Name -> URL -> Secret -> Region -> Project -> Choice -> submit
		cur, cmd = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})
		cur = stepHuhCmd(t, cur, cmd)
	}
	gwView := cur.View()
	if !strings.Contains(gwView, "ollama [ollama]") || !strings.Contains(gwView, "http://127.0.0.1:11434/v1") {
		t.Fatalf("expected rich gateway details in Gateways view, got:\n%s", gwView)
	}

	// Set gateway_choice ('u').
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'u'}})

	// Clone "work" -> "work2" ('c').
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	cur = sendRunes(t, cur, "work2")
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})

	// Save ('w').
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'w'}})
	if !strings.Contains(cur.View(), "Saved profiles") {
		t.Fatalf("expected save confirmation, got:\n%s", cur.View())
	}

	loaded, err := config.Load(configDir, workDir)
	if err != nil {
		t.Fatalf("config.Load after save: %v", err)
	}
	if _, ok := loaded.Contexts["work"]; !ok {
		t.Fatal("expected profile 'work' saved")
	}
	if _, ok := loaded.Contexts["work2"]; !ok {
		t.Fatal("expected cloned profile 'work2' saved")
	}
	if got := loaded.Contexts["work"].Match[1].Remote; got != "github.com/acme/api" {
		t.Fatalf("canonicalized remote = %q, want github.com/acme/api", got)
	}
	if got := loaded.Contexts["work"].GatewayChoice["codex"]; got != "ollama" {
		t.Fatalf("gateway_choice[codex] = %q, want ollama", got)
	}

	// Cannot delete built-in "default".
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'f'}}) // back to left pane
	// Move up to default
	for i := 0; i < 4; i++ {
		cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyUp})
	}
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	if !strings.Contains(cur.View(), "cannot delete built-in") {
		t.Fatalf("expected built-in delete refusal, got:\n%s", cur.View())
	}

	// Test sandbox/identity cycling, set-default, remove rule/gateway, and delete non-default profile.
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyDown})                      // move to "work"
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}}) // set default -> work
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}}) // refuse deleting active default
	if !strings.Contains(cur.View(), "active default_profile") {
		t.Fatalf("expected active default refusal, got:\n%s", cur.View())
	}
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'f'}}) // focus right
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}}) // Identity
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}}) // toggle yolo
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}}) // Match Rules
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}}) // remove rule
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}}) // Sandbox
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'m'}}) // sandbox disabled
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'N'}}) // network mode
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'b'}}) // allow_subprocess
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}}) // Gateways
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}}) // remove gateway
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'f'}}) // left pane
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyDown})                      // move to "work2"
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}}) // delete "work2"
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'w'}}) // save
	if !strings.Contains(cur.View(), "Saved profiles") {
		t.Fatalf("expected save confirmation, got:\n%s", cur.View())
	}

	loaded2, err := config.Load(configDir, workDir)
	if err != nil {
		t.Fatalf("config.Load after edits: %v", err)
	}
	if _, exists := loaded2.Contexts["work2"]; exists {
		t.Fatal("expected work2 deleted")
	}
	if loaded2.DefaultContext != "work" {
		t.Fatalf("DefaultContext = %q, want work", loaded2.DefaultContext)
	}
}

func TestProfilesConfigDirNameValidationAndCloneBanner(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	configDir := filepath.Join(home, ".config", "aide")
	writeTestConfig(t, configDir)

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   configDir,
		CWD:         home,
		HomeDir:     home,
		Cols:        110,
		Rows:        32,
		InitialArea: dashboard.AreaProfiles,
		Deps:        testStubDeps(),
	})

	// Create profile "work".
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	cur = sendRunes(t, cur, "work")
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})
	cur = sendRunes(t, cur, "claude")
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})

	// Focus right pane ('f') on Identity and attempt "../../escape" for config_dir_name ('i').
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'f'}})
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'i'}})
	cur = sendRunes(t, cur, "../../escape")
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})

	errView := cur.View()
	if !strings.Contains(errView, "invalid config_dir_name") {
		t.Fatalf("expected invalid config_dir_name rejection, got:\n%s", errView)
	}
	// Cancel input with Esc and verify profiles/work.yaml was not written with traversal.
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if strings.Contains(cur.View(), "1. AI Agent Harness") {
		t.Fatalf("expected Esc to close guided editor, got:\n%s", cur.View())
	}
	if _, err := os.Stat(config.ProfileFilePath(configDir, "work")); !os.IsNotExist(err) {
		t.Fatalf("profiles/work.yaml should not exist before valid save")
	}

	// Set a valid config_dir_name "work-iso" and save ('w').
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'i'}})
	cur = sendRunes(t, cur, "work-iso")
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'w'}})
	if !strings.Contains(cur.View(), "Saved profiles") {
		t.Fatalf("expected save confirmation, got:\n%s", cur.View())
	}

	loaded, err := config.Load(configDir, home)
	if err != nil {
		t.Fatalf("config.Load after valid config_dir_name: %v", err)
	}
	if got := loaded.Contexts["work"].Profile; got != "work-iso" {
		t.Fatalf("work.Profile = %q, want work-iso", got)
	}

	// Empty config_dir_name clears it back to profile default cleanly.
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'i'}})
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'w'}})
	if !strings.Contains(cur.View(), "Saved profiles") {
		t.Fatalf("expected save confirmation, got:\n%s", cur.View())
	}

	rawWork, err := os.ReadFile(config.ProfileFilePath(configDir, "work"))
	if err != nil {
		t.Fatalf("read profiles/work.yaml: %v", err)
	}
	if strings.Contains(string(rawWork), "config_dir_name:") {
		t.Fatalf("expected cleared config_dir_name omitted on disk, got:\n%s", rawWork)
	}

	// Clone "work" -> "work-copy" and verify banner reports accurate source -> dest.
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	cur = sendRunes(t, cur, "work-copy")
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(cur.View(), `Cloned profile "work" -> "work-copy"`) {
		t.Fatalf("expected accurate clone banner, got:\n%s", cur.View())
	}
}

func TestProfilesMatchRuleMalformedGlobRejectedAndValidPersisted(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	configDir := filepath.Join(home, ".config", "aide")
	writeTestConfig(t, configDir)

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   configDir,
		CWD:         home,
		HomeDir:     home,
		Cols:        110,
		Rows:        32,
		InitialArea: dashboard.AreaProfiles,
		Deps:        testStubDeps(),
	})

	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'n'}})
	cur = sendRunes(t, cur, "work")
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})
	cur = sendRunes(t, cur, "claude")
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})

	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'f'}}) // right pane
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}}) // Match Rules

	// Malformed path glob rejected.
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	cur = sendRunes(t, cur, "/work/[unclosed")
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(cur.View(), "invalid path glob") {
		t.Fatalf("expected invalid path glob error, got:\n%s", cur.View())
	}
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if strings.Contains(cur.View(), "1. AI Agent Harness") {
		t.Fatalf("expected Esc to close guided editor, got:\n%s", cur.View())
	}

	// Malformed remote glob rejected.
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'g'}})
	cur = sendRunes(t, cur, "github.com/org/[unclosed")
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(cur.View(), "invalid remote glob") {
		t.Fatalf("expected invalid remote glob error, got:\n%s", cur.View())
	}
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if strings.Contains(cur.View(), "1. AI Agent Harness") {
		t.Fatalf("expected Esc to close guided editor, got:\n%s", cur.View())
	}

	// Valid path and remote glob rules persist across save + config.Load.
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	cur = sendRunes(t, cur, "/work/**")
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'g'}})
	cur = sendRunes(t, cur, "github.com/org/*")
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'w'}})
	if !strings.Contains(cur.View(), "Saved profiles") {
		t.Fatalf("expected save confirmation, got:\n%s", cur.View())
	}

	loaded, err := config.Load(configDir, home)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	match := loaded.Contexts["work"].Match
	if len(match) != 2 || match[0].Path != "/work/**" || match[1].Remote != "github.com/org/*" {
		t.Fatalf("unexpected persisted match rules: %+v", match)
	}
}

func TestProfilesDirectShortcutsAndHuhFormEditors(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	configDir := filepath.Join(home, ".config", "aide")
	writeTestConfig(t, configDir)

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   configDir,
		CWD:         home,
		HomeDir:     home,
		Cols:        110,
		Rows:        32,
		InitialArea: dashboard.AreaProfiles,
		Deps:        testStubDeps(),
	})

	// Without pressing 'f' (!focusRight): 'y' toggles yolo directly (true -> false).
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if !strings.Contains(stripDashboardANSI(cur.View()), "Yolo (y):   true") {
		t.Fatalf("expected direct 'y' shortcut to toggle Yolo without 'f', got:\n%s", cur.View())
	}
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if !strings.Contains(stripDashboardANSI(cur.View()), "Yolo (y):   false") {
		t.Fatalf("expected second 'y' shortcut to toggle Yolo to false, got:\n%s", cur.View())
	}

	// Without pressing 'f': 'a' opens agent input directly.
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	cur = sendRunes(t, cur, "codex")
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View()), "Agent (a):  codex") {
		t.Fatalf("expected direct 'a' shortcut to update agent without 'f', got:\n%s", cur.View())
	}

	// Without pressing 'f': 'g' opens gateway input directly.
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'g'}})
	cur = sendRunes(t, cur, "ollama")
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(cur.View(), `Added gateway "ollama"`) {
		t.Fatalf("expected direct 'g' shortcut to add gateway without 'f', got:\n%s", cur.View())
	}

	// Without pressing 'f': 'c' opens capability huh.Form; Esc cancels cleanly.
	var cmd tea.Cmd
	cur, cmd = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	cur = runModelCmd(t, cur, cmd)
	if !strings.Contains(cur.View(), "Enabled Capabilities for default") {
		t.Fatalf("expected 'c' to open capability huh.Form, got:\n%s", cur.View())
	}
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if strings.Contains(cur.View(), "1. AI Agent Harness") {
		t.Fatalf("expected Esc to close guided editor, got:\n%s", cur.View())
	}
	if strings.Contains(cur.View(), "Enabled Capabilities for default") {
		t.Fatalf("expected Esc to cancel capability huh.Form, got:\n%s", cur.View())
	}

	// Open 'c' again, filter for "Go toolchain", toggle with Space, and Enter to apply.
	cur, cmd = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	cur = runModelCmd(t, cur, cmd)
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
	cur = sendRunes(t, cur, "Go toolchain")
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeySpace})
	cur, cmd = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})
	cur = runModelCmd(t, cur, cmd)
	if !strings.Contains(stripDashboardANSI(cur.View()), "Caps:       go") {
		t.Fatalf("expected 'go' capability applied from huh.Form, got:\n%s", cur.View())
	}

	// Open guided 'e' huh.Form profile editor (Agent, Approval Mode, Capabilities).
	cur, cmd = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'e'}})
	cur = runModelCmd(t, cur, cmd)
	eView := cur.View()
	if !strings.Contains(eView, "1. AI Agent Harness") || !strings.Contains(eView, "2. Approval Mode") {
		t.Fatalf("expected guided profile editor huh.Form, got:\n%s", eView)
	}
	// Select claude (filter "/claude" -> Enter), then select yolo (down -> Enter), then apply capabilities (Enter).
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
	cur = sendRunes(t, cur, "claude")
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})
	cur, cmd = cur.Update(tea.KeyMsg{Type: tea.KeyEnter}) // field 1 -> field 2
	cur = runModelCmd(t, cur, cmd)
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyDown})    // standard -> yolo
	cur, cmd = cur.Update(tea.KeyMsg{Type: tea.KeyEnter}) // field 2 -> field 3
	cur = runModelCmd(t, cur, cmd)
	cur, cmd = cur.Update(tea.KeyMsg{Type: tea.KeyEnter}) // field 3 -> field 4
	cur = runModelCmd(t, cur, cmd)
	cur, cmd = cur.Update(tea.KeyMsg{Type: tea.KeyEnter}) // submit form (auto-saves)
	cur = runModelCmd(t, cur, cmd)

	// Auto-save after form submit persists config immediately (and 'w' also works).
	if !strings.Contains(cur.View(), "Saved profiles") {
		t.Fatalf("expected auto-save confirmation after form submit, got:\n%s", cur.View())
	}
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'w'}})
	if !strings.Contains(cur.View(), "Saved profiles") {
		t.Fatalf("expected save confirmation, got:\n%s", cur.View())
	}
	loaded, err := config.Load(configDir, home)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	def := loaded.Contexts["default"]
	if def.Agent != "claude" {
		t.Fatalf("Agent = %q, want claude", def.Agent)
	}
	if def.Yolo == nil || !*def.Yolo {
		t.Fatalf("Yolo = %v, want true", def.Yolo)
	}
	if !slices.Contains(def.Capabilities, "go") {
		t.Fatalf("Capabilities = %v, want go", def.Capabilities)
	}

	// Pressing Enter directly on the profile list opens the huh.Form editor.
	cur, cmd = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})
	cur = runModelCmd(t, cur, cmd)
	if !strings.Contains(cur.View(), "1. AI Agent Harness") || !strings.Contains(cur.View(), "2. Approval Mode") {
		t.Fatalf("expected Enter on profile list to open guided editor, got:\n%s", cur.View())
	}
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if strings.Contains(cur.View(), "1. AI Agent Harness") {
		t.Fatalf("expected Esc to close guided editor, got:\n%s", cur.View())
	}
}

func TestProfilesFocusPathForMatchRuleAndSandboxWritable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	configDir := filepath.Join(home, ".config", "aide")
	writeTestConfig(t, configDir)

	repoDir := filepath.Join(home, "alpha-repo")
	if err := os.MkdirAll(repoDir, 0o750); err != nil {
		t.Fatal(err)
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   configDir,
		CWD:         home,
		HomeDir:     home,
		Cols:        110,
		Rows:        32,
		InitialArea: dashboard.AreaProfiles,
		Deps:        testStubDeps(),
	})

	// Focus right -> Match Rules (']'), press 'a' -> FocusPath autocompletes "al" -> "alpha-repo/" on Tab.
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'f'}})
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}})
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	cur = sendRunes(t, cur, "al")
	if !strings.Contains(cur.View(), "alpha-repo/") {
		t.Fatalf("expected FocusPath directory suggestion 'alpha-repo/', got:\n%s", cur.View())
	}
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyTab})
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})

	// Switch to Sandbox (']') — auto-focuses right pane; press 'a' -> FocusPath adds writable folder to WritableExtra.
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}})
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	cur = sendRunes(t, cur, "~/al")
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyTab})
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(cur.View(), "~/alpha-repo/") {
		t.Fatalf("expected WritableExtra updated via FocusPath, got:\n%s", cur.View())
	}

	// Save with 'w' directly inside profSecSandbox (no collision with add writable!).
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'w'}})
	if !strings.Contains(cur.View(), "Saved profiles") {
		t.Fatalf("expected save confirmation on 'w' inside Sandbox, got:\n%s", cur.View())
	}
	loaded, err := config.Load(configDir, home)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	def := loaded.Contexts["default"]
	if len(def.Match) != 1 || def.Match[0].Path != "alpha-repo/" {
		t.Fatalf("Match = %+v, want [{Path: alpha-repo/}]", def.Match)
	}
	if def.Sandbox == nil || def.Sandbox.Inline == nil || !slices.Contains(def.Sandbox.Inline.WritableExtra, "~/alpha-repo/") {
		t.Fatalf("WritableExtra = %+v, want ~/alpha-repo/", def.Sandbox)
	}
}

func TestProfilesAutoFocusSandboxListRemoveAndGuidedEditors(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	configDir := filepath.Join(home, ".config", "aide")
	writeTestConfig(t, configDir)

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   configDir,
		CWD:         home,
		HomeDir:     home,
		Cols:        110,
		Rows:        32,
		InitialArea: dashboard.AreaProfiles,
		Deps:        testStubDeps(),
	})

	// Switching to Match Rules via ']' auto-focuses right pane -> 't' works immediately without 'f'!
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}})
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'t'}})
	if !strings.Contains(cur.View(), "Match: default") {
		t.Fatalf("expected auto-focused Match Rules 't' to work without 'f':\n%s", cur.View())
	}

	// Switch to Sandbox via ']'; open Sandbox huh.Form ('e'), set inline + none + deny, and add+remove writable folder.
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}})
	var cmd tea.Cmd
	cur, cmd = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'e'}})
	cur = stepHuhCmd(t, cur, cmd)
	if !strings.Contains(cur.View(), "1. Sandbox Mode") {
		t.Fatalf("expected Sandbox huh.Form on 'e':\n%s", cur.View())
	}
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyDown}) // default -> inline
	cur, cmd = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})
	cur = stepHuhCmd(t, cur, cmd)
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyDown}) // outbound -> unrestricted
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyDown}) // unrestricted -> none
	cur, cmd = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})
	cur = stepHuhCmd(t, cur, cmd)
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyDown}) // unset -> allow
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyDown}) // allow -> deny
	cur, cmd = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})
	cur = stepHuhCmd(t, cur, cmd)
	vs := cur.View()
	if !strings.Contains(vs, "Sandbox mode (m): inline") || !strings.Contains(vs, "Network (N):      none") || !strings.Contains(vs, "Subprocess (b):   false") {
		t.Fatalf("expected Sandbox huh.Form updates applied:\n%s", vs)
	}

	// Add writable folder ('a') and remove it ('x').
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	cur = sendRunes(t, cur, "~/extra-dir")
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(cur.View(), "~/extra-dir") {
		t.Fatalf("expected ~/extra-dir in writable list:\n%s", cur.View())
	}
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	if !strings.Contains(cur.View(), "(no extra writable folders)") {
		t.Fatalf("expected 'x' to remove ~/extra-dir from writable list:\n%s", cur.View())
	}

	// Switch to Gateways via ']', add custom gateway via guided huh.Form, and test mouse click to edit.
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}})
	cur, cmd = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'+'}})
	cur = stepHuhCmd(t, cur, cmd)
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
	cur = sendRunes(t, cur, "custom")
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})   // accept filter
	cur, cmd = cur.Update(tea.KeyMsg{Type: tea.KeyEnter}) // Preset -> Name
	cur = stepHuhCmd(t, cur, cmd)
	cur = sendRunes(t, cur, "corp")
	cur, cmd = cur.Update(tea.KeyMsg{Type: tea.KeyEnter}) // Name -> URL
	cur = stepHuhCmd(t, cur, cmd)
	cur = sendRunes(t, cur, "https://gw.corp.example/v1")
	cur, cmd = cur.Update(tea.KeyMsg{Type: tea.KeyEnter}) // URL -> Secret
	cur = stepHuhCmd(t, cur, cmd)
	cur = sendRunes(t, cur, "default:corp_key")
	cur, cmd = cur.Update(tea.KeyMsg{Type: tea.KeyEnter}) // Secret -> Region
	cur = stepHuhCmd(t, cur, cmd)
	cur, cmd = cur.Update(tea.KeyMsg{Type: tea.KeyEnter}) // Region -> Project
	cur = stepHuhCmd(t, cur, cmd)
	cur, cmd = cur.Update(tea.KeyMsg{Type: tea.KeyEnter}) // Project -> Choice
	cur = stepHuhCmd(t, cur, cmd)
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}}) // toggle Yes
	cur, cmd = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})                   // submit
	cur = stepHuhCmd(t, cur, cmd)

	vg := cur.View()
	if !strings.Contains(vg, "corp [custom]") || !strings.Contains(vg, "https://gw.corp.example/v1") || !strings.Contains(vg, "default:corp_key") {
		t.Fatalf("expected rich custom gateway details:\n%s", vg)
	}

	// Click the selected gateway row with mouse -> opens pre-populated Gateway huh.Form.
	time.Sleep(25 * time.Millisecond)
	gx, gy, ok := findViewCoords(vg, "corp [custom]")
	if !ok {
		t.Fatalf("missing corp [custom] in:\n%s", vg)
	}
	cur, cmd = cur.Update(tea.MouseMsg{X: gx, Y: gy, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	cur = stepHuhCmd(t, cur, cmd)
	if !strings.Contains(cur.View(), "1. Gateway Preset") {
		t.Fatalf("expected mouse click on selected gateway row to open Gateway huh.Form:\n%s", cur.View())
	}
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEsc})
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'w'}})
	if !strings.Contains(cur.View(), "Saved profiles") {
		t.Fatalf("expected save confirmation:\n%s", cur.View())
	}

	loaded, err := config.Load(configDir, home)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if loaded.Contexts["default"].GatewayChoice["claude"] != "corp" {
		t.Fatalf("expected gateway_choice[claude] = corp, got %+v", loaded.Contexts["default"].GatewayChoice)
	}
}

func TestProfilesSandboxWritableRejectsControlPlane(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	home := t.TempDir()
	t.Setenv("HOME", home)
	configDir := filepath.Join(home, ".config", "aide")
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	writeTestConfig(t, configDir)

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   configDir,
		CWD:         home,
		HomeDir:     home,
		Cols:        110,
		Rows:        32,
		InitialArea: dashboard.AreaProfiles,
		Deps:        testStubDeps(),
	})

	// Switch to Match Rules (']'), then Sandbox (']'), press 'a' to add writable folder.
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}})
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}})
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	cur = sendRunes(t, cur, "~/.config/aide/config.yaml")
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEnter})

	view := strings.ReplaceAll(cur.View(), "\n", " ")
	if !strings.Contains(view, "aide-control") {
		t.Fatalf("expected aide-control error in dashboard view, got:\n%s", cur.View())
	}

	// Cancel and verify WritableExtra was not modified.
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if strings.Contains(cur.View(), "~/.config/aide/config.yaml") {
		t.Fatalf("control-plane path leaked into Sandbox WritableExtra:\n%s", cur.View())
	}
}

func TestProfilesTildeShortensWritableExtraAndRendersTitledBoxes(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	configDir := filepath.Join(home, ".config", "aide")
	writeTestConfig(t, configDir)

	cfg, err := config.Load(configDir, home)
	if err != nil {
		t.Fatal(err)
	}
	def := cfg.Contexts["default"]
	def.Sandbox = &config.SandboxRef{
		Inline: &config.SandboxPolicy{
			WritableExtra: []string{filepath.Join(home, ".dolt", "data")},
		},
	}
	cfg.Contexts["default"] = def
	if err := config.WriteConfigTo(cfg, filepath.Join(configDir, "config.yaml")); err != nil {
		t.Fatal(err)
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   configDir,
		CWD:         home,
		HomeDir:     home,
		Cols:        100,
		Rows:        28,
		InitialArea: dashboard.AreaProfiles,
		Deps:        testStubDeps(),
	})
	vID := cur.View()
	if !strings.Contains(vID, "Profiles (") || !strings.Contains(vID, "Identity: default") {
		t.Fatalf("expected titled split boxes in AreaProfiles:\n%s", vID)
	}

	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}})
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{']'}})
	vSb := cur.View()
	if !strings.Contains(vSb, "~/.dolt/data") || strings.Contains(vSb, filepath.Join(home, ".dolt")) {
		t.Fatalf("expected tilde-shortened ~/.dolt/data in Sandbox writable list:\n%s", vSb)
	}
}
