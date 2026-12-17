package mux

import (
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/config"
)

func TestRexAideLua_IncludesMenuAndStatusActions(t *testing.T) {
	t.Parallel()
	lua := RexAideLua()

	for _, tok := range []string{
		// Existing Command Palette actions remain intact.
		"aide_capabilities",
		"aide_sandbox",
		"aide_gateway",
		"aide_harness",
		"aide_diagnostics",
		"aide_reload",
		// New in-pane modal triggers.
		`"aide_menu"`,
		`"aide_status"`,
		`"session"`,
		`"open"`,
		`open_modal_in_pane(ctx, "permissions", "")`,
		`open_modal_in_pane(ctx, "status", "")`,
	} {
		if !strings.Contains(lua, tok) {
			t.Errorf("RexAideLua missing %q", tok)
		}
	}
}

func TestRexAideLuaWithConfig_BindsMenuAndInfoKeys(t *testing.T) {
	t.Parallel()
	cfg := &config.MuxIntegrationConfig{
		Prefix: "ctrl+a>a",
		Keys: config.KeyBindings{
			Capabilities: "c",
			Menu:         "m",
			Info:         "i",
		},
	}
	lua := RexAideLuaWithConfig(cfg)
	for _, want := range []string{
		`aide_capabilities = "ctrl+a>a>c",`,
		`aide_menu = "ctrl+a>a>m",`,
		`aide_status = "ctrl+a>a>i",`,
		`"aide_menu",`,
		`"aide_status",`,
	} {
		if !strings.Contains(lua, want) {
			t.Errorf("RexAideLuaWithConfig missing %q:\n%s", want, lua)
		}
	}
}

func TestRexAideLua_OmitsRetiredResumeFlags(t *testing.T) {
	t.Parallel()
	lua := RexAideLua()
	for _, retired := range []string{"--context", "--auth", "--yolo", "--no-yolo"} {
		if strings.Contains(lua, retired) {
			t.Errorf("RexAideLua must not contain retired resume flag %q", retired)
		}
	}
	for _, kept := range []string{"--profile", "--agent", "--gateway", "--auto-approve", "--no-auto-approve"} {
		if !strings.Contains(lua, kept) {
			t.Errorf("RexAideLua missing kept resume flag %q", kept)
		}
	}
}
