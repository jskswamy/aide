package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

func TestCustomGuardDefs_DoesNotMutateGlobalRegistry(t *testing.T) {
	t.Cleanup(func() { _ = guards.SetCustomGuards(nil) })
	if err := guards.SetCustomGuards(map[string]guards.CustomGuardConfig{
		"existing-global": {Type: "default", Paths: []string{"~/.config/existing"}},
	}); err != nil {
		t.Fatal(err)
	}

	cfg := &Config{
		GuardTypes: map[string]GuardType{
			"team-internal": {Behavior: "opt-in"},
		},
		CustomGuards: map[string]CustomGuard{
			"audit-logs": {Type: "default", Paths: []string{"~/.config/audit"}},
			"team-vault": {Type: "team-internal", Paths: []string{"~/.config/team-vault"}, Allowed: []string{"~/.config/team-vault/pub"}},
		},
	}

	defs, err := CustomGuardDefs(cfg)
	if err != nil {
		t.Fatalf("CustomGuardDefs() error = %v", err)
	}
	if defs["audit-logs"].Type != "default" {
		t.Errorf("audit-logs.Type = %q, want default", defs["audit-logs"].Type)
	}
	if defs["team-vault"].Type != "opt-in" {
		t.Errorf("team-vault.Type = %q, want opt-in", defs["team-vault"].Type)
	}
	if got := guards.CustomGuardConfigs(); len(got) != 1 || got["existing-global"].Type != "default" {
		t.Errorf("global registry mutated: %v", got)
	}

	if defs, err := CustomGuardDefs(nil); err != nil || defs != nil {
		t.Errorf("CustomGuardDefs(nil) = (%v, %v), want (nil, nil)", defs, err)
	}

	invalid := &Config{
		CustomGuards: map[string]CustomGuard{
			"bad": {Type: "compliance", Paths: []string{"~/.x"}},
		},
	}
	if _, err := CustomGuardDefs(invalid); err == nil || !strings.Contains(err.Error(), "guard") {
		t.Errorf("CustomGuardDefs(invalid) error = %v, want guard error", err)
	}
}

func TestLoad_RegistersCustomGuards(t *testing.T) {
	t.Cleanup(func() { _ = guards.SetCustomGuards(nil) })
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "profiles", "work.yaml"), "agent: claude\nconfig_dir_name: work\n")
	writeFile(t, filepath.Join(dir, "sandbox.yaml"), `guard_types:
  team-internal:
    behavior: opt-in
    description: Team credential stores
custom_guards:
  audit-logs:
    type: default
    paths: ["~/.config/audit"]
  team-vault:
    type: team-internal
    paths: ["~/.config/team-vault"]
`)

	if _, err := Load(dir, ""); err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if g, ok := guards.GuardByName("audit-logs"); !ok || g.Type() != "default" {
		t.Errorf("audit-logs = %v, %v; want registered default guard", g, ok)
	}
	if g, ok := guards.GuardByName("team-vault"); !ok || g.Type() != "opt-in" {
		t.Errorf("team-vault = %v, %v; want opt-in via guard_types", g, ok)
	}
}

func TestLoad_RejectsInvalidCustomGuards(t *testing.T) {
	t.Cleanup(func() { _ = guards.SetCustomGuards(nil) })
	for name, sandboxYAML := range map[string]string{
		"unknown type":   "custom_guards:\n  x:\n    type: compliance\n    paths: [\"~/.x\"]\n",
		"bad behavior":   "guard_types:\n  compliance:\n    behavior: always\ncustom_guards:\n  x:\n    type: compliance\n    paths: [\"~/.x\"]\n",
		"built-in type":  "guard_types:\n  default:\n    behavior: opt-in\n",
		"built-in guard": "custom_guards:\n  base:\n    paths: [\"~/.x\"]\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "sandbox.yaml"), sandboxYAML)
			_, err := Load(dir, "")
			if err == nil || !strings.Contains(err.Error(), "guard") {
				t.Errorf("Load() error = %v, want a guard error", err)
			}
		})
	}
}
