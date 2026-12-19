package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/jskswamy/aide/internal/trust"
)

func boolPtr(b bool) *bool { return &b }

func TestMergeProjectOverrides_LocalScalarsWin(t *testing.T) {
	inherited := &ProjectOverride{Agent: "claude", Profile: "work", Yolo: boolPtr(true)}
	local := &ProjectOverride{Agent: "codex", Yolo: boolPtr(false)}

	got := MergeProjectOverrides(inherited, local)
	if got.Agent != "codex" {
		t.Errorf("Agent = %q, want codex (local wins)", got.Agent)
	}
	if got.Profile != "work" {
		t.Errorf("unset local scalars should keep inherited: profile=%q", got.Profile)
	}
	if got.Yolo == nil || *got.Yolo {
		t.Errorf("Yolo = %v, want false (local wins)", got.Yolo)
	}
}

func TestMergeProjectOverrides_CapabilitiesStableUnion(t *testing.T) {
	inherited := &ProjectOverride{Capabilities: []string{"go", "docker"}}
	local := &ProjectOverride{Capabilities: []string{"node", "go"}}
	got := MergeProjectOverrides(inherited, local)
	if want := []string{"go", "docker", "node"}; !reflect.DeepEqual(got.Capabilities, want) {
		t.Errorf("Capabilities = %v, want %v", got.Capabilities, want)
	}
}

// Ratified: a worktree's disabled_capabilities may subtract inherited
// capabilities; a local capability re-enables one the main checkout
// disabled.
func TestMergeProjectOverrides_LocalDisabledSubtractsInherited(t *testing.T) {
	inherited := &ProjectOverride{Capabilities: []string{"go", "docker"}, DisabledCapabilities: []string{"aws"}}
	local := &ProjectOverride{Capabilities: []string{"aws"}, DisabledCapabilities: []string{"docker"}}
	got := MergeProjectOverrides(inherited, local)
	if want := []string{"go", "aws"}; !reflect.DeepEqual(got.Capabilities, want) {
		t.Errorf("Capabilities = %v, want %v", got.Capabilities, want)
	}
	if want := []string{"docker"}; !reflect.DeepEqual(got.DisabledCapabilities, want) {
		t.Errorf("DisabledCapabilities = %v, want %v", got.DisabledCapabilities, want)
	}
}

func TestMergeProjectOverrides_EnvKeyWise(t *testing.T) {
	inherited := &ProjectOverride{Env: map[string]string{"A": "main", "B": "main"}}
	local := &ProjectOverride{Env: map[string]string{"B": "local", "C": "local"}}
	got := MergeProjectOverrides(inherited, local)
	want := map[string]string{"A": "main", "B": "local", "C": "local"}
	if !reflect.DeepEqual(got.Env, want) {
		t.Errorf("Env = %v, want %v", got.Env, want)
	}
	if inherited.Env["B"] != "main" {
		t.Error("merge must not modify the inherited layer")
	}
}

func TestMergeProjectOverrides_SandboxKeepsOverrideSemantics(t *testing.T) {
	inherited := &ProjectOverride{Sandbox: &SandboxPolicy{
		WritableExtra: []string{"/main/a"},
		Denied:        []string{"/main/denied"},
		Network:       &NetworkPolicy{Mode: "unrestricted"},
	}}
	local := &ProjectOverride{Sandbox: &SandboxPolicy{
		WritableExtra: []string{"/wt/b", "/main/a"},
		Network:       &NetworkPolicy{Mode: "none"},
	}}
	got := MergeProjectOverrides(inherited, local)
	if want := []string{"/main/a", "/wt/b"}; !reflect.DeepEqual(got.Sandbox.WritableExtra, want) {
		t.Errorf("WritableExtra = %v, want %v (additive)", got.Sandbox.WritableExtra, want)
	}
	if want := []string{"/main/denied"}; !reflect.DeepEqual(got.Sandbox.Denied, want) {
		t.Errorf("Denied = %v, want inherited %v", got.Sandbox.Denied, want)
	}
	if got.Sandbox.Network == nil || got.Sandbox.Network.Mode != "none" {
		t.Errorf("Network = %+v, want local none", got.Sandbox.Network)
	}
}

func TestMergeProjectOverrides_NilLayers(t *testing.T) {
	if MergeProjectOverrides(nil, nil) != nil {
		t.Error("nil + nil should be nil")
	}
	local := &ProjectOverride{Agent: "codex"}
	if got := MergeProjectOverrides(nil, local); got == nil || got.Agent != "codex" {
		t.Errorf("nil + local = %+v", got)
	}
}

// Relative paths are interpreted against the checkout holding the
// declaring file, never the shell's current directory.
func TestRewriteRelativePaths(t *testing.T) {
	root := filepath.FromSlash("/repos/main")
	po := &ProjectOverride{Sandbox: &SandboxPolicy{
		Writable:      []string{"build", "/abs/out"},
		WritableExtra: []string{"./cache", "~/.npm", "{{ .project_root }}/x", "$HOME/y"},
		ReadableExtra: []string{"../shared"},
		DeniedExtra:   []string{"secrets/*.pem"},
	}}
	rewriteRelativePaths(po, root)
	sb := po.Sandbox
	check := func(field string, got, want []string) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v, want %v", field, got, want)
		}
	}
	check("Writable", sb.Writable, []string{filepath.Join(root, "build"), "/abs/out"})
	check("WritableExtra", sb.WritableExtra, []string{filepath.Join(root, "cache"), "~/.npm", "{{ .project_root }}/x", "$HOME/y"})
	check("ReadableExtra", sb.ReadableExtra, []string{filepath.Join(root, "../shared")})
	check("DeniedExtra", sb.DeniedExtra, []string{filepath.Join(root, "secrets/*.pem")})
}

func TestDropProjectConfig_ClearsEverything(t *testing.T) {
	c := &Config{
		ProjectOverride:       &ProjectOverride{Agent: "claude"},
		ProjectLayers:         []ProjectLayer{{Path: "/a/.aide.yaml"}},
		ProjectConfigErr:      errors.New("boom"),
		ProjectConfigWarnings: []string{"warn"},
	}
	c.DropProjectConfig()
	if c.ProjectOverride != nil || c.ProjectLayers != nil || c.ProjectConfigErr != nil || c.ProjectConfigWarnings != nil {
		t.Errorf("DropProjectConfig left state behind: %+v", c)
	}
}

func TestProjectFileSetting_LastAcceptedLayerWithTheSettingWins(t *testing.T) {
	hasAgent := func(po *ProjectOverride) bool { return po.Agent != "" }
	c := &Config{
		ProjectConfigPath: "/fallback/.aide.yaml",
		ProjectLayers: []ProjectLayer{
			{Path: "/main/.aide.yaml", Override: &ProjectOverride{Agent: "claude"}},
			{Path: "/wt/.aide.yaml", Override: &ProjectOverride{}},
			{Path: "/rejected/.aide.yaml", Override: &ProjectOverride{Agent: "codex"}, Rejected: true},
		},
	}
	if got := c.ProjectFileSetting(hasAgent); got != "/main/.aide.yaml" {
		t.Errorf("ProjectFileSetting = %q, want the last accepted layer that sets it", got)
	}
	if got := c.ProjectFileSetting(func(*ProjectOverride) bool { return false }); got != "/fallback/.aide.yaml" {
		t.Errorf("ProjectFileSetting with no match = %q, want ProjectConfigPath", got)
	}
}

func TestMergeProjectOverrides_NilSides(t *testing.T) {
	if got := MergeProjectOverrides(nil, nil); got != nil {
		t.Errorf("both nil = %+v, want nil", got)
	}
	po := &ProjectOverride{Agent: "claude", MCPServers: []string{"a"}}
	if got := MergeProjectOverrides(nil, po); got.Agent != "claude" {
		t.Errorf("nil base: Agent = %q", got.Agent)
	}
	if got := MergeProjectOverrides(po, nil); got.Agent != "claude" {
		t.Errorf("nil top: Agent = %q", got.Agent)
	}
}

func TestMergeProjectOverrides_MCPServersAndVariants(t *testing.T) {
	base := &ProjectOverride{MCPServers: []string{"a"}, CapabilityVariants: map[string][]string{"go": {"1.22"}, "node": {"20"}}}
	top := &ProjectOverride{MCPServers: []string{"b"}, CapabilityVariants: map[string][]string{"go": {"1.23"}}}
	got := MergeProjectOverrides(base, top)
	if !reflect.DeepEqual(got.MCPServers, []string{"b"}) {
		t.Errorf("MCPServers = %v, want the local list to replace", got.MCPServers)
	}
	want := map[string][]string{"go": {"1.23"}, "node": {"20"}}
	if !reflect.DeepEqual(got.CapabilityVariants, want) {
		t.Errorf("CapabilityVariants = %v, want %v", got.CapabilityVariants, want)
	}
}

func TestMergeProjectOverrides_SandboxFields(t *testing.T) {
	no, yes := boolPtr(false), boolPtr(true)
	base := &ProjectOverride{Sandbox: &SandboxPolicy{
		Writable: []string{"/w"}, WritableExtra: []string{"/we"}, Network: &NetworkPolicy{}, AllowSubprocess: yes,
	}}
	top := &ProjectOverride{Sandbox: &SandboxPolicy{
		Writable: []string{"/w2"}, Readable: []string{"/r"}, Denied: []string{"/d"}, Guards: []string{"g"},
		WritableExtra: []string{"/we2"}, ReadableExtra: []string{"/re"}, DeniedExtra: []string{"/de"},
		GuardsExtra: []string{"ge"}, Unguard: []string{"ug"}, Allow: []string{"al"},
		AllowSubprocess: no, CleanEnv: yes,
	}}
	got := MergeProjectOverrides(base, top).Sandbox
	if !reflect.DeepEqual(got.Writable, []string{"/w2"}) || !reflect.DeepEqual(got.WritableExtra, []string{"/we", "/we2"}) {
		t.Errorf("writable: replace/extend wrong: %v %v", got.Writable, got.WritableExtra)
	}
	if !reflect.DeepEqual(got.Readable, []string{"/r"}) || !reflect.DeepEqual(got.Denied, []string{"/d"}) || !reflect.DeepEqual(got.Guards, []string{"g"}) {
		t.Errorf("replaced lists wrong: %v %v %v", got.Readable, got.Denied, got.Guards)
	}
	if !reflect.DeepEqual(got.ReadableExtra, []string{"/re"}) || !reflect.DeepEqual(got.DeniedExtra, []string{"/de"}) ||
		!reflect.DeepEqual(got.GuardsExtra, []string{"ge"}) || !reflect.DeepEqual(got.Unguard, []string{"ug"}) || !reflect.DeepEqual(got.Allow, []string{"al"}) {
		t.Errorf("extra lists wrong: %+v", got)
	}
	if got.Network == nil {
		t.Error("inherited Network was dropped")
	}
	if got.AllowSubprocess == nil || *got.AllowSubprocess || got.CleanEnv == nil || !*got.CleanEnv {
		t.Errorf("scalar pointers: AllowSubprocess=%v CleanEnv=%v", got.AllowSubprocess, got.CleanEnv)
	}
}

func TestMergeProjectOverrides_SandboxOneSided(t *testing.T) {
	p := &SandboxPolicy{WritableExtra: []string{"/x"}}
	if got := MergeProjectOverrides(&ProjectOverride{Sandbox: p}, &ProjectOverride{}).Sandbox; !reflect.DeepEqual(got.WritableExtra, []string{"/x"}) || got == p {
		t.Errorf("inherited-only sandbox: want a copy of the policy, got %+v (same pointer: %v)", got, got == p)
	}
	off := &SandboxPolicy{Disabled: true}
	if got := MergeProjectOverrides(&ProjectOverride{Sandbox: p}, &ProjectOverride{Sandbox: off}).Sandbox; !got.Disabled {
		t.Error("sandbox: false in the worktree must stand")
	}
}

func TestMergeProjectOverrides_PreferencesAndStatusline(t *testing.T) {
	yes, no := boolPtr(true), boolPtr(false)
	base := &ProjectOverride{
		Preferences: &Preferences{
			ShowInfo:        ShowInfoBool(true),
			InfoStyle:       "compact",
			LaunchpadLayout: LaunchpadLayoutInline,
			Yolo:            yes,
			PromptGateway: yes,
			Prefix:        "ctrl+a",
			Bindings:      &KeyBindings{Menu: "p", Capabilities: "k", Sandbox: "x"},
			TUIKey:        "ctrl+k",
			ReloadKey:     "ctrl+]>r",
		},
		Statusline: &StatuslineConfig{Order: []string{"sandbox"}},
	}
	top := &ProjectOverride{
		Preferences: &Preferences{
			ShowInfo:        ShowInfoBool(false),
			InfoDetail:      "full",
			LaunchpadLayout: LaunchpadLayoutFullscreen,
			PromptGateway:   no,
			Prefix:        "ctrl+g",
			Bindings:      &KeyBindings{Menu: "m", Reload: "ctrl+r"},
			TUIKey:        "ctrl+\\",
			ReloadKey:     "ctrl+a>ctrl+r",
		},
		Statusline: &StatuslineConfig{Order: []string{"caps", "sandbox", "gateway"}},
	}
	got := MergeProjectOverrides(base, top)
	p := got.Preferences
	if p.ShowInfo == nil || *p.ShowInfo != ShowInfoOff || p.InfoStyle != "compact" || p.InfoDetail != "full" || p.LaunchpadLayout != LaunchpadLayoutFullscreen || p.Yolo == nil || !*p.Yolo || p.PromptGateway == nil || *p.PromptGateway || p.Prefix != "ctrl+g" || p.TUIKey != "ctrl+\\" || p.ReloadKey != "ctrl+a>ctrl+r" {
		t.Errorf("Preferences = %+v", p)
	}
	if p.Bindings == nil || p.Bindings.Menu != "m" || p.Bindings.Capabilities != "k" || p.Bindings.Sandbox != "x" || p.Bindings.Reload != "ctrl+r" {
		t.Errorf("Preferences.Bindings = %+v", p.Bindings)
	}
	// When top omits prefix/bindings/tui_key/reload_key/launchpad_layout, inherited values are kept.
	kept := MergeProjectOverrides(base, &ProjectOverride{Preferences: &Preferences{ShowInfo: ShowInfoBool(false)}})
	if kept.Preferences.Prefix != "ctrl+a" || kept.Preferences.Bindings == nil || kept.Preferences.Bindings.Menu != "p" || kept.Preferences.TUIKey != "ctrl+k" || kept.Preferences.ReloadKey != "ctrl+]>r" || kept.Preferences.LaunchpadLayout != LaunchpadLayoutInline {
		t.Errorf("kept Preferences = %+v", kept.Preferences)
	}
	if !reflect.DeepEqual(got.Statusline.Order, []string{"caps", "sandbox", "gateway"}) {
		t.Errorf("Statusline.Order = %v, want the local order", got.Statusline.Order)
	}
	if got.Statusline.Gateway == nil || got.Statusline.Gateway.Disabled == nil || *got.Statusline.Gateway.Disabled {
		t.Errorf("Statusline.Gateway = %+v, want Disabled=false when listed in local order", got.Statusline.Gateway)
	}
	// A side with neither set stays unset.
	if m := MergeProjectOverrides(&ProjectOverride{}, &ProjectOverride{}); m.Preferences != nil || m.Statusline != nil {
		t.Errorf("empty merge invented preferences/statusline: %+v", m)
	}
}

func TestMergeProjectOverrides_SandboxEnvLocksAndDeepClone(t *testing.T) {
	yes, no := boolPtr(true), boolPtr(false)
	base := &ProjectOverride{
		Sandbox: &SandboxPolicy{
			EnvAllow: []string{"APP_OK", "ANTHROPIC_API_KEY", "AWS_PROFILE"},
			EnvDeny:  []string{"INHERITED_DENY"},
			CleanEnv: yes,
		},
	}
	top := &ProjectOverride{
		Sandbox: &SandboxPolicy{
			EnvAllow:        []string{"LOCAL_OK", "SOPS_*", "HERDR_*", "*"},
			EnvDeny:         []string{"LOCAL_DENY_*"},
			CleanEnv:        no, // attempt to weaken true -> false
			Network:         &NetworkPolicy{Mode: "outbound", AllowPorts: []int{443}},
			AllowSubprocess: no,
		},
	}
	got := MergeProjectOverrides(base, top).Sandbox

	// CleanEnv true must never be downgraded to false.
	if got.CleanEnv == nil || !*got.CleanEnv {
		t.Fatalf("CleanEnv = %v, want true (locked across layers)", got.CleanEnv)
	}
	// EnvDeny is merged monotonically.
	if !reflect.DeepEqual(got.EnvDeny, []string{"INHERITED_DENY", "LOCAL_DENY_*"}) {
		t.Errorf("EnvDeny = %v, want [INHERITED_DENY LOCAL_DENY_*]", got.EnvDeny)
	}
	// EnvAllow strips pinned, cloud/mux, and invalid "*" patterns.
	if !reflect.DeepEqual(got.EnvAllow, []string{"APP_OK", "LOCAL_OK"}) {
		t.Errorf("EnvAllow = %v, want [APP_OK LOCAL_OK]", got.EnvAllow)
	}
	// Network, AllowSubprocess, CleanEnv pointers must be deep-cloned.
	if got.Network == top.Sandbox.Network || got.AllowSubprocess == top.Sandbox.AllowSubprocess || got.CleanEnv == base.Sandbox.CleanEnv {
		t.Errorf("merged SandboxPolicy shares pointers with input layers")
	}
	got.Network.AllowPorts[0] = 80
	if top.Sandbox.Network.AllowPorts[0] != 443 {
		t.Errorf("mutating merged AllowPorts mutated input slice")
	}
}

func TestGateProjectOverride_DropsUntrustedAndKeepsTrusted(t *testing.T) {
	// Nil config should be a safe no-op.
	var nilCfg *Config
	nilCfg.GateProjectOverride(nil)

	dir := t.TempDir()
	projFile := filepath.Join(dir, ".aide.yaml")
	raw := []byte("preferences:\n  show_info: off\n  prefix: ctrl+x\n")
	if err := os.WriteFile(projFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	store := trust.NewStore(t.TempDir())
	c := &Config{
		ProjectConfigPath: projFile,
		ProjectOverride: &ProjectOverride{
			Preferences: &Preferences{ShowInfo: ShowInfoModePtr(ShowInfoOff), Prefix: "ctrl+x"},
		},
	}
	c.GateProjectOverride(store)
	if c.ProjectOverride != nil {
		t.Fatalf("expected untrusted ProjectOverride to be gated out, got %+v", c.ProjectOverride)
	}
	if len(c.ProjectLayers) != 1 || !c.ProjectLayers[0].Rejected {
		t.Fatalf("expected single rejected layer, got %+v", c.ProjectLayers)
	}

	// Once trusted, re-gating restores ProjectOverride from trusted layers.
	canonical, err := trust.CanonicalPath(projFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Trust(canonical, raw); err != nil {
		t.Fatal(err)
	}
	c.GateProjectOverride(store)
	if c.ProjectOverride == nil || c.ProjectOverride.Preferences == nil || c.ProjectOverride.Preferences.Prefix != "ctrl+x" {
		t.Fatalf("expected trusted ProjectOverride to apply, got %+v", c.ProjectOverride)
	}

	// Parse error drops project config completely.
	c.ProjectConfigErr = errors.New("bad yaml")
	c.GateProjectOverride(store)
	if c.ProjectOverride != nil || c.ProjectLayers != nil || c.ProjectConfigErr != nil {
		t.Fatalf("expected broken ProjectConfigErr to drop project config, got %+v", c)
	}
}
