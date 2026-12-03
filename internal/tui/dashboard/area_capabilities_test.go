package dashboard_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/tui/dashboard"
)

func stepHuhCmd(t *testing.T, m tea.Model, cmd tea.Cmd) tea.Model {
	t.Helper()
	for range 8 {
		if cmd == nil {
			return m
		}
		ch := make(chan tea.Msg, 1)
		c := cmd
		go func() { ch <- c() }()
		select {
		case msg := <-ch:
			if batch, ok := msg.(tea.BatchMsg); ok {
				for _, sub := range batch {
					if sub != nil {
						m = stepHuhCmd(t, m, sub)
					}
				}
				return m
			}
			m, cmd = m.Update(msg)
		case <-time.After(25 * time.Millisecond):
			return m
		}
	}
	return m
}

func TestCapabilitiesCustomNeverAllowAndGuardProtection(t *testing.T) {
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
		InitialArea: dashboard.AreaCapabilities,
		Deps:        testStubDeps(),
	})

	// Browse filter '/' for "k8s"
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	cur = sendRunes(t, cur, "k8s")
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(cur.View().Content, "k8s") {
		t.Fatalf("expected k8s in filtered browse view:\n%s", cur.View().Content)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEsc}) // clear filter

	// Switch to Custom Caps section (']').
	cur, _ = cur.Update(tea.KeyPressMsg{Code: ']', Text: "]"})

	// Reject overwriting built-in "k8s".
	var cmd tea.Cmd
	cur, cmd = cur.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	cur = stepHuhCmd(t, cur, cmd)
	cur = sendRunes(t, cur, "k8s")
	cur, cmd = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = stepHuhCmd(t, cur, cmd)
	if !strings.Contains(cur.View().Content, "built-in") {
		t.Fatalf("expected built-in overwrite error, got:\n%s", cur.View().Content)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEsc})

	// Create valid custom capability "k8s-dev" extending "k8s" and verify extends/combines mutual exclusion.
	cur, cmd = cur.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	cur = stepHuhCmd(t, cur, cmd)
	cur = sendRunes(t, cur, "k8s-dev")
	cur, cmd = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // Name -> Description
	cur = stepHuhCmd(t, cur, cmd)
	cur, cmd = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // Description -> Extends
	cur = stepHuhCmd(t, cur, cmd)
	cur = sendRunes(t, cur, "k8s")
	cur, cmd = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // Extends -> Combines
	cur = stepHuhCmd(t, cur, cmd)
	cur = sendRunes(t, cur, "docker")
	cur, cmd = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // Combines validation -> error!
	cur = stepHuhCmd(t, cur, cmd)
	if !strings.Contains(cur.View().Content, "mutually exclusive") {
		t.Fatalf("expected extends/combines mutual exclusion error, got:\n%s", cur.View().Content)
	}
	// Clear combines and finish form.
	for range len("docker") {
		cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	}
	for range 5 { // Combines -> Readable -> Writable -> Deny -> EnvAllow -> submit
		cur, cmd = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		cur = stepHuhCmd(t, cur, cmd)
	}
	if !strings.Contains(cur.View().Content, "k8s-dev") {
		t.Fatalf("expected k8s-dev in custom caps split pane, got:\n%s", cur.View().Content)
	}

	// Switch to never_allow section (']'), add never_allow path and env var.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: ']', Text: "]"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur = sendRunes(t, cur, "~/.ssh")
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'e', Text: "e"})
	cur = sendRunes(t, cur, "AWS_SECRET_ACCESS_KEY")
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	// Switch to Guards & Network section (']').
	cur, _ = cur.Update(tea.KeyPressMsg{Code: ']', Text: "]"})
	// Configurable guards come first; find "ssh" (opt-in) and toggle it, and move to an 'always' guard to verify refusal.
	for range 20 {
		cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	}
	// At the bottom is an 'always' guard -> Space must refuse!
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	if !strings.Contains(cur.View().Content, "always") {
		t.Fatalf("expected always guard refusal, got:\n%s", cur.View().Content)
	}

	// Filter for "ssh" (opt-in guard) and toggle it.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	cur = sendRunes(t, cur, "ssh")
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEsc})

	// Cycle network mode ('m' twice: outbound -> none -> unrestricted) and add port 443 ('p').
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'm', Text: "m"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'm', Text: "m"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	cur = sendRunes(t, cur, "443")
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	// Save ('w').
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
	if !strings.Contains(cur.View().Content, "Saved capabilities") {
		t.Fatalf("expected save confirmation, got:\n%s", cur.View().Content)
	}
	_ = cur.View().Content

	loaded, err := config.Load(configDir, home)
	if err != nil {
		t.Fatalf("config.Load after save: %v", err)
	}
	if loaded.Capabilities["k8s-dev"].Extends != "k8s" {
		t.Fatalf("expected custom cap k8s-dev extending k8s, got %+v", loaded.Capabilities["k8s-dev"])
	}
	if len(loaded.NeverAllow) != 1 || loaded.NeverAllow[0] != "~/.ssh" {
		t.Fatalf("NeverAllow = %v, want [~/.ssh]", loaded.NeverAllow)
	}
	if len(loaded.NeverAllowEnv) != 1 || loaded.NeverAllowEnv[0] != "AWS_SECRET_ACCESS_KEY" {
		t.Fatalf("NeverAllowEnv = %v, want [AWS_SECRET_ACCESS_KEY]", loaded.NeverAllowEnv)
	}
	defSB := loaded.Contexts["default"].Sandbox
	if defSB == nil || defSB.Inline == nil || defSB.Inline.Network == nil || defSB.Inline.Network.Mode != "unrestricted" {
		t.Fatalf("expected network mode unrestricted saved, got %+v", defSB)
	}
	if len(defSB.Inline.Network.AllowPorts) != 1 || defSB.Inline.Network.AllowPorts[0] != 443 {
		t.Fatalf("AllowPorts = %v, want [443]", defSB.Inline.Network.AllowPorts)
	}
	if len(defSB.Inline.GuardsExtra) == 0 {
		t.Fatal("expected toggling ssh guard to add to GuardsExtra")
	}

	// Test deleting never_allow entry ('[', 'x'), editing custom cap with guided form ('[', 'e' -> Esc, then edit readable), and deleting ('x').
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '[', Text: "["})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '[', Text: "["})
	cur, cmd = cur.Update(tea.KeyPressMsg{Code: 'e', Text: "e"})
	cur = stepHuhCmd(t, cur, cmd)
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	// Re-open with Enter (pre-populated with k8s-dev), advance to Readable paths, set ~/.kube, and submit.
	cur, cmd = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = stepHuhCmd(t, cur, cmd)
	for range 3 { // Description -> Extends -> Combines -> Readable
		cur, cmd = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		cur = stepHuhCmd(t, cur, cmd)
	}
	cur = sendRunes(t, cur, "~/.kube")
	for range 4 { // Readable -> Writable -> Deny -> EnvAllow -> submit
		cur, cmd = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		cur = stepHuhCmd(t, cur, cmd)
	}
	if !strings.Contains(cur.View().Content, "~/.kube") {
		t.Fatalf("expected ~/.kube in custom cap right detail pane, got:\n%s", cur.View().Content)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
	if !strings.Contains(cur.View().Content, "Saved capabilities") {
		t.Fatalf("expected save confirmation, got:\n%s", cur.View().Content)
	}
	_ = cur.View().Content

	loaded2, err := config.Load(configDir, home)
	if err != nil {
		t.Fatalf("config.Load after delete: %v", err)
	}
	if _, exists := loaded2.Capabilities["k8s-dev"]; exists {
		t.Fatal("expected custom capability k8s-dev deleted")
	}
}

func TestCapabilitiesBrowseSpaceToggleAndFocusPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	configDir := filepath.Join(home, ".config", "aide")
	writeTestConfig(t, configDir)

	secretDir := filepath.Join(home, "secret-vault")
	if err := os.MkdirAll(secretDir, 0o750); err != nil {
		t.Fatal(err)
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   configDir,
		CWD:         home,
		HomeDir:     home,
		Cols:        110,
		Rows:        32,
		InitialArea: dashboard.AreaCapabilities,
		Deps:        testStubDeps(),
	})

	// Filter for "Go toolchain", confirm, and press Space to toggle "go" on default profile.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	cur = sendRunes(t, cur, "Go toolchain")
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	view := cur.View().Content
	if !strings.Contains(view, "Toggled go on profile default") {
		t.Fatalf("expected toggle banner for go on default profile, got:\n%s", view)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
	if !strings.Contains(cur.View().Content, "Saved capabilities") {
		t.Fatalf("expected save confirmation, got:\n%s", cur.View().Content)
	}
	loaded, err := config.Load(configDir, home)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if !slices.Contains(loaded.Contexts["default"].Capabilities, "go") {
		t.Fatalf("expected 'go' in default capabilities, got %v", loaded.Contexts["default"].Capabilities)
	}

	// Switch to Custom Caps (']'), create custom cap via guided form with readable path '~/secret-vault/'.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEsc}) // clear browse filter
	cur, _ = cur.Update(tea.KeyPressMsg{Code: ']', Text: "]"})
	var cmd tea.Cmd
	cur, cmd = cur.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	cur = stepHuhCmd(t, cur, cmd)
	cur = sendRunes(t, cur, "my-vault")
	for range 4 { // Name -> Description -> Extends -> Combines -> Readable
		cur, cmd = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		cur = stepHuhCmd(t, cur, cmd)
	}
	cur = sendRunes(t, cur, "~/secret-vault/")
	for range 4 { // Readable -> Writable -> Deny -> EnvAllow -> submit
		cur, cmd = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		cur = stepHuhCmd(t, cur, cmd)
	}

	// Switch to never_allow (']'), press '+' -> FocusPath Tab completes '~/secret-vault/'.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: ']', Text: "]"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '+', Text: "+"})
	cur = sendRunes(t, cur, "~/sec")
	if !strings.Contains(cur.View().Content, "~/secret-vault/") {
		t.Fatalf("expected FocusPath suggestion '~/secret-vault/' for never_allow, got:\n%s", cur.View().Content)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
	if !strings.Contains(cur.View().Content, "Saved capabilities") {
		t.Fatalf("expected save confirmation, got:\n%s", cur.View().Content)
	}

	loaded2, err := config.Load(configDir, home)
	if err != nil {
		t.Fatalf("config.Load after FocusPath edits: %v", err)
	}
	if !slices.Contains(loaded2.Capabilities["my-vault"].Readable, "~/secret-vault/") {
		t.Fatalf("my-vault.Readable = %v, want ~/secret-vault/", loaded2.Capabilities["my-vault"].Readable)
	}
	if !slices.Contains(loaded2.NeverAllow, "~/secret-vault/") {
		t.Fatalf("NeverAllow = %v, want ~/secret-vault/", loaded2.NeverAllow)
	}
}

func TestCapabilitiesBrowseLayoutNoLeftWrapAndRightDetailWrap(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	configDir := filepath.Join(home, ".config", "aide")
	writeTestConfig(t, configDir)

	// Add a custom capability with a long description and long env_allow list.
	cfg, err := config.Load(configDir, home)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Capabilities = map[string]config.CapabilityDef{
		"aa-long-cap": {
			Description: "Very long capability description explaining GPU and multi-cloud environment access across containers",
			EnvAllow:    []string{"AWS_PROFILE", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "KUBECONFIG", "DOCKER_HOST"},
		},
	}
	if err := config.WriteConfigTo(cfg, filepath.Join(configDir, "config.yaml")); err != nil {
		t.Fatal(err)
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   configDir,
		CWD:         home,
		HomeDir:     home,
		Cols:        100,
		Rows:        30,
		InitialArea: dashboard.AreaCapabilities,
		Deps:        testStubDeps(),
	})

	view := cur.View().Content
	// Left master list must hide inline " — " descriptions so rows never wrap.
	if strings.Contains(view, " — ") {
		t.Fatalf("expected left capList to hide inline descriptions, got:\n%s", view)
	}
	// Right detail pane must wrap long Description and EnvAllow across multiple lines without clipping.
	if !strings.Contains(view, "Description:") || !strings.Contains(view, "containers") {
		t.Fatalf("expected wrapped multi-line Description in right pane, got:\n%s", view)
	}
	if !strings.Contains(view, "EnvAllow:") || !strings.Contains(view, "DOCKER_HOST") {
		t.Fatalf("expected wrapped multi-line EnvAllow including DOCKER_HOST in right pane, got:\n%s", view)
	}

	// Narrow viewport (< 68) stacks list and detail so detail remains visible.
	cur, _ = cur.Update(tea.WindowSizeMsg{Width: 60, Height: 28})
	narrowView := cur.View().Content
	if !strings.Contains(narrowView, "aa-long-cap (custom)") || !strings.Contains(narrowView, "Description:") || !strings.Contains(narrowView, "containers") {
		t.Fatalf("expected stacked detail view on narrow width, got:\n%s", narrowView)
	}
}

func TestCapabilitiesBrowseCheckboxesProfileSwitchAndGuardsCard(t *testing.T) {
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
	cfg.Contexts["work"] = config.Context{Agent: "codex", Profile: "work", Capabilities: []string{"git"}}
	cfg.Capabilities = map[string]config.CapabilityDef{
		"aa-custom": {
			Description: "Custom dev capability with long description for split pane verification",
			Extends:     "git",
			Readable:    []string{"~/docs"},
			EnvAllow:    []string{"CUSTOM_TOKEN"},
		},
	}
	if err := config.WriteConfigTo(cfg, filepath.Join(configDir, "config.yaml")); err != nil {
		t.Fatal(err)
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   configDir,
		CWD:         home,
		HomeDir:     home,
		Cols:        110,
		Rows:        32,
		InitialArea: dashboard.AreaCapabilities,
		Deps:        testStubDeps(),
	})

	// 3.1 Browse: checkboxes and Profile header line; Enter toggles on default; 'p' switches to work.
	v1 := cur.View().Content
	if !strings.Contains(v1, "Profile: < default >") || !strings.Contains(v1, "[ ] aa-custom") {
		t.Fatalf("expected Profile selector and [ ] checkboxes in Browse:\n%s", v1)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	v2 := cur.View().Content
	if !strings.Contains(v2, "[x] aa-custom") {
		t.Fatalf("expected Enter to toggle aa-custom checkbox to [x]:\n%s", v2)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	v3 := cur.View().Content
	if !strings.Contains(v3, "Profile: < work >") || !strings.Contains(v3, "[ ] aa-custom") {
		t.Fatalf("expected 'p' to switch to profile work with [ ] aa-custom:\n%s", v3)
	}

	// 3.2 Custom Caps: split pane hides inline descriptions and displays full details on the right.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: ']', Text: "]"})
	vc := cur.View().Content
	if strings.Contains(vc, " — ") {
		t.Fatalf("expected customList to hide inline descriptions:\n%s", vc)
	}
	if strings.Contains(vc, "[custom]") {
		t.Fatalf("expected Custom Caps list to omit redundant [custom] badge:\n%s", vc)
	}
	for _, want := range []string{"Name: aa-custom", "Description: Custom dev capability", "Extends: git", "Readable: ~/docs", "EnvAllow: CUSTOM_TOKEN"} {
		if !strings.Contains(vc, want) {
			t.Fatalf("expected %q in Custom Caps detail pane:\n%s", want, vc)
		}
	}

	// 3.4 Guards & Network: configurable guards first, [always, locked] below, 2-line guard card, 1/2/3 + clickable network mode.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: ']', Text: "]"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: ']', Text: "]"})
	vg := cur.View().Content
	if !strings.Contains(vg, "(•) 1:Outbound (filtered)") || !strings.Contains(vg, "2:Unrestricted") || !strings.Contains(vg, "3:Offline (none)") {
		t.Fatalf("expected 3-option network mode selector:\n%s", vg)
	}
	if !strings.Contains(vg, "Guard: ") {
		t.Fatalf("expected selected guard description card:\n%s", vg)
	}
	// Configurable guard must appear before [always, locked] guard.
	idxDefault := strings.Index(vg, "[default]")
	idxLocked := strings.Index(vg, "[always, locked]")
	if idxDefault < 0 || idxLocked < 0 || idxDefault > idxLocked {
		t.Fatalf("expected [default] guard before [always, locked], got idxDefault=%d idxLocked=%d:\n%s", idxDefault, idxLocked, vg)
	}
	// Press '2' -> Unrestricted; press '3' -> Offline (none).
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '2', Text: "2"})
	if !strings.Contains(cur.View().Content, "(•) 2:Unrestricted") {
		t.Fatalf("expected key '2' to select Unrestricted:\n%s", cur.View().Content)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '3', Text: "3"})
	if !strings.Contains(cur.View().Content, "(•) 3:Offline (none)") {
		t.Fatalf("expected key '3' to select Offline (none):\n%s", cur.View().Content)
	}
	// Click "1:Outbound (filtered)" via bubblezone.
	time.Sleep(25 * time.Millisecond)
	vg2 := cur.View().Content
	ox, oy, ok := findViewCoords(vg2, "1:Outbound (filtered)")
	if !ok {
		t.Fatalf("missing 1:Outbound (filtered) in:\n%s", vg2)
	}
	cur, _ = cur.Update(tea.MouseClickMsg{X: ox, Y: oy, Button: tea.MouseLeft})
	if !strings.Contains(cur.View().Content, "(•) 1:Outbound (filtered)") {
		t.Fatalf("expected clicking 1:Outbound (filtered) to select outbound:\n%s", cur.View().Content)
	}
}
