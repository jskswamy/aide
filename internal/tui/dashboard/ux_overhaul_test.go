package dashboard_test

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/tui/dashboard"
)

func assertPopupCleanAtSize(t *testing.T, label, raw string, cols, rows int, noColor bool) string {
	t.Helper()
	if noColor && sgrColorRE.MatchString(raw) {
		t.Fatalf("%s: NO_COLOR emitted SGR codes:\n%q", label, raw)
	}
	if !noColor && (strings.Contains(raw, "48;5;4") || strings.Contains(raw, "48;5;0")) {
		t.Fatalf("%s: emitted forbidden solid background:\n%q", label, raw)
	}
	plain := stripDashboardANSI(raw)
	lines := strings.Split(plain, "\n")
	if len(lines) > rows {
		t.Fatalf("%s: height %d > rows %d", label, len(lines), rows)
	}
	for i, line := range lines {
		if w := lipgloss.Width(line); w > cols {
			t.Fatalf("%s: line %d width %d > cols %d: %q", label, i, w, cols, line)
		}
		// Ensure input/form lines inside popups never suffer bubbles/textinput "..." placeholder truncation.
		for _, fieldPrefix := range []string{
			"Name:", "Description:", "Read-Only:", "Writable:", "Env Vars:", "Blocked:", "SSH Ports:",
			"Allow Folder:", "Block Folder:", "Allow Env Key:", "Block Env Key:",
			"Profile:", "Agent:", "Preset Name:", "API Key:", "Git Repo:", "Folder Pattern:",
		} {
			if strings.Contains(line, fieldPrefix) && strings.Contains(line, "...") {
				t.Fatalf("%s: popup input field %q truncated with '...':\n%s", label, fieldPrefix, plain)
			}
		}
	}
	return plain
}

func TestUXOverhaul_AllPopupsZeroEllipsisAndScrollAtThreeWidths(t *testing.T) {
	t.Parallel()
	home, configDir, deps := setupHeavyLayoutTestConfig(t)
	for _, sub := range []string{"alpha-dir", "beta-dir", "gamma-dir", "delta-dir"} {
		if err := os.MkdirAll(filepath.Join(home, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Add a static-key provider so Set API Key ('k') opens modalTokenInput cleanly.
	profPath := filepath.Join(configDir, "profiles", "default.yaml")
	rawProf, err := os.ReadFile(profPath)
	if err != nil {
		t.Fatal(err)
	}
	updatedProf := strings.Replace(string(rawProf), "gateways:\n", "gateways:\n  anthropic:\n    preset: anthropic\n    store: default\n    key: ANTHROPIC_API_KEY\n", 1)
	if err := os.WriteFile(profPath, []byte(updatedProf), 0o600); err != nil {
		t.Fatal(err)
	}

	widths := [][2]int{{80, 24}, {120, 34}, {180, 45}}
	for _, noColor := range []bool{false, true} {
		mode := "color"
		if noColor {
			mode = "nocolor"
		}

		for _, sz := range widths {
			tag := mode + "-" + strconv.Itoa(sz[0]) + "x" + strconv.Itoa(sz[1])
			t.Run(tag, func(t *testing.T) {
				t.Parallel()
				nc := noColor

				// 1. New Custom Tool ('c') and Customize Built-In Tool ('e' on aws) in full-canvas editor.
				var mTools tea.Model = dashboard.NewModel(dashboard.Config{
					ConfigDir: configDir, CWD: home, HomeDir: home, Cols: sz[0], Rows: sz[1],
					InitialRoute: dashboard.RouteProfileTools, NoColor: &nc, Output: io.Discard, Deps: deps,
				})
				mTools = runModelCmd(t, mTools, mTools.Init())
				mTools = pressKey(t, mTools, tea.KeyPressMsg{Code: 'c', Text: "c"})
				pNewTool := assertPopupCleanAtSize(t, tag+"-new-tool", mTools.View().Content, sz[0], sz[1], noColor)
				for _, want := range []string{"Tools & Integrations › New Custom Tool", "Name:", "Description:"} {
					if !strings.Contains(pNewTool, want) {
						t.Fatalf("%s new-tool missing %q:\n%s", tag, want, pNewTool)
					}
				}
				assertVisualInvariantsForView(t, tag+"-new-tool-inv", mustDashboardModel(t, mTools), sz[0], sz[1], noColor)
				mTools = pressKey(t, mTools, tea.KeyPressMsg{Code: tea.KeyEsc})
				mTools = pressKey(t, mTools, tea.KeyPressMsg{Code: 'e', Text: "e"})
				pCustBuiltin := assertPopupCleanAtSize(t, tag+"-customize-builtin", mTools.View().Content, sz[0], sz[1], noColor)
				if !strings.Contains(pCustBuiltin, "Customize Built-In:") {
					t.Fatalf("%s customize-builtin missing title:\n%s", tag, pCustBuiltin)
				}
				assertVisualInvariantsForView(t, tag+"-customize-builtin-inv", mustDashboardModel(t, mTools), sz[0], sz[1], noColor)
				mTools = pressKey(t, mTools, tea.KeyPressMsg{Code: 'a', Text: "a"})
				pComposer := assertPopupCleanAtSize(t, tag+"-customize-composer", mTools.View().Content, sz[0], sz[1], noColor)
				if !strings.Contains(pComposer, "+ Add Folder") {
					t.Fatalf("%s customize-composer missing + Add Folder:\n%s", tag, pComposer)
				}
				assertVisualInvariantsForView(t, tag+"-customize-composer-inv", mustDashboardModel(t, mTools), sz[0], sz[1], noColor)

				// 2. Add AI Provider ('a') scrolled all the way down to Custom Endpoint, plus Set API Key ('k').
				var mProv tea.Model = dashboard.NewModel(dashboard.Config{
					ConfigDir: configDir, CWD: home, HomeDir: home, Cols: sz[0], Rows: sz[1],
					InitialRoute: dashboard.RouteProfileProviders, NoColor: &nc, Output: io.Discard, Deps: deps,
				})
				mProv = runModelCmd(t, mProv, mProv.Init())
				mProv = pressKey(t, mProv, tea.KeyPressMsg{Code: 'a', Text: "a"})
				for range 20 {
					if strings.Contains(stripDashboardANSI(mProv.View().Content), "▸ Custom Endpoint") {
						break
					}
					mProv = pressKey(t, mProv, tea.KeyPressMsg{Code: 'j', Text: "j"})
				}
				pAddProv := assertPopupCleanAtSize(t, tag+"-add-provider-bottom", mProv.View().Content, sz[0], sz[1], noColor)
				if !strings.Contains(pAddProv, "▸ Custom Endpoint") || !strings.Contains(pAddProv, "j/k:select") {
					t.Fatalf("%s add-provider bottomclipped cursor or footer:\n%s", tag, pAddProv)
				}
				mProv = pressKey(t, mProv, tea.KeyPressMsg{Code: tea.KeyEsc})
				mProv = pressKey(t, mProv, tea.KeyPressMsg{Code: 'k', Text: "k"})
				pTok := assertPopupCleanAtSize(t, tag+"-set-api-key", mProv.View().Content, sz[0], sz[1], noColor)
				if !strings.Contains(pTok, "Set API Key") {
					t.Fatalf("%s set-api-key missing title:\n%s", tag, pTok)
				}

				// 3. Access & Isolation inline folder composer ('a'): Ctrl+T switches Read-Only <-> Read & Write, active directory suggestions stay clean & bounded across 3 widths, single Esc closes when untouched.
				var mAcc tea.Model = dashboard.NewModel(dashboard.Config{
					ConfigDir: configDir, CWD: home, HomeDir: home, Cols: sz[0], Rows: sz[1],
					InitialRoute: dashboard.RouteProfileAccess, NoColor: &nc, Output: io.Discard, Deps: deps,
				})
				mAcc = runModelCmd(t, mAcc, mAcc.Init())
				mAcc = pressKey(t, mAcc, tea.KeyPressMsg{Code: 'a', Text: "a"})
				pAllow := assertPopupCleanAtSize(t, tag+"-allow-folder", mAcc.View().Content, sz[0], sz[1], noColor)
				if !strings.Contains(pAllow, "+ Add Folder") || !strings.Contains(pAllow, "[Read-Only]") {
					t.Fatalf("%s allow-folder composer missing + Add Folder or [Read-Only]:\n%s", tag, pAllow)
				}
				mAcc = pressKey(t, mAcc, tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl})
				if !strings.Contains(stripDashboardANSI(mAcc.View().Content), "[Read & Write]") {
					t.Fatalf("%s Ctrl+T did not toggle to [Read & Write]:\n%s", tag, stripDashboardANSI(mAcc.View().Content))
				}
				mAccSuggest := typeAndPump(t, mAcc, "~/")
				pAccSuggest := assertPopupCleanAtSize(t, tag+"-access-composer-suggest", mAccSuggest.View().Content, sz[0], sz[1], noColor)
				if !strings.Contains(pAccSuggest, "alpha-dir") || !strings.Contains(pAccSuggest, "▎ Folder Rules") {
					t.Fatalf("%s access composer with suggestions should show alpha-dir and keep Folder Rules list visible:\n%s", tag, pAccSuggest)
				}
				assertVisualInvariantsForView(t, tag+"-access-composer-inv", mustDashboardModel(t, mAccSuggest), sz[0], sz[1], noColor)

				mAcc = pressKey(t, mAcc, tea.KeyPressMsg{Code: tea.KeyEsc})
				if strings.Contains(stripDashboardANSI(mAcc.View().Content), "+ Add Folder") {
					t.Fatalf("%s untouched inline folder composer should close on first Esc:\n%s", tag, stripDashboardANSI(mAcc.View().Content))
				}

				// 3b. Always Blocked inline folder composer ('a') with active directory suggestions across 3 widths (Color + NO_COLOR).
				var mBlk tea.Model = dashboard.NewModel(dashboard.Config{
					ConfigDir: configDir, CWD: home, HomeDir: home, Cols: sz[0], Rows: sz[1],
					InitialRoute: dashboard.RouteSharedBlocked, NoColor: &nc, Output: io.Discard, Deps: deps,
				})
				mBlk = runModelCmd(t, mBlk, mBlk.Init())
				mBlk = pressKey(t, mBlk, tea.KeyPressMsg{Code: 'a', Text: "a"})
				mBlk = typeAndPump(t, mBlk, "~/")
				pBlkSuggest := assertPopupCleanAtSize(t, tag+"-blocked-composer-suggest", mBlk.View().Content, sz[0], sz[1], noColor)
				if !strings.Contains(pBlkSuggest, "+ Block Folder") || !strings.Contains(pBlkSuggest, "alpha-dir") || !strings.Contains(pBlkSuggest, "▎ Global Always-Blocked Rules") {
					t.Fatalf("%s blocked composer with suggestions missing expected parts:\n%s", tag, pBlkSuggest)
				}
				assertVisualInvariantsForView(t, tag+"-blocked-composer-inv", mustDashboardModel(t, mBlk), sz[0], sz[1], noColor)

				// 3c. Isolation Presets right-pane inline folder composer ('Enter' -> 'a' + "~/") across 3 widths (both narrow stacked and wide split-pane).
				var mPrs tea.Model = dashboard.NewModel(dashboard.Config{
					ConfigDir: configDir, CWD: home, HomeDir: home, Cols: sz[0], Rows: sz[1],
					InitialRoute: dashboard.RouteSharedPresets, NoColor: &nc, Output: io.Discard, Deps: deps,
				})
				mPrs = runModelCmd(t, mPrs, mPrs.Init())
				mPrs = pressKey(t, mPrs, tea.KeyPressMsg{Code: tea.KeyEnter}) // focus right pane
				mPrs = pressKey(t, mPrs, tea.KeyPressMsg{Code: 'a', Text: "a"})
				mPrs = typeAndPump(t, mPrs, "~/")
				pPrsSuggest := assertPopupCleanAtSize(t, tag+"-presets-composer-suggest", mPrs.View().Content, sz[0], sz[1], noColor)
				if !strings.Contains(pPrsSuggest, "+ Add Folder") || !strings.Contains(pPrsSuggest, "alpha-dir") {
					t.Fatalf("%s presets composer with suggestions missing expected parts:\n%s", tag, pPrsSuggest)
				}
				assertVisualInvariantsForView(t, tag+"-presets-composer-inv", mustDashboardModel(t, mPrs), sz[0], sz[1], noColor)

				// 4. Switch Profile ('p') -> Create New Profile ('n') -> cycle Agent via Right arrow.
				mProf := pressKey(t, mAcc, tea.KeyPressMsg{Code: 'p', Text: "p"})
				_ = assertPopupCleanAtSize(t, tag+"-switch-profile", mProf.View().Content, sz[0], sz[1], noColor)
				mProf = pressKey(t, mProf, tea.KeyPressMsg{Code: 'n', Text: "n"})
				pNewProf := assertPopupCleanAtSize(t, tag+"-new-profile", mProf.View().Content, sz[0], sz[1], noColor)
				if !strings.Contains(pNewProf, "Create New Profile") {
					t.Fatalf("%s new-profile missing title:\n%s", tag, pNewProf)
				}
				mProf = pressKey(t, mProf, tea.KeyPressMsg{Code: tea.KeyTab})
				mProf = pressKey(t, mProf, tea.KeyPressMsg{Code: tea.KeyRight})
				if !strings.Contains(stripDashboardANSI(mProf.View().Content), "codex") {
					t.Fatalf("%s Right arrow on Agent field did not cycle to codex:\n%s", tag, stripDashboardANSI(mProf.View().Content))
				}

				// 5. Command Palette (':') — Setup Wizard is no longer row #1.
				mCmd := pressKey(t, mAcc, tea.KeyPressMsg{Code: ':', Text: ":"})
				pCmd := assertPopupCleanAtSize(t, tag+"-command-palette", mCmd.View().Content, sz[0], sz[1], noColor)
				if strings.Contains(pCmd, "▸ Run First-Run Setup Wizard") {
					t.Fatalf("%s Command Palette still highlights First-Run Setup Wizard as first item:\n%s", tag, pCmd)
				}
			})
		}
	}
}

func TestUXOverhaul_UniversalEditCapabilitiesAndRules(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "aide")
	sandboxYAML := strings.Join([]string{
		"never_allow:",
		"  - ~/.old-secret",
		"never_allow_env:",
		"  - OLD_BLOCKED_VAR",
		"sandboxes:",
		"  team-base:",
		"    readable_extra:",
		"      - ~/team-docs",
		"    env_allow:",
		"      - TEAM_OLD_VAR",
		"capabilities:",
		"  corp-tool:",
		"    description: Old corp tool",
		"    readable:",
		"      - ~/corp-ro",
		"",
	}, "\n")
	setupTwoProfileTestConfig(
		t,
		configDir,
		"",
		"match:\n  - path: ~/old-project\nsandbox:\n  readable_extra:\n    - ~/docs-ro\n  env_allow:\n    - OLD_ACCESS_VAR\n",
		"sandbox: team-base\ncapabilities:\n  - corp-tool\n",
	)
	if err := os.WriteFile(filepath.Join(configDir, "sandbox.yaml"), []byte(sandboxYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Tools & Integrations: edit & rename custom tool corp-tool -> corp-sdk ('e'), customize built-in ssh ('e') + reset ('R'), and confirm-delete in-use corp-sdk ('D' -> 'y').
	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		ProfileHint:  "work",
		InitialRoute: dashboard.RouteProfileTools,
		Deps:         testStubDeps(),
	})
	cur = runModelCmd(t, cur, cur.Init())

	// Switch to Custom category ('[') where corp-tool is selected, press 'e' to edit & rename to corp-sdk with extra Writable folder.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: '[', Text: "["})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'e', Text: "e"})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Edit Tool: corp-tool") {
		t.Fatalf("expected Edit Tool: corp-tool full-canvas editor:\n%s", cur.View().Content)
	}
	// Press 'm' to edit Name & Description, rename corp-tool -> corp-sdk and press Enter.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'm', Text: "m"})
	cur = clearTextAndType(t, cur, 12, "corp-sdk")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Edit Tool: corp-sdk") {
		t.Fatalf("expected custom tool renamed to corp-sdk:\n%s", cur.View().Content)
	}
	// Press 'A' to open + Add Folder in Read & Write mode, add ~/.cache/corp-sdk, close composer, Esc back to Catalog Mode.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'A', Text: "A"})
	cur = typeAndPump(t, cur, "~/.cache/corp-sdk")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc}) // close composer
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc}) // back to Catalog Mode

	// Filter for built-in "ssh" ("SSH keys"), press 'e' to add custom SSH port 2222 on Advanced tab, verify Customized badge, then reset with 'R'.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: '/', Text: "/"})
	cur = typeAndPump(t, cur, "SSH keys")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'e', Text: "e"})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Customize Built-In: ssh") {
		t.Fatalf("expected Customize Built-In: ssh:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"}) // SSH Ports
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = typeAndPump(t, cur, "22, 2222")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc}) // back to Catalog Mode
	plain := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "System · Customized") {
		t.Fatalf("expected System · Customized badge on ssh:\n%s", plain)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'R', Text: "R"})
	if strings.Contains(stripDashboardANSI(cur.View().Content), "System · Customized") {
		t.Fatalf("expected R to reset customized built-in ssh:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc}) // clear filter

	// Switch to default profile ('p' -> 'k' -> Enter), edit Access folder rule ('e') and toggle RO -> RW ('Space').
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'p', Text: "p"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'k', Text: "k"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})

	// Navigate via sidebar to Access & Isolation.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	// Cursor starts on first editable rule (~/docs-ro); press Space to flip RO -> RW, then 'e' to edit path to ~/docs-rw.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ' ', Text: " "})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "READ & WRITE") {
		t.Fatalf("expected Space to toggle folder rule to READ & WRITE:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'e', Text: "e"})
	cur = clearTextAndType(t, cur, 20, "~/docs-rw")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})

	// Switch to Access [Environment] tab (']') and edit OLD_ACCESS_VAR -> NEW_ACCESS_VAR inline ('e').
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'e', Text: "e"})
	cur = clearTextAndType(t, cur, 20, "NEW_ACCESS_VAR")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if accEnvPlain := stripDashboardANSI(cur.View().Content); !strings.Contains(accEnvPlain, "NEW_ACCESS_VAR") || strings.Contains(accEnvPlain, "OLD_ACCESS_VAR") {
		t.Fatalf("expected inline edit on Access [Environment] to replace OLD_ACCESS_VAR with NEW_ACCESS_VAR:\n%s", accEnvPlain)
	}

	// Navigate to General & Auto-Switch, focus rules (']'), press 'e' to edit ~/old-project -> ~/new-project.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'k', Text: "k"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'k', Text: "k"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'k', Text: "k"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'e', Text: "e"})
	cur = clearTextAndType(t, cur, 20, "~/new-project")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})

	// Navigate to Always Blocked (first Esc unwinds Auto-Switch Rules -> Profile Settings, second Esc -> Sidebar).
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})
	for range 4 {
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'e', Text: "e"})
	cur = clearTextAndType(t, cur, 20, "~/.new-secret")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	// Move to Always Blocked env rule OLD_BLOCKED_VAR and edit inline ('e') -> NEW_BLOCKED_VAR.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'e', Text: "e"})
	cur = clearTextAndType(t, cur, 24, "NEW_BLOCKED_VAR")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if blkEnvPlain := stripDashboardANSI(cur.View().Content); !strings.Contains(blkEnvPlain, "NEW_BLOCKED_VAR") || strings.Contains(blkEnvPlain, "OLD_BLOCKED_VAR") {
		t.Fatalf("expected inline edit on Always Blocked env to replace OLD_BLOCKED_VAR with NEW_BLOCKED_VAR:\n%s", blkEnvPlain)
	}

	// Navigate to Isolation Presets, rename team-base -> team-strict ('r'), then edit preset folder & env rules inline ('e').
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'r', Text: "r"})
	cur = clearTextAndType(t, cur, 20, "team-strict")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter}) // focus right panel (Folders)
	for range 5 {
		if viewHasCursorOnLine(stripDashboardANSI(cur.View().Content), "~/team-docs") {
			break
		}
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'e', Text: "e"})
	cur = clearTextAndType(t, cur, 20, "~/team-docs-v2")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if prsFldPlain := stripDashboardANSI(cur.View().Content); !strings.Contains(prsFldPlain, "~/team-docs-v2") || strings.Contains(prsFldPlain, "~/team-docs ") {
		t.Fatalf("expected inline edit on Isolation Presets folder to replace ~/team-docs with ~/team-docs-v2:\n%s", prsFldPlain)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"}) // Environment tab
	for range 5 {
		if viewHasCursorOnLine(stripDashboardANSI(cur.View().Content), "TEAM_OLD_VAR") {
			break
		}
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'e', Text: "e"})
	cur = clearTextAndType(t, cur, 20, "TEAM_NEW_VAR")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if prsEnvPlain := stripDashboardANSI(cur.View().Content); !strings.Contains(prsEnvPlain, "TEAM_NEW_VAR") || strings.Contains(prsEnvPlain, "TEAM_OLD_VAR") {
		t.Fatalf("expected inline edit on Isolation Presets env to replace TEAM_OLD_VAR with TEAM_NEW_VAR:\n%s", prsEnvPlain)
	}

	// Commit everything and verify disk persistence across profiles and sandbox.yaml!
	_ = commitViaReviewModal(t, cur)
	reloaded, err := config.LoadQuiet(configDir, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.Capabilities["corp-sdk"]; !ok {
		t.Fatalf("expected renamed corp-sdk in Capabilities, got %v", reloaded.Capabilities)
	}
	if !slices.Contains(reloaded.Contexts["work"].Capabilities, "corp-sdk") {
		t.Fatalf("expected work profile capability reference updated to corp-sdk, got %v", reloaded.Contexts["work"].Capabilities)
	}
	if reloaded.Contexts["work"].Sandbox == nil || reloaded.Contexts["work"].Sandbox.ProfileName != "team-strict" {
		t.Fatalf("expected work profile sandbox reference updated to team-strict, got %+v", reloaded.Contexts["work"].Sandbox)
	}
	if !slices.Contains(reloaded.Contexts["default"].Sandbox.Inline.WritableExtra, "~/docs-rw") {
		t.Fatalf("expected ~/docs-rw in default WritableExtra, got %v", reloaded.Contexts["default"].Sandbox.Inline.WritableExtra)
	}
	if !slices.Contains(reloaded.Contexts["default"].Sandbox.Inline.EnvAllow, "NEW_ACCESS_VAR") || slices.Contains(reloaded.Contexts["default"].Sandbox.Inline.EnvAllow, "OLD_ACCESS_VAR") {
		t.Fatalf("expected default EnvAllow updated to NEW_ACCESS_VAR, got %v", reloaded.Contexts["default"].Sandbox.Inline.EnvAllow)
	}
	if len(reloaded.Contexts["default"].Match) != 1 || reloaded.Contexts["default"].Match[0].Path != "~/new-project" {
		t.Fatalf("expected updated match rule ~/new-project, got %+v", reloaded.Contexts["default"].Match)
	}
	if !slices.Contains(reloaded.NeverAllow, "~/.new-secret") || slices.Contains(reloaded.NeverAllow, "~/.old-secret") {
		t.Fatalf("expected NeverAllow updated to ~/.new-secret, got %v", reloaded.NeverAllow)
	}
	if !slices.Contains(reloaded.NeverAllowEnv, "NEW_BLOCKED_VAR") || slices.Contains(reloaded.NeverAllowEnv, "OLD_BLOCKED_VAR") {
		t.Fatalf("expected NeverAllowEnv updated to NEW_BLOCKED_VAR, got %v", reloaded.NeverAllowEnv)
	}
	ts := reloaded.Sandboxes["team-strict"]
	if !slices.Contains(ts.ReadableExtra, "~/team-docs-v2") || slices.Contains(ts.ReadableExtra, "~/team-docs") {
		t.Fatalf("expected team-strict ReadableExtra updated to ~/team-docs-v2, got %v", ts.ReadableExtra)
	}
	if !slices.Contains(ts.EnvAllow, "TEAM_NEW_VAR") || slices.Contains(ts.EnvAllow, "TEAM_OLD_VAR") {
		t.Fatalf("expected team-strict EnvAllow updated to TEAM_NEW_VAR, got %v", ts.EnvAllow)
	}
}

func TestUXOverhaul_SingleGlobalCursorAndInPlaceSheetEditor(t *testing.T) {
	t.Parallel()

	home, configDir, deps := setupHeavyLayoutTestConfig(t)
	for _, r := range dashboard.AllRoutes() {
		var cur tea.Model = dashboard.NewModel(dashboard.Config{
			ConfigDir:    configDir,
			CWD:          home,
			HomeDir:      home,
			Cols:         120,
			Rows:         34,
			InitialRoute: r,
			Output:       io.Discard,
			Deps:         deps,
		})
		cur = runModelCmd(t, cur, cur.Init())

		// Unwind focus to FocusSidebar ('Esc'): canvas must hide its cursor completely (except embedded usageview if none).
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})
		if r != dashboard.RouteSystemUsage {
			canvasPlain := stripDashboardANSI(dashboard.RenderOnlyActiveCanvasForTest(mustDashboardModel(t, cur)))
			if strings.Contains(canvasPlain, "▸ ") {
				t.Fatalf("route %s still renders canvas cursor while Sidebar is focused:\n%s", r, canvasPlain)
			}
		}
	}

	// Verify PropertySheet in-place editing on Preferences & Mux renders right under Session Shortcuts & Behavior (above Terminal Multiplexer Integrations).
	var hlth tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		InitialRoute: dashboard.RouteSystemHealth,
		Output:       io.Discard,
		Deps:         deps,
	})
	hlth = runModelCmd(t, hlth, hlth.Init())
	hlth = pressKey(t, hlth, tea.KeyPressMsg{Code: '[', Text: "["}) // Preferences & Mux
	hlth = pressKey(t, hlth, tea.KeyPressMsg{Code: tea.KeyEnter})   // Edit row 1 (Prefix Shortcut)
	canvasLines := strings.Split(stripDashboardANSI(dashboard.RenderOnlyActiveCanvasForTest(mustDashboardModel(t, hlth))), "\n")
	editLine := findSubstrLineIndex(canvasLines, "Prefix Shortcut:", 0)
	muxHeaderLine := findSubstrLineIndex(canvasLines, "▎ Terminal Multiplexer Integrations", 0)
	if editLine < 0 || muxHeaderLine < 0 || editLine >= muxHeaderLine {
		t.Fatalf("expected inline editor for Prefix Shortcut (%d) rendered in-place above Terminal Multiplexer Integrations (%d):\n%s",
			editLine, muxHeaderLine, strings.Join(canvasLines, "\n"))
	}
}

func TestUXOverhaul_CommandPaletteRuleActionsOpenInlineComposer(t *testing.T) {
	t.Parallel()

	home, configDir, deps := setupHeavyLayoutTestConfig(t)
	cases := []struct {
		query     string
		wantRoute dashboard.Route
		wantSub   []string
	}{
		{"Allow Folder (path suggestions)", dashboard.RouteProfileAccess, []string{"+ Add Folder", "[Read-Only]"}},
		{"Block Folder on Active Profile", dashboard.RouteProfileAccess, []string{"+ Add Folder", "[Blocked]"}},
		{"Allow Environment Variable (key-only suggestions)", dashboard.RouteProfileAccess, []string{"+ Add Variable", "[Allow]"}},
		{"Block Environment Variable on Active Profile", dashboard.RouteProfileAccess, []string{"+ Add Variable", "[Block]"}},
		{"Block Folder Globally (All Profiles)", dashboard.RouteSharedBlocked, []string{"+ Block Folder", "Always Blocked › All Profiles"}},
	}

	for _, tc := range cases {
		var cur tea.Model = dashboard.NewModel(dashboard.Config{
			ConfigDir:    configDir,
			CWD:          home,
			HomeDir:      home,
			Cols:         120,
			Rows:         34,
			InitialRoute: dashboard.RouteProfileOverview,
			Output:       io.Discard,
			Deps:         deps,
		})
		cur = runModelCmd(t, cur, cur.Init())
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: ':', Text: ":"})
		cur = typeAndPump(t, cur, tc.query)
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})

		dm := mustDashboardModel(t, cur)
		if dm.ActiveRoute() != tc.wantRoute || dm.ActiveFocus() != dashboard.FocusCanvas {
			t.Fatalf("%q: route=%s focus=%v, want %s FocusCanvas", tc.query, dm.ActiveRoute(), dm.ActiveFocus(), tc.wantRoute)
		}
		plain := stripDashboardANSI(cur.View().Content)
		for _, w := range tc.wantSub {
			if !strings.Contains(plain, w) {
				t.Fatalf("%q: expected %q in inline composer view:\n%s", tc.query, w, plain)
			}
		}
	}
}
