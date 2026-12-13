package dashboard

import (
	"slices"
	"testing"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

func findProtectionRow(t *testing.T, rows []tui.PropertyRow, id string) tui.PropertyRow {
	t.Helper()
	for _, r := range rows {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("protection row %q not found in %d rows", id, len(rows))
	return tui.PropertyRow{}
}

func TestAccessView_NixOptInAllowPolarityAndCustomOptInDenyPolarity(t *testing.T) {
	// Register a custom opt-in DENY guard for this test and clean up afterwards.
	prevCustom := guards.CustomGuardConfigs()
	t.Cleanup(func() {
		if err := guards.SetCustomGuards(prevCustom); err != nil {
			t.Errorf("restore custom guards: %v", err)
		}
	})
	if err := guards.SetCustomGuards(map[string]guards.CustomGuardConfig{
		"team-vault": {
			Type:        "opt-in",
			Description: "Block team vault secrets",
			Paths:       []string{"~/.team-vault"},
		},
	}); err != nil {
		t.Fatalf("SetCustomGuards: %v", err)
	}

	sp := &config.SandboxPolicy{}
	state := &dashboardState{}
	panel := newPolicyPanel(state, tui.DefaultTheme(), "test-")
	mutate := func(fn func(*config.SandboxPolicy) error) error {
		return fn(sp)
	}

	// 1. Default state: nix guard is off -> [x] protected (blocked);
	//    custom opt-in deny guard "team-vault" is off -> [ ] off (normal polarity).
	panel.syncProtections(sp, false, mutate)
	nixRow := findProtectionRow(t, panel.protSheet.Rows(), "pr-guard-nix")
	if !nixRow.BoolVal {
		t.Errorf("nix row BoolVal = false when nix guard inactive, want true (protected)")
	}
	if nixRow.Badge != "protected (blocked)" {
		t.Errorf("nix row Badge = %q, want %q", nixRow.Badge, "protected (blocked)")
	}
	if nixRow.Label != "Nix daemon & environment" {
		t.Errorf("nix row Label = %q, want %q", nixRow.Label, "Nix daemon & environment")
	}

	vaultRow := findProtectionRow(t, panel.protSheet.Rows(), "pr-guard-team-vault")
	if vaultRow.BoolVal {
		t.Errorf("custom opt-in deny guard BoolVal = true when inactive, want false (normal polarity)")
	}
	if vaultRow.Badge != "off" {
		t.Errorf("custom opt-in deny guard Badge = %q, want %q", vaultRow.Badge, "off")
	}

	// 2. Uncheck nix protection (protect=false) -> enables nix guard in policy ->
	//    [ ] unprotected (Nix allowed).
	if err := nixRow.OnToggle(false); err != nil {
		t.Fatalf("nixRow.OnToggle(false): %v", err)
	}
	if !slices.Contains(sp.GuardsExtra, "nix") {
		t.Fatalf("expected 'nix' in GuardsExtra after unchecking protection, got %+v", sp)
	}
	panel.syncProtections(sp, false, mutate)
	nixRow = findProtectionRow(t, panel.protSheet.Rows(), "pr-guard-nix")
	if nixRow.BoolVal {
		t.Errorf("nix row BoolVal = true when nix guard active, want false (unprotected)")
	}
	if nixRow.Badge != "unprotected (Nix allowed)" {
		t.Errorf("nix row Badge = %q, want %q", nixRow.Badge, "unprotected (Nix allowed)")
	}

	// 3. Check custom opt-in deny guard (enable=true) -> enables team-vault ->
	//    [x] protected.
	if err := vaultRow.OnToggle(true); err != nil {
		t.Fatalf("vaultRow.OnToggle(true): %v", err)
	}
	panel.syncProtections(sp, false, mutate)
	vaultRow = findProtectionRow(t, panel.protSheet.Rows(), "pr-guard-team-vault")
	if !vaultRow.BoolVal || vaultRow.Badge != "protected" {
		t.Errorf("custom opt-in deny guard after enable = (%v, %q), want (true, \"protected\")", vaultRow.BoolVal, vaultRow.Badge)
	}
}
