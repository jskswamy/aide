package config_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/schemas"
	"gopkg.in/yaml.v3"
)

func TestConfig_UnmarshalFull(t *testing.T) {
	input := `
agents:
  claude:
    binary: claude
profiles:
  personal:
    agent: claude
    secret: personal
    env:
      ANTHROPIC_API_KEY: "sk-test"
    mcp_servers: [git, context7]
default_profile: personal
`
	var cfg config.Config
	if err := yaml.Unmarshal([]byte(input), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(cfg.Agents) != 1 {
		t.Errorf("len(Agents) = %d, want 1", len(cfg.Agents))
	}
	if cfg.Agents["claude"].Binary != "claude" {
		t.Errorf("Agents[claude].Binary = %q, want %q", cfg.Agents["claude"].Binary, "claude")
	}
	if len(cfg.Contexts) != 1 {
		t.Errorf("len(Contexts) = %d, want 1", len(cfg.Contexts))
	}
	ctx := cfg.Contexts["personal"]
	if ctx.Agent != "claude" {
		t.Errorf("Context.Agent = %q, want %q", ctx.Agent, "claude")
	}
	if ctx.Secret != "personal" {
		t.Errorf("Context.Secret = %q, want %q", ctx.Secret, "personal")
	}
	if cfg.DefaultContext != "personal" {
		t.Errorf("DefaultContext = %q, want %q", cfg.DefaultContext, "personal")
	}
}

func TestConfig_UnmarshalFull_RoundTrip(t *testing.T) {
	allowSub := true
	cleanEnv := false
	original := config.Config{
		Agents: map[string]config.AgentDef{
			"claude": {Binary: "claude"},
		},
		MCPServers: config.MCPServerMap{
			"git": {
				Command: "git-mcp",
				Args:    []string{"--verbose"},
				Env:     map[string]string{"GIT_DIR": "/tmp"},
			},
		},
		Contexts: map[string]config.Context{
			"work": {
				Agent:      "claude",
				Secret:     "work",
				Env:        map[string]string{"ORG": "acme"},
				MCPServers: []string{"git"},
				Match: []config.MatchRule{
					{Remote: "github.com/acme/*"},
				},
				Sandbox: &config.SandboxRef{Inline: &config.SandboxPolicy{
					Writable:        []string{"/tmp"},
					Readable:        []string{"/etc"},
					Denied:          []string{"/root"},
					Network:         &config.NetworkPolicy{Mode: "outbound"},
					AllowSubprocess: &allowSub,
					CleanEnv:        &cleanEnv,
				}},
			},
		},
		DefaultContext: "work",
	}

	data, err := yaml.Marshal(&original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded config.Config
	if err := yaml.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if decoded.Agents["claude"].Binary != "claude" {
		t.Errorf("Agents[claude].Binary = %q, want %q", decoded.Agents["claude"].Binary, "claude")
	}
	if len(decoded.MCPServers) == 0 {
		t.Fatal("MCPServers is empty")
	}
	if decoded.MCPServers["git"].Command != "git-mcp" {
		t.Errorf("MCPServers[git].Command = %q, want %q", decoded.MCPServers["git"].Command, "git-mcp")
	}

	ctx := decoded.Contexts["work"]
	if ctx.Agent != "claude" {
		t.Errorf("Context.Agent = %q, want %q", ctx.Agent, "claude")
	}
	if ctx.Sandbox == nil {
		t.Fatal("Sandbox is nil")
	}
	if ctx.Sandbox.Inline == nil {
		t.Fatal("Sandbox.Inline is nil")
	}
	if ctx.Sandbox.Inline.Network == nil || ctx.Sandbox.Inline.Network.Mode != "outbound" {
		t.Errorf("Sandbox.Inline.Network.Mode = %v, want %q", ctx.Sandbox.Inline.Network, "outbound")
	}
	if ctx.Sandbox.Inline.AllowSubprocess == nil || *ctx.Sandbox.Inline.AllowSubprocess != true {
		t.Errorf("Sandbox.Inline.AllowSubprocess = %v, want true", ctx.Sandbox.Inline.AllowSubprocess)
	}
	if ctx.Sandbox.Inline.CleanEnv == nil || *ctx.Sandbox.Inline.CleanEnv != false {
		t.Errorf("Sandbox.Inline.CleanEnv = %v, want false", ctx.Sandbox.Inline.CleanEnv)
	}
	if len(ctx.MCPServers) != 1 || ctx.MCPServers[0] != "git" {
		t.Errorf("ctx.MCPServers = %v, want [git]", ctx.MCPServers)
	}
	if decoded.DefaultContext != "work" {
		t.Errorf("DefaultContext = %q, want %q", decoded.DefaultContext, "work")
	}
}

func TestConfig_EmptyYAML(t *testing.T) {
	var cfg config.Config
	if err := yaml.Unmarshal([]byte(""), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(cfg.Agents) != 0 || len(cfg.Contexts) != 0 {
		t.Errorf("expected empty Agents/Contexts for empty YAML, got %d/%d", len(cfg.Agents), len(cfg.Contexts))
	}
}

func TestMatchRule_RemoteOnly(t *testing.T) {
	input := `remote: "github.com/org/*"`
	var rule config.MatchRule
	if err := yaml.Unmarshal([]byte(input), &rule); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if rule.Remote != "github.com/org/*" {
		t.Errorf("Remote = %q, want %q", rule.Remote, "github.com/org/*")
	}
	if rule.Path != "" {
		t.Errorf("Path = %q, want empty", rule.Path)
	}
}

func TestMatchRule_PathOnly(t *testing.T) {
	input := `path: "~/work/*"`
	var rule config.MatchRule
	if err := yaml.Unmarshal([]byte(input), &rule); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if rule.Path != "~/work/*" {
		t.Errorf("Path = %q, want %q", rule.Path, "~/work/*")
	}
	if rule.Remote != "" {
		t.Errorf("Remote = %q, want empty", rule.Remote)
	}
}

func TestSandboxPolicy_Defaults(t *testing.T) {
	input := `{}`
	var sp config.SandboxPolicy
	if err := yaml.Unmarshal([]byte(input), &sp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(sp.Writable) != 0 {
		t.Errorf("Writable = %v, want empty", sp.Writable)
	}
	if len(sp.Readable) != 0 {
		t.Errorf("Readable = %v, want empty", sp.Readable)
	}
	if len(sp.Denied) != 0 {
		t.Errorf("Denied = %v, want empty", sp.Denied)
	}
	if sp.Network != nil {
		t.Errorf("Network = %v, want nil", sp.Network)
	}
	if sp.AllowSubprocess != nil {
		t.Errorf("AllowSubprocess = %v, want nil", sp.AllowSubprocess)
	}
	if sp.CleanEnv != nil {
		t.Errorf("CleanEnv = %v, want nil", sp.CleanEnv)
	}
}

func TestNetworkPolicy_UnmarshalString(t *testing.T) {
	input := `network: outbound`
	var sp config.SandboxPolicy
	if err := yaml.Unmarshal([]byte(input), &sp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if sp.Network == nil {
		t.Fatal("Network is nil")
	}
	if sp.Network.Mode != "outbound" {
		t.Errorf("Network.Mode = %q, want %q", sp.Network.Mode, "outbound")
	}
	if len(sp.Network.AllowPorts) != 0 {
		t.Errorf("Network.AllowPorts = %v, want empty", sp.Network.AllowPorts)
	}
	if len(sp.Network.DenyPorts) != 0 {
		t.Errorf("Network.DenyPorts = %v, want empty", sp.Network.DenyPorts)
	}
}

func TestNetworkPolicy_UnmarshalMap(t *testing.T) {
	input := `network:
  mode: outbound
  allow_ports: [443, 53]
`
	var sp config.SandboxPolicy
	if err := yaml.Unmarshal([]byte(input), &sp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if sp.Network == nil {
		t.Fatal("Network is nil")
	}
	if sp.Network.Mode != "outbound" {
		t.Errorf("Network.Mode = %q, want %q", sp.Network.Mode, "outbound")
	}
	if len(sp.Network.AllowPorts) != 2 || sp.Network.AllowPorts[0] != 443 || sp.Network.AllowPorts[1] != 53 {
		t.Errorf("Network.AllowPorts = %v, want [443 53]", sp.Network.AllowPorts)
	}
	if len(sp.Network.DenyPorts) != 0 {
		t.Errorf("Network.DenyPorts = %v, want empty", sp.Network.DenyPorts)
	}
}

func TestNetworkPolicy_UnmarshalString_AllModes(t *testing.T) {
	modes := []string{"none", "unrestricted", "outbound"}
	for _, mode := range modes {
		input := "network: " + mode
		var sp config.SandboxPolicy
		if err := yaml.Unmarshal([]byte(input), &sp); err != nil {
			t.Fatalf("unmarshal mode %q: %v", mode, err)
		}
		if sp.Network == nil {
			t.Fatalf("Network is nil for mode %q", mode)
		}
		if sp.Network.Mode != mode {
			t.Errorf("Network.Mode = %q, want %q", sp.Network.Mode, mode)
		}
	}
}

func TestSandboxPolicy_NetworkBackwardCompat(t *testing.T) {
	input := `
writable: ["/tmp"]
network: outbound
`
	var sp config.SandboxPolicy
	if err := yaml.Unmarshal([]byte(input), &sp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if sp.Network == nil {
		t.Fatal("Sandbox.Network is nil")
	}
	if sp.Network.Mode != "outbound" {
		t.Errorf("Sandbox.Network.Mode = %q, want %q", sp.Network.Mode, "outbound")
	}
}

func TestNetworkPolicy_UnmarshalMapWithDenyPorts(t *testing.T) {
	input := `network:
  mode: outbound
  allow_ports: [443, 53, 22]
  deny_ports: [8080]
`
	var sp config.SandboxPolicy
	if err := yaml.Unmarshal([]byte(input), &sp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if sp.Network == nil {
		t.Fatal("Network is nil")
	}
	if sp.Network.Mode != "outbound" {
		t.Errorf("Network.Mode = %q, want %q", sp.Network.Mode, "outbound")
	}
	if len(sp.Network.AllowPorts) != 3 {
		t.Errorf("Network.AllowPorts = %v, want [443 53 22]", sp.Network.AllowPorts)
	}
	if len(sp.Network.DenyPorts) != 1 || sp.Network.DenyPorts[0] != 8080 {
		t.Errorf("Network.DenyPorts = %v, want [8080]", sp.Network.DenyPorts)
	}
}

func TestProjectOverride_Unmarshal(t *testing.T) {
	input := `
agent: codex
env:
  PROJECT_KEY: "proj-val"
mcp_servers: [context7]
sandbox:
  writable: ["/tmp/project"]
  network: none
`
	var po config.ProjectOverride
	if err := yaml.Unmarshal([]byte(input), &po); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if po.Agent != "codex" {
		t.Errorf("Agent = %q, want %q", po.Agent, "codex")
	}
	if po.Env["PROJECT_KEY"] != "proj-val" {
		t.Errorf("Env[PROJECT_KEY] = %q, want %q", po.Env["PROJECT_KEY"], "proj-val")
	}
	if len(po.MCPServers) != 1 || po.MCPServers[0] != "context7" {
		t.Errorf("MCPServers = %v, want [context7]", po.MCPServers)
	}
	if po.Sandbox == nil {
		t.Fatal("Sandbox is nil")
	}
	if po.Sandbox.Network == nil || po.Sandbox.Network.Mode != "none" {
		t.Errorf("Sandbox.Network.Mode = %v, want %q", po.Sandbox.Network, "none")
	}
}

// The secret store belongs to the profile: .aide.yaml cannot pick one.
func TestProjectOverride_RejectsSecret(t *testing.T) {
	var po config.ProjectOverride
	err := yaml.Unmarshal([]byte("secret: personal\n"), &po)
	if !errors.Is(err, config.ErrProfileNotProjectScoped) {
		t.Fatalf("err = %v, want ErrProfileNotProjectScoped", err)
	}
}

func TestPreferences_Unmarshal(t *testing.T) {
	input := `
preferences:
  show_info: true
  info_style: boxed
  info_detail: detailed
`
	var cfg config.Config
	if err := yaml.Unmarshal([]byte(input), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if cfg.Preferences == nil {
		t.Fatal("Preferences is nil")
	}
	if cfg.Preferences.ShowInfo == nil || *cfg.Preferences.ShowInfo != config.ShowInfoAlways {
		t.Errorf("ShowInfo = %v, want %q", cfg.Preferences.ShowInfo, config.ShowInfoAlways)
	}
	if cfg.Preferences.InfoStyle != "boxed" {
		t.Errorf("InfoStyle = %q, want %q", cfg.Preferences.InfoStyle, "boxed")
	}
	if cfg.Preferences.InfoDetail != "detailed" {
		t.Errorf("InfoDetail = %q, want %q", cfg.Preferences.InfoDetail, "detailed")
	}
}

func TestPreferences_Defaults(t *testing.T) {
	result := config.ResolvePreferences(nil, nil)
	if result.ShowInfo == nil || *result.ShowInfo != config.ShowInfoAlways {
		t.Errorf("ShowInfo = %v, want %q", result.ShowInfo, config.ShowInfoAlways)
	}
	if result.InfoStyle != "compact" {
		t.Errorf("InfoStyle = %q, want %q", result.InfoStyle, "compact")
	}
	if result.InfoDetail != "normal" {
		t.Errorf("InfoDetail = %q, want %q", result.InfoDetail, "normal")
	}
}

func TestPreferences_GlobalOverride(t *testing.T) {
	global := &config.Preferences{InfoStyle: "boxed"}
	result := config.ResolvePreferences(global, nil)
	if result.InfoStyle != "boxed" {
		t.Errorf("InfoStyle = %q, want %q", result.InfoStyle, "boxed")
	}
}

func TestPreferences_ProjectOverride(t *testing.T) {
	global := &config.Preferences{InfoStyle: "boxed"}
	project := &config.Preferences{InfoStyle: "clean"}
	result := config.ResolvePreferences(global, project)
	if result.InfoStyle != "clean" {
		t.Errorf("InfoStyle = %q, want %q", result.InfoStyle, "clean")
	}
}

func TestPreferences_PartialProjectOverride(t *testing.T) {
	global := &config.Preferences{InfoStyle: "boxed", InfoDetail: "verbose"}
	project := &config.Preferences{ShowInfo: config.ShowInfoBool(false)}
	result := config.ResolvePreferences(global, project)
	if result.ShowInfo == nil || *result.ShowInfo != config.ShowInfoOff {
		t.Errorf("ShowInfo = %v, want %q", result.ShowInfo, config.ShowInfoOff)
	}
	if result.InfoStyle != "boxed" {
		t.Errorf("InfoStyle = %q, want %q", result.InfoStyle, "boxed")
	}
	if result.InfoDetail != "verbose" {
		t.Errorf("InfoDetail = %q, want %q", result.InfoDetail, "verbose")
	}
}

func TestPreferences_InvalidStyle(t *testing.T) {
	global := &config.Preferences{InfoStyle: "unknown"}
	result := config.ResolvePreferences(global, nil)
	if result.InfoStyle != "unknown" {
		t.Errorf("InfoStyle = %q, want %q", result.InfoStyle, "unknown")
	}
}

func TestSandboxPolicy_ExtraFields_Parse(t *testing.T) {
	input := `
writable_extra:
  - /tmp/myproject
  - /var/cache
readable_extra:
  - /opt/tools
  - /usr/local/share
denied_extra:
  - ~/.kube
  - ~/.terraform.d
network: outbound
`
	var sp config.SandboxPolicy
	if err := yaml.Unmarshal([]byte(input), &sp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(sp.WritableExtra) != 2 || sp.WritableExtra[0] != "/tmp/myproject" || sp.WritableExtra[1] != "/var/cache" {
		t.Errorf("WritableExtra = %v, want [/tmp/myproject /var/cache]", sp.WritableExtra)
	}
	if len(sp.ReadableExtra) != 2 || sp.ReadableExtra[0] != "/opt/tools" || sp.ReadableExtra[1] != "/usr/local/share" {
		t.Errorf("ReadableExtra = %v, want [/opt/tools /usr/local/share]", sp.ReadableExtra)
	}
	if len(sp.DeniedExtra) != 2 || sp.DeniedExtra[0] != "~/.kube" || sp.DeniedExtra[1] != "~/.terraform.d" {
		t.Errorf("DeniedExtra = %v, want [~/.kube ~/.terraform.d]", sp.DeniedExtra)
	}
	if sp.Network == nil || sp.Network.Mode != "outbound" {
		t.Errorf("Network = %v, want mode=outbound", sp.Network)
	}
	if len(sp.Writable) != 0 {
		t.Errorf("Writable = %v, want empty", sp.Writable)
	}
}

func TestPreferences_YoloField(t *testing.T) {
	input := `
preferences:
  yolo: true
`
	var cfg config.Config
	if err := yaml.Unmarshal([]byte(input), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if cfg.Preferences == nil {
		t.Fatal("Preferences is nil")
	}
	if cfg.Preferences.Yolo == nil || !*cfg.Preferences.Yolo {
		t.Errorf("Yolo = %v, want true", cfg.Preferences.Yolo)
	}
}

func TestContext_YoloField(t *testing.T) {
	input := `
agents:
  claude:
    binary: claude
profiles:
  work:
    agent: claude
    yolo: true
default_profile: work
`
	var cfg config.Config
	if err := yaml.Unmarshal([]byte(input), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	ctx := cfg.Contexts["work"]
	if ctx.Yolo == nil || !*ctx.Yolo {
		t.Errorf("Context.Yolo = %v, want true", ctx.Yolo)
	}
}

func TestProjectOverride_YoloField(t *testing.T) {
	input := `
agent: codex
yolo: false
`
	var po config.ProjectOverride
	if err := yaml.Unmarshal([]byte(input), &po); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if po.Yolo == nil || *po.Yolo {
		t.Errorf("ProjectOverride.Yolo = %v, want false", po.Yolo)
	}
}

func TestResolveYolo_AllNil(t *testing.T) {
	got := config.ResolveYolo(nil, nil, nil)
	if got {
		t.Error("ResolveYolo(nil, nil, nil) = true, want false")
	}
}

func TestResolveYolo_PreferencesOnly(t *testing.T) {
	tr := true
	got := config.ResolveYolo(&tr, nil, nil)
	if !got {
		t.Error("ResolveYolo(true, nil, nil) = false, want true")
	}
}

func TestResolveYolo_ContextOverridesPreferences(t *testing.T) {
	tr := true
	f := false
	got := config.ResolveYolo(&tr, &f, nil)
	if got {
		t.Error("ResolveYolo(true, false, nil) = true, want false")
	}
}

func TestResolveYolo_ProjectOverridesAll(t *testing.T) {
	tr := true
	f := false
	got := config.ResolveYolo(&f, &tr, &f)
	if got {
		t.Error("ResolveYolo(false, true, false) = true, want false")
	}
}

func TestResolveYolo_ProjectTrue(t *testing.T) {
	f := false
	tr := true
	got := config.ResolveYolo(&f, &f, &tr)
	if !got {
		t.Error("ResolveYolo(false, false, true) = false, want true")
	}
}

func TestResolveYolo_ContextOnlyTrue(t *testing.T) {
	tr := true
	got := config.ResolveYolo(nil, &tr, nil)
	if !got {
		t.Error("ResolveYolo(nil, true, nil) = false, want true")
	}
}

func TestConfigRoundTrip_SandboxExtraFields(t *testing.T) {
	dir := t.TempDir()
	configPath := dir + "/config.yaml"

	original := &config.Config{
		DefaultContext: "default",
		Contexts: map[string]config.Context{
			"default": {
				Agent: "claude",
				Sandbox: &config.SandboxRef{
					Inline: &config.SandboxPolicy{
						Writable:      []string{"/tmp"},
						WritableExtra: []string{"/tmp/myproject"},
						Readable:      []string{"/etc"},
						ReadableExtra: []string{"/opt/tools"},
						Denied:        []string{"/root"},
						DeniedExtra:   []string{"~/.kube", "~/.terraform.d"},
						Network:       &config.NetworkPolicy{Mode: "outbound"},
					},
				},
			},
		},
	}

	if err := config.WriteConfigTo(original, configPath); err != nil {
		t.Fatalf("WriteConfigTo() error = %v", err)
	}

	loaded, err := config.Load(dir, dir)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	ctx, ok := loaded.Contexts["default"]
	if !ok {
		t.Fatal("expected 'default' context after loading minimal config")
	}
	sbRef := ctx.Sandbox
	if sbRef == nil || sbRef.Inline == nil {
		t.Fatal("Sandbox or Sandbox.Inline is nil after round-trip")
	}
	sb := sbRef.Inline

	if len(sb.Writable) != 1 || sb.Writable[0] != "/tmp" {
		t.Errorf("Writable = %v, want [/tmp]", sb.Writable)
	}
	if len(sb.WritableExtra) != 1 || sb.WritableExtra[0] != "/tmp/myproject" {
		t.Errorf("WritableExtra = %v, want [/tmp/myproject]", sb.WritableExtra)
	}
	if len(sb.DeniedExtra) != 2 || sb.DeniedExtra[0] != "~/.kube" {
		t.Errorf("DeniedExtra = %v, want [~/.kube ~/.terraform.d]", sb.DeniedExtra)
	}
	if sb.Network == nil || sb.Network.Mode != "outbound" {
		t.Errorf("Network = %v, want mode=outbound", sb.Network)
	}
}

func TestCapabilityDef_Unmarshal(t *testing.T) {
	input := `
capabilities:
  git-ro:
    description: "Read-only Git access"
    readable:
      - "{{project}}/.git"
    writable: []
    deny:
      - "{{project}}/.git/config"
    env_allow:
      - GIT_DIR
  node-dev:
    extends: git-ro
    description: "Node.js development"
    writable:
      - "{{project}}/node_modules"
    env_allow:
      - NODE_ENV
      - NPM_TOKEN
  full-stack:
    combines:
      - git-ro
      - node-dev
    description: "Combined full-stack capability"
never_allow:
  - /etc/shadow
  - /etc/passwd
never_allow_env:
  - AWS_SECRET_ACCESS_KEY
  - GITHUB_TOKEN
agents:
  claude:
    binary: claude
profiles:
  dev:
    agent: claude
    capabilities:
      - git-ro
      - node-dev
`
	var cfg config.Config
	if err := yaml.Unmarshal([]byte(input), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	// Verify capabilities map
	if len(cfg.Capabilities) != 3 {
		t.Fatalf("len(Capabilities) = %d, want 3", len(cfg.Capabilities))
	}

	gitRO := cfg.Capabilities["git-ro"]
	if gitRO.Description != "Read-only Git access" {
		t.Errorf("git-ro.Description = %q, want %q", gitRO.Description, "Read-only Git access")
	}
	if len(gitRO.Readable) != 1 || gitRO.Readable[0] != "{{project}}/.git" {
		t.Errorf("git-ro.Readable = %v, want [{{project}}/.git]", gitRO.Readable)
	}
	if len(gitRO.Writable) != 0 {
		t.Errorf("git-ro.Writable = %v, want []", gitRO.Writable)
	}
	if len(gitRO.Deny) != 1 || gitRO.Deny[0] != "{{project}}/.git/config" {
		t.Errorf("git-ro.Deny = %v, want [{{project}}/.git/config]", gitRO.Deny)
	}
	if len(gitRO.EnvAllow) != 1 || gitRO.EnvAllow[0] != "GIT_DIR" {
		t.Errorf("git-ro.EnvAllow = %v, want [GIT_DIR]", gitRO.EnvAllow)
	}
	if gitRO.Extends != "" {
		t.Errorf("git-ro.Extends = %q, want empty", gitRO.Extends)
	}
	if len(gitRO.Combines) != 0 {
		t.Errorf("git-ro.Combines = %v, want empty", gitRO.Combines)
	}

	nodeDev := cfg.Capabilities["node-dev"]
	if nodeDev.Extends != "git-ro" {
		t.Errorf("node-dev.Extends = %q, want %q", nodeDev.Extends, "git-ro")
	}
	if nodeDev.Description != "Node.js development" {
		t.Errorf("node-dev.Description = %q, want %q", nodeDev.Description, "Node.js development")
	}
	if len(nodeDev.Writable) != 1 || nodeDev.Writable[0] != "{{project}}/node_modules" {
		t.Errorf("node-dev.Writable = %v, want [{{project}}/node_modules]", nodeDev.Writable)
	}
	if len(nodeDev.EnvAllow) != 2 || nodeDev.EnvAllow[0] != "NODE_ENV" || nodeDev.EnvAllow[1] != "NPM_TOKEN" {
		t.Errorf("node-dev.EnvAllow = %v, want [NODE_ENV NPM_TOKEN]", nodeDev.EnvAllow)
	}

	fullStack := cfg.Capabilities["full-stack"]
	if len(fullStack.Combines) != 2 || fullStack.Combines[0] != "git-ro" || fullStack.Combines[1] != "node-dev" {
		t.Errorf("full-stack.Combines = %v, want [git-ro node-dev]", fullStack.Combines)
	}
	if fullStack.Description != "Combined full-stack capability" {
		t.Errorf("full-stack.Description = %q, want %q", fullStack.Description, "Combined full-stack capability")
	}

	// Verify never_allow
	if len(cfg.NeverAllow) != 2 || cfg.NeverAllow[0] != "/etc/shadow" || cfg.NeverAllow[1] != "/etc/passwd" {
		t.Errorf("NeverAllow = %v, want [/etc/shadow /etc/passwd]", cfg.NeverAllow)
	}

	// Verify never_allow_env
	if len(cfg.NeverAllowEnv) != 2 || cfg.NeverAllowEnv[0] != "AWS_SECRET_ACCESS_KEY" || cfg.NeverAllowEnv[1] != "GITHUB_TOKEN" {
		t.Errorf("NeverAllowEnv = %v, want [AWS_SECRET_ACCESS_KEY GITHUB_TOKEN]", cfg.NeverAllowEnv)
	}

	// Verify context capabilities
	ctx := cfg.Contexts["dev"]
	if len(ctx.Capabilities) != 2 || ctx.Capabilities[0] != "git-ro" || ctx.Capabilities[1] != "node-dev" {
		t.Errorf("Context.Capabilities = %v, want [git-ro node-dev]", ctx.Capabilities)
	}
}

func TestProjectOverride_Capabilities(t *testing.T) {
	input := `
agent: codex
capabilities:
  - git-ro
  - docker
`
	var po config.ProjectOverride
	if err := yaml.Unmarshal([]byte(input), &po); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if po.Agent != "codex" {
		t.Errorf("Agent = %q, want %q", po.Agent, "codex")
	}
	if len(po.Capabilities) != 2 || po.Capabilities[0] != "git-ro" || po.Capabilities[1] != "docker" {
		t.Errorf("Capabilities = %v, want [git-ro docker]", po.Capabilities)
	}
}

// --- SandboxPolicy.UnmarshalYAML edge cases ---

func TestSandboxPolicy_UnmarshalYAML_BoolFalse(t *testing.T) {
	input := `false`
	var sp config.SandboxPolicy
	if err := yaml.Unmarshal([]byte(input), &sp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if !sp.Disabled {
		t.Error("expected Sandbox.Disabled to be true for sandbox: false")
	}
}

func TestSandboxPolicy_UnmarshalYAML_BoolTrue_Error(t *testing.T) {
	input := `true`
	var sp config.SandboxPolicy
	err := yaml.Unmarshal([]byte(input), &sp)
	if err == nil {
		t.Fatal("expected error for sandbox: true, got nil")
	}
}

func TestSandboxPolicy_UnmarshalYAML_AliasStruct(t *testing.T) {
	input := `
writable: ["/tmp"]
readable: ["/etc"]
network: outbound
`
	var sp config.SandboxPolicy
	if err := yaml.Unmarshal([]byte(input), &sp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if sp.Disabled {
		t.Error("expected Disabled=false for struct form")
	}
	if len(sp.Writable) != 1 || sp.Writable[0] != "/tmp" {
		t.Errorf("Writable = %v, want [/tmp]", sp.Writable)
	}
}

// --- SandboxRef.MarshalYAML edge cases ---

func TestSandboxRef_MarshalYAML_Disabled(t *testing.T) {
	ref := config.SandboxRef{Disabled: true}
	data, err := yaml.Marshal(&ref)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if string(data) != "false\n" {
		t.Errorf("MarshalYAML(disabled) = %q, want %q", string(data), "false\n")
	}
}

func TestSandboxRef_MarshalYAML_ProfileName(t *testing.T) {
	ref := config.SandboxRef{ProfileName: "strict"}
	data, err := yaml.Marshal(&ref)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var out map[string]string
	if err := yaml.Unmarshal(data, &out); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if out["profile"] != "strict" {
		t.Errorf("profile = %q, want %q", out["profile"], "strict")
	}
}

func TestSandboxRef_MarshalYAML_Nil(t *testing.T) {
	ref := config.SandboxRef{}
	data, err := yaml.Marshal(&ref)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if string(data) != "null\n" {
		t.Errorf("MarshalYAML(empty) = %q, want %q", string(data), "null\n")
	}
}

func TestSandboxRef_MarshalYAML_Inline(t *testing.T) {
	ref := config.SandboxRef{
		Inline: &config.SandboxPolicy{
			Writable: []string{"/tmp"},
			Network:  &config.NetworkPolicy{Mode: "outbound"},
		},
	}
	data, err := yaml.Marshal(&ref)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	// Should serialize the inline policy directly, not wrapped in "inline:"
	var sp config.SandboxPolicy
	if err := yaml.Unmarshal(data, &sp); err != nil {
		t.Fatalf("unmarshal result as SandboxPolicy: %v", err)
	}
	if len(sp.Writable) != 1 || sp.Writable[0] != "/tmp" {
		t.Errorf("Writable = %v, want [/tmp]", sp.Writable)
	}
}

// --- SandboxRef.UnmarshalYAML edge cases ---

func TestSandboxRef_UnmarshalYAML_BoolFalse(t *testing.T) {
	input := `sandbox: false`
	type wrapper struct {
		Sandbox *config.SandboxRef `yaml:"sandbox"`
	}
	var w wrapper
	if err := yaml.Unmarshal([]byte(input), &w); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if w.Sandbox == nil {
		t.Fatal("Sandbox is nil")
	}
	if !w.Sandbox.Disabled {
		t.Error("expected Disabled=true for sandbox: false")
	}
}

func TestSandboxRef_UnmarshalYAML_BoolTrue_Error(t *testing.T) {
	input := `sandbox: true`
	type wrapper struct {
		Sandbox *config.SandboxRef `yaml:"sandbox"`
	}
	var w wrapper
	err := yaml.Unmarshal([]byte(input), &w)
	if err == nil {
		t.Fatal("expected error for sandbox: true, got nil")
	}
}

func TestSandboxRef_UnmarshalYAML_String(t *testing.T) {
	input := `sandbox: "strict"`
	type wrapper struct {
		Sandbox *config.SandboxRef `yaml:"sandbox"`
	}
	var w wrapper
	if err := yaml.Unmarshal([]byte(input), &w); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if w.Sandbox == nil {
		t.Fatal("Sandbox is nil")
	}
	if w.Sandbox.ProfileName != "strict" {
		t.Errorf("ProfileName = %q, want %q", w.Sandbox.ProfileName, "strict")
	}
}

func TestSandboxRef_UnmarshalYAML_RefStruct(t *testing.T) {
	input := `sandbox:
  profile: "production"
`
	type wrapper struct {
		Sandbox *config.SandboxRef `yaml:"sandbox"`
	}
	var w wrapper
	if err := yaml.Unmarshal([]byte(input), &w); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if w.Sandbox == nil {
		t.Fatal("Sandbox is nil")
	}
	if w.Sandbox.ProfileName != "production" {
		t.Errorf("ProfileName = %q, want %q", w.Sandbox.ProfileName, "production")
	}
}

func TestSandboxRef_UnmarshalYAML_InlinePolicy(t *testing.T) {
	input := `sandbox:
  writable: ["/tmp"]
  network: outbound
`
	type wrapper struct {
		Sandbox *config.SandboxRef `yaml:"sandbox"`
	}
	var w wrapper
	if err := yaml.Unmarshal([]byte(input), &w); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if w.Sandbox == nil {
		t.Fatal("Sandbox is nil")
	}
	if w.Sandbox.Inline == nil {
		t.Fatal("Sandbox.Inline is nil")
	}
	if len(w.Sandbox.Inline.Writable) != 1 || w.Sandbox.Inline.Writable[0] != "/tmp" {
		t.Errorf("Inline.Writable = %v, want [/tmp]", w.Sandbox.Inline.Writable)
	}
	if w.Sandbox.Inline.Network == nil || w.Sandbox.Inline.Network.Mode != "outbound" {
		t.Errorf("Inline.Network = %v, want mode=outbound", w.Sandbox.Inline.Network)
	}
}

// --- ResolvePreferences project override edge cases ---

func TestResolvePreferences_ProjectOverridesShowInfo(t *testing.T) {
	global := &config.Preferences{ShowInfo: config.ShowInfoBool(true), InfoStyle: "boxed", InfoDetail: "verbose"}
	project := &config.Preferences{ShowInfo: config.ShowInfoBool(false)}
	result := config.ResolvePreferences(global, project)
	if result.ShowInfo == nil || *result.ShowInfo != config.ShowInfoOff {
		t.Errorf("ShowInfo = %v, want %q (project override)", result.ShowInfo, config.ShowInfoOff)
	}
	// Global style/detail should still apply
	if result.InfoStyle != "boxed" {
		t.Errorf("InfoStyle = %q, want %q", result.InfoStyle, "boxed")
	}
	if result.InfoDetail != "verbose" {
		t.Errorf("InfoDetail = %q, want %q", result.InfoDetail, "verbose")
	}
}

func TestResolvePreferences_ProjectOverridesInfoDetail(t *testing.T) {
	global := &config.Preferences{InfoDetail: "verbose"}
	project := &config.Preferences{InfoDetail: "minimal"}
	result := config.ResolvePreferences(global, project)
	if result.InfoDetail != "minimal" {
		t.Errorf("InfoDetail = %q, want %q", result.InfoDetail, "minimal")
	}
}

func TestResolvePreferences_ProjectOnlyNoGlobal(t *testing.T) {
	tr := true
	project := &config.Preferences{ShowInfo: config.ShowInfoBool(false), InfoStyle: "clean", InfoDetail: "minimal", PromptGateway: &tr}
	result := config.ResolvePreferences(nil, project)
	if result.ShowInfo == nil || *result.ShowInfo != config.ShowInfoOff {
		t.Errorf("ShowInfo = %v, want %q", result.ShowInfo, config.ShowInfoOff)
	}
	if result.InfoStyle != "clean" {
		t.Errorf("InfoStyle = %q, want %q", result.InfoStyle, "clean")
	}
	if result.InfoDetail != "minimal" {
		t.Errorf("InfoDetail = %q, want %q", result.InfoDetail, "minimal")
	}
	if result.PromptGateway == nil || !*result.PromptGateway {
		t.Errorf("PromptGateway = %v, want true", result.PromptGateway)
	}
}

func TestResolvePreferences_PromptGatewayMerge(t *testing.T) {
	tr := true
	f := false
	if def := config.ResolvePreferences(nil, nil); def.PromptGateway != nil {
		t.Errorf("default PromptGateway = %v, want nil", def.PromptGateway)
	}
	if g := config.ResolvePreferences(&config.Preferences{PromptGateway: &tr}, nil); g.PromptGateway == nil || !*g.PromptGateway {
		t.Errorf("global PromptGateway = %v, want true", g.PromptGateway)
	}
	if p := config.ResolvePreferences(&config.Preferences{PromptGateway: &tr}, &config.Preferences{PromptGateway: &f}); p.PromptGateway == nil || *p.PromptGateway {
		t.Errorf("project override PromptGateway = %v, want false", p.PromptGateway)
	}
}

func TestProjectOverride_DisabledCapabilities_RoundTrip(t *testing.T) {
	input := `
capabilities:
  - k8s
  - terraform
disabled_capabilities:
  - docker
`
	var po config.ProjectOverride
	if err := yaml.Unmarshal([]byte(input), &po); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(po.Capabilities) != 2 || po.Capabilities[0] != "k8s" {
		t.Errorf("expected capabilities [k8s terraform], got %v", po.Capabilities)
	}
	if len(po.DisabledCapabilities) != 1 || po.DisabledCapabilities[0] != "docker" {
		t.Errorf("expected disabled_capabilities [docker], got %v", po.DisabledCapabilities)
	}

	data, err := yaml.Marshal(&po)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var po2 config.ProjectOverride
	if err := yaml.Unmarshal(data, &po2); err != nil {
		t.Fatalf("re-unmarshal: %v", err)
	}
	if len(po2.DisabledCapabilities) != 1 || po2.DisabledCapabilities[0] != "docker" {
		t.Errorf("round-trip failed: got %v", po2.DisabledCapabilities)
	}
}

func TestSandboxOverrides_HasNetworkMode(t *testing.T) {
	o := config.SandboxOverrides{NetworkMode: "unrestricted"}
	if o.NetworkMode != "unrestricted" {
		t.Errorf("expected NetworkMode unrestricted, got %q", o.NetworkMode)
	}
}

func TestProjectOverride_ParsesCapabilityVariants(t *testing.T) {
	raw := []byte(`
capabilities:
  - python
  - node
capability_variants:
  python: [uv]
  node: [pnpm, corepack]
`)
	var po config.ProjectOverride
	if err := yaml.Unmarshal(raw, &po); err != nil {
		t.Fatal(err)
	}
	if got := po.CapabilityVariants["python"]; len(got) != 1 || got[0] != "uv" {
		t.Errorf("python variants = %v, want [uv]", got)
	}
	if got := po.CapabilityVariants["node"]; len(got) != 2 || got[0] != "pnpm" || got[1] != "corepack" {
		t.Errorf("node variants = %v, want [pnpm corepack]", got)
	}
}

func TestTopLevelHooksUnmarshal(t *testing.T) {
	y := `
hooks:
  pre_tool:
    - matcher: shell
      command: rtk hook {agent}
    - command: bd prime
  session_start:
    - command: echo start
profiles:
  work:
    agent: claude
`
	var cfg config.Config
	if err := yaml.Unmarshal([]byte(y), &cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Hooks["pre_tool"]) != 2 {
		t.Errorf("pre_tool entries = %d, want 2", len(cfg.Hooks["pre_tool"]))
	}
	if cfg.Hooks["pre_tool"][0].Matcher != "shell" {
		t.Errorf("matcher = %q, want %q", cfg.Hooks["pre_tool"][0].Matcher, "shell")
	}
	if cfg.Hooks["pre_tool"][0].Command != "rtk hook {agent}" {
		t.Errorf("command = %q", cfg.Hooks["pre_tool"][0].Command)
	}
	if len(cfg.Hooks["session_start"]) != 1 {
		t.Errorf("session_start entries = %d, want 1", len(cfg.Hooks["session_start"]))
	}
}

func TestContextHooksOverrideUnmarshal(t *testing.T) {
	y := `
hooks:
  pre_tool:
    - matcher: shell
      command: rtk hook {agent}
profiles:
  personal:
    agent: claude
    hooks:
      exclude: [session_start]
      extra:
        pre_tool:
          - matcher: shell
            command: personal-specific-hook
`
	var cfg config.Config
	if err := yaml.Unmarshal([]byte(y), &cfg); err != nil {
		t.Fatal(err)
	}
	ctx := cfg.Contexts["personal"]
	if ctx.Hooks == nil {
		t.Fatal("ctx.Hooks should be non-nil")
	}
	if len(ctx.Hooks.Exclude) != 1 || ctx.Hooks.Exclude[0] != "session_start" {
		t.Errorf("Exclude = %v, want [session_start]", ctx.Hooks.Exclude)
	}
	extra := ctx.Hooks.Extra["pre_tool"]
	if len(extra) != 1 || extra[0].Command != "personal-specific-hook" {
		t.Errorf("Extra[pre_tool] = %v", extra)
	}
}

func TestContextHooksMarshalRoundTrip(t *testing.T) {
	y := `
profiles:
  personal:
    agent: claude
    hooks:
      exclude: [session_start]
      extra:
        pre_tool:
          - matcher: shell
            command: personal-hook
`
	var cfg config.Config
	if err := yaml.Unmarshal([]byte(y), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	// Marshal back to YAML
	out, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	// Unmarshal again to verify round-trip
	var cfg2 config.Config
	if err := yaml.Unmarshal(out, &cfg2); err != nil {
		t.Fatalf("re-unmarshal: %v", err)
	}
	ctx2 := cfg2.Contexts["personal"]
	if ctx2.Hooks == nil {
		t.Fatal("ctx2.Hooks should be non-nil after round-trip")
	}
	if len(ctx2.Hooks.Exclude) != 1 || ctx2.Hooks.Exclude[0] != "session_start" {
		t.Errorf("Exclude after round-trip = %v", ctx2.Hooks.Exclude)
	}
	if len(ctx2.Hooks.Extra["pre_tool"]) != 1 {
		t.Errorf("Extra[pre_tool] after round-trip = %v", ctx2.Hooks.Extra["pre_tool"])
	}
}

func TestHookEntryNameRoundTrip(t *testing.T) {
	y := `
hooks:
  pre_tool:
    - command: global-guard
      name: guard
      matcher: shell
    - command: audit-log
`
	var cfg config.Config
	if err := yaml.Unmarshal([]byte(y), &cfg); err != nil {
		t.Fatal(err)
	}
	entries := cfg.Hooks["pre_tool"]
	if len(entries) != 2 {
		t.Fatalf("want 2 pre_tool entries, got %d", len(entries))
	}
	if entries[0].Name != "guard" {
		t.Errorf("entries[0].Name = %q, want %q", entries[0].Name, "guard")
	}
	if entries[1].Name != "" {
		t.Errorf("entries[1].Name = %q, want empty", entries[1].Name)
	}
	// Marshal and re-decode to verify round-trip.
	out, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var cfg2 config.Config
	if err := yaml.Unmarshal(out, &cfg2); err != nil {
		t.Fatalf("re-unmarshal: %v", err)
	}
	if cfg2.Hooks["pre_tool"][0].Name != "guard" {
		t.Errorf("round-trip name = %q, want %q", cfg2.Hooks["pre_tool"][0].Name, "guard")
	}
}

func TestHooksOverrideExcludeHooksRoundTrip(t *testing.T) {
	y := `
hooks:
  pre_tool:
    - command: global-guard
      name: guard
profiles:
  personal:
    agent: claude
    hooks:
      exclude_hooks:
        pre_tool: [guard]
`
	var cfg config.Config
	if err := yaml.Unmarshal([]byte(y), &cfg); err != nil {
		t.Fatal(err)
	}
	ctx := cfg.Contexts["personal"]
	if ctx.Hooks == nil {
		t.Fatal("ctx.Hooks should be non-nil")
	}
	names := ctx.Hooks.ExcludeHooks["pre_tool"]
	if len(names) != 1 || names[0] != "guard" {
		t.Errorf("ExcludeHooks[pre_tool] = %v, want [guard]", names)
	}
	// Marshal and re-decode to verify round-trip.
	out, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var cfg2 config.Config
	if err := yaml.Unmarshal(out, &cfg2); err != nil {
		t.Fatalf("re-unmarshal: %v", err)
	}
	if cfg2.Contexts["personal"].Hooks.ExcludeHooks["pre_tool"][0] != "guard" {
		t.Errorf("round-trip ExcludeHooks[pre_tool] = %v, want [guard]",
			cfg2.Contexts["personal"].Hooks.ExcludeHooks["pre_tool"])
	}
}

func TestAgentDefIcon(t *testing.T) {
	input := `
agents:
  claude:
    binary: claude
    icon: 🤖
  gemini:
    binary: gemini
`
	var cfg config.Config
	if err := yaml.Unmarshal([]byte(input), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if cfg.Agents["claude"].Icon != "🤖" {
		t.Errorf("claude icon = %q, want 🤖", cfg.Agents["claude"].Icon)
	}
	if cfg.Agents["gemini"].Icon != "" {
		t.Errorf("gemini icon = %q, want empty", cfg.Agents["gemini"].Icon)
	}
}

func TestContextIcon(t *testing.T) {
	input := `
profiles:
  work:
    agent: claude
    icon: 💼
  personal:
    agent: claude
`
	var cfg config.Config
	if err := yaml.Unmarshal([]byte(input), &cfg); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if cfg.Contexts["work"].Icon != "💼" {
		t.Errorf("work icon = %q, want 💼", cfg.Contexts["work"].Icon)
	}
	if cfg.Contexts["personal"].Icon != "" {
		t.Errorf("personal icon = %q, want empty", cfg.Contexts["personal"].Icon)
	}
}

func TestParseTUIKey(t *testing.T) {
	t.Parallel()

	valid := []struct {
		input string
		want  byte
	}{
		{"ctrl+]", 0x1D},
		{"ctrl+a", 0x01},
		{"ctrl+A", 0x01},
		{"ctrl+k", 0x0B},
		{"ctrl+z", 0x1A},
		{"cTrL+Z", 0x1A},
		{"ctrl+[", 0x1B},
		{"ctrl+\\", 0x1C},
		{"ctrl+^", 0x1E},
		{"ctrl+_", 0x1F},
		{"Ctrl+]", 0x1D},
		{"CTRL+K", 0x0B},
	}
	for _, tc := range valid {
		got, err := config.ParseTUIKey(tc.input)
		if err != nil {
			t.Errorf("ParseTUIKey(%q) unexpected error: %v", tc.input, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ParseTUIKey(%q) = 0x%02x, want 0x%02x", tc.input, got, tc.want)
		}
	}

	invalid := []string{
		"",
		"   ",
		" ctrl+]",
		"ctrl+] ",
		"  Ctrl+]  ",
		"  ctrl+k  ",
		"\tctrl+]\n",
		"ctrl+]\n",
		"\nctrl+]",
		"ctrl+ ",
		"ctrl+\t",
		"ctrl+\u212A", // Kelvin sign (U+212A) must not fold to 'k'
		"ctrl+\u017f", // Latin small letter long s
		"ctrl+\u00e9",
		"ctrl+\x80",
		"alt+]",
		"shift+a",
		"ctrl+shift+a",
		"ctrl+",
		"ctrl+ab",
		"ctrl+space",
		"ctrl+1",
		"ctrl+@",
		"^]",
		"ctrl-a",
	}
	for _, raw := range invalid {
		if b, err := config.ParseTUIKey(raw); err == nil {
			t.Errorf("ParseTUIKey(%q) = 0x%02x, want error", raw, b)
		}
	}
}

func TestParseTUIKey_JSONSchemaParity(t *testing.T) {
	t.Parallel()

	extractPattern := func(kind schemas.Kind) string {
		t.Helper()
		raw, err := schemas.Bytes(kind)
		if err != nil {
			t.Fatalf("schemas.Bytes(%q): %v", kind, err)
		}
		var doc struct {
			Defs struct {
				Preferences struct {
					Properties struct {
						TUIKey struct {
							Pattern string `json:"pattern"`
						} `json:"tui_key"`
					} `json:"properties"`
				} `json:"Preferences"`
			} `json:"$defs"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("unmarshal %s schema: %v", kind, err)
		}
		pattern := doc.Defs.Preferences.Properties.TUIKey.Pattern
		if pattern == "" {
			t.Fatalf("%s schema missing $defs.Preferences.properties.tui_key.pattern", kind)
		}
		return pattern
	}

	configPattern := extractPattern(schemas.KindConfig)
	projectPattern := extractPattern(schemas.KindProject)
	if configPattern != projectPattern {
		t.Fatalf("schema tui_key pattern mismatch: config=%q project=%q", configPattern, projectPattern)
	}
	re := regexp.MustCompile(configPattern)

	var candidates []string
	// All 128 ASCII bytes with multiple prefix casings.
	for b := 0; b <= 0x7F; b++ {
		ch := string(rune(b))
		candidates = append(candidates, "ctrl+"+ch, "CTRL+"+ch, "Ctrl+"+ch)
	}
	// All 16 case permutations of "ctrl+" with ']'.
	for mask := range 16 {
		word := []byte("ctrl")
		for i := range 4 {
			if mask&(1<<i) != 0 {
				word[i] -= 'a' - 'A'
			}
		}
		candidates = append(candidates, fmt.Sprintf("%s+]", word))
	}
	// Adversarial whitespace, multi-byte Unicode, and malformed inputs.
	candidates = append(candidates,
		"", " ", "   ",
		" ctrl+]", "ctrl+] ", "  ctrl+k  ", "\tctrl+]\n", "ctrl+]\n", "\nctrl+]",
		"ctrl+\u212A", "CTRL+\u212A", "\u212Atrl+]", "c\u212A+]",
		"ctrl+\u00e9", "ctrl+\x80", "ctrl+\xff",
		"ctrl+", "ctrl", "alt+]", "ctrl+ab", "ctrl+space", "ctrl+@",
	)

	for _, in := range candidates {
		_, err := config.ParseTUIKey(in)
		goOK := err == nil
		schemaOK := re.MatchString(in)
		if goOK != schemaOK {
			t.Errorf("parity mismatch for %q: ParseTUIKey=%v (err=%v), schema=%v", in, goOK, err, schemaOK)
		}
	}
}

func TestResolvePreferences_TUIKey(t *testing.T) {
	t.Parallel()

	def := config.ResolvePreferences(nil, nil)
	if def.TUIKey != config.DefaultTUIKey {
		t.Errorf("default TUIKey = %q, want %q", def.TUIKey, config.DefaultTUIKey)
	}

	global := &config.Preferences{TUIKey: "ctrl+k"}
	if got := config.ResolvePreferences(global, nil); got.TUIKey != "ctrl+k" {
		t.Errorf("global TUIKey = %q, want %q", got.TUIKey, "ctrl+k")
	}

	// Partial project override without tui_key preserves global tui_key.
	if got := config.ResolvePreferences(global, &config.Preferences{ShowInfo: config.ShowInfoBool(false)}); got.TUIKey != "ctrl+k" {
		t.Errorf("partial project override TUIKey = %q, want %q", got.TUIKey, "ctrl+k")
	}

	// Project override replaces global tui_key.
	if got := config.ResolvePreferences(global, &config.Preferences{TUIKey: "ctrl+\\"}); got.TUIKey != "ctrl+\\" {
		t.Errorf("project override TUIKey = %q, want %q", got.TUIKey, "ctrl+\\")
	}
}

func TestPreferencesValidate(t *testing.T) {
	t.Parallel()

	var nilPrefs *config.Preferences
	if err := nilPrefs.Validate(); err != nil {
		t.Errorf("nil Preferences.Validate() = %v, want nil", err)
	}
	if err := (&config.Preferences{}).Validate(); err != nil {
		t.Errorf("empty Preferences.Validate() = %v, want nil", err)
	}
	if err := (&config.Preferences{TUIKey: "ctrl+k"}).Validate(); err != nil {
		t.Errorf("valid TUIKey Validate() = %v, want nil", err)
	}
	if err := (&config.Preferences{TUIKey: "alt+k"}).Validate(); err == nil {
		t.Error("expected error for invalid TUIKey alt+k")
	}
	if err := (&config.Preferences{TUIKey: "   "}).Validate(); err == nil {
		t.Error("expected error for whitespace-only TUIKey")
	}

	cfg := &config.Config{
		Preferences:     &config.Preferences{TUIKey: "ctrl+]"},
		ProjectOverride: &config.ProjectOverride{Preferences: &config.Preferences{TUIKey: "bad"}},
	}
	if err := cfg.ValidatePreferences(); err == nil {
		t.Error("expected ValidatePreferences error for invalid project override tui_key")
	}

	// Identical 1-byte tui_key and reload_key in same Preferences struct must be rejected.
	if err := (&config.Preferences{TUIKey: "ctrl+k", ReloadKey: "CTRL+K"}).Validate(); err == nil {
		t.Error("expected Validate() error when tui_key and reload_key resolve to identical byte")
	} else if !strings.Contains(err.Error(), "invalid preferences.reload_key") {
		t.Errorf("error = %q, want invalid preferences.reload_key", err)
	}
	// Chord reload_key sharing prefix with tui_key is valid.
	if err := (&config.Preferences{TUIKey: "ctrl+]", ReloadKey: "ctrl+]>r"}).Validate(); err != nil {
		t.Errorf("valid chord sharing tui_key prefix rejected: %v", err)
	}
	// Invalid reload_key rejected.
	if err := (&config.Preferences{ReloadKey: "alt+r"}).Validate(); err == nil {
		t.Error("expected error for invalid ReloadKey alt+r")
	}
}

func TestParseReloadKey(t *testing.T) {
	t.Parallel()

	valid := []struct {
		input string
		want  []byte
	}{
		{"ctrl+\\", []byte{0x1C}},
		{"ctrl+r", []byte{0x12}},
		{"CTRL+R", []byte{0x12}},
		{"ctrl+]>r", []byte{0x1D, 'r'}},
		{"ctrl+]>R", []byte{0x1D, 'r'}},
		{"Ctrl+]>ctrl+r", []byte{0x1D, 0x12}},
		{"ctrl+a>ctrl+r", []byte{0x01, 0x12}},
		{"ctrl+]>\\", []byte{0x1D, '\\'}},
		{"ctrl+]>[", []byte{0x1D, '['}},
		{"ctrl+]>]", []byte{0x1D, ']'}},
		{"ctrl+]>^", []byte{0x1D, '^'}},
		{"ctrl+]>_", []byte{0x1D, '_'}},
	}
	for _, tc := range valid {
		got, err := config.ParseReloadKey(tc.input)
		if err != nil {
			t.Errorf("ParseReloadKey(%q) unexpected error: %v", tc.input, err)
			continue
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("ParseReloadKey(%q) = %x, want %x", tc.input, got, tc.want)
		}
	}

	invalid := []string{
		"",
		"   ",
		" ctrl+\\",
		"ctrl+\\ ",
		"ctrl+] >r",
		"ctrl+]> r",
		"ctrl+]>r ",
		"ctrl+>",
		"ctrl+]>ctrl+",
		"ctrl+]>ctrl+ab",
		"ctrl+]>ab",
		"ctrl+]>1",
		"ctrl+]>@",
		"ctrl+]>alt+r",
		"ctrl+]>r>x",
		"ctrl+a>ctrl+b>c",
		"ctrl+space",
		"alt+r",
		"r",
		"ctrl+]\n",
		"ctrl+]>\u212A",
		"ctrl+]> ",
	}
	for _, raw := range invalid {
		got, err := config.ParseReloadKey(raw)
		if err == nil {
			t.Errorf("ParseReloadKey(%q) = %x, want error", raw, got)
			continue
		}
		if !strings.Contains(err.Error(), "invalid preferences.reload_key") {
			t.Errorf("ParseReloadKey(%q) error = %q, want substring 'invalid preferences.reload_key'", raw, err)
		}
	}
}

func TestParseReloadKey_JSONSchemaParity(t *testing.T) {
	t.Parallel()

	extractPattern := func(kind schemas.Kind) (string, string) {
		t.Helper()
		raw, err := schemas.Bytes(kind)
		if err != nil {
			t.Fatalf("schemas.Bytes(%q): %v", kind, err)
		}
		var doc struct {
			Defs struct {
				Preferences struct {
					Properties struct {
						ReloadKey struct {
							Default string `json:"default"`
							Pattern string `json:"pattern"`
						} `json:"reload_key"`
					} `json:"properties"`
				} `json:"Preferences"`
			} `json:"$defs"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("unmarshal %s schema: %v", kind, err)
		}
		rk := doc.Defs.Preferences.Properties.ReloadKey
		if rk.Pattern == "" {
			t.Fatalf("%s schema missing $defs.Preferences.properties.reload_key.pattern", kind)
		}
		return rk.Pattern, rk.Default
	}

	configPattern, configDefault := extractPattern(schemas.KindConfig)
	projectPattern, projectDefault := extractPattern(schemas.KindProject)
	if configPattern != projectPattern {
		t.Fatalf("schema reload_key pattern mismatch: config=%q project=%q", configPattern, projectPattern)
	}
	if configDefault != config.DefaultReloadKey {
		t.Errorf("config schema reload_key default = %q, want %q", configDefault, config.DefaultReloadKey)
	}
	if projectDefault != "" {
		t.Errorf("project schema reload_key default = %q, want empty", projectDefault)
	}
	re := regexp.MustCompile(configPattern)

	var candidates []string
	for b := 0; b <= 0x7F; b++ {
		ch := string(rune(b))
		candidates = append(candidates,
			"ctrl+"+ch, "CTRL+"+ch,
			"ctrl+]>"+ch, "ctrl+]>ctrl+"+ch, "CTRL+]>CTRL+"+ch,
		)
	}
	candidates = append(candidates,
		"", " ", "   ",
		" ctrl+\\", "ctrl+\\ ", "ctrl+] >r", "ctrl+]> r", "ctrl+]>r ",
		"ctrl+>", "ctrl+]>ctrl+", "ctrl+]>ab", "ctrl+]>ctrl+ab",
		"ctrl+]>r>x", "ctrl+space", "alt+r", "r",
		"ctrl+]\n", "ctrl+]>\u212A", "ctrl+a>ctrl+\u212A", "ctrl+a>\x80",
	)
	for _, in := range candidates {
		_, err := config.ParseReloadKey(in)
		goOK := err == nil
		schemaOK := re.MatchString(in)
		if goOK != schemaOK {
			t.Errorf("parity mismatch for %q: ParseReloadKey=%v (err=%v), schema=%v", in, goOK, err, schemaOK)
		}
	}
}

func TestResolvePreferences_ReloadKey(t *testing.T) {
	t.Parallel()

	def := config.ResolvePreferences(nil, nil)
	if def.ReloadKey != config.DefaultReloadKey {
		t.Errorf("default ReloadKey = %q, want %q", def.ReloadKey, config.DefaultReloadKey)
	}

	global := &config.Preferences{ReloadKey: "ctrl+]>r"}
	if got := config.ResolvePreferences(global, nil); got.ReloadKey != "ctrl+]>r" {
		t.Errorf("global ReloadKey = %q, want ctrl+]>r", got.ReloadKey)
	}

	// Partial project override preserves global reload_key.
	if got := config.ResolvePreferences(global, &config.Preferences{ShowInfo: config.ShowInfoBool(false)}); got.ReloadKey != "ctrl+]>r" {
		t.Errorf("partial project override ReloadKey = %q, want ctrl+]>r", got.ReloadKey)
	}

	// Project override replaces global reload_key.
	if got := config.ResolvePreferences(global, &config.Preferences{ReloadKey: "ctrl+a>ctrl+r"}); got.ReloadKey != "ctrl+a>ctrl+r" {
		t.Errorf("project override ReloadKey = %q, want ctrl+a>ctrl+r", got.ReloadKey)
	}

	// If user sets tui_key: "ctrl+\\" without setting reload_key, default reload_key clears to "".
	if got := config.ResolvePreferences(&config.Preferences{TUIKey: "ctrl+\\"}, nil); got.ReloadKey != "" {
		t.Errorf("ReloadKey when tui_key=ctrl+\\ and reload_key unset = %q, want empty", got.ReloadKey)
	}
	if got := config.ResolvePreferences(nil, &config.Preferences{TUIKey: "CTRL+\\"}); got.ReloadKey != "" {
		t.Errorf("ReloadKey when project tui_key=CTRL+\\ and reload_key unset = %q, want empty", got.ReloadKey)
	}
}

func TestUsageConfig_UnmarshalAndValidate(t *testing.T) {
	t.Parallel()

	// Unset usage block defaults to 5m enabled.
	var emptyCfg config.Config
	if d, ok := emptyCfg.UsageRefreshInterval(); d != config.DefaultUsageRefreshInterval || !ok {
		t.Fatalf("empty UsageRefreshInterval() = (%v, %v), want (%v, true)", d, ok, config.DefaultUsageRefreshInterval)
	}
	if err := emptyCfg.ValidateUsage(); err != nil {
		t.Fatalf("empty ValidateUsage() unexpected error: %v", err)
	}

	validCases := []struct {
		name        string
		yaml        string
		wantDur     time.Duration
		wantEnabled bool
	}{
		{"empty string default", "usage:\n  refresh_interval: \"\"\n", 5 * time.Minute, true},
		{"unquoted zero", "usage:\n  refresh_interval: 0\n", 0, false},
		{"quoted zero", "usage:\n  refresh_interval: \"0\"\n", 0, false},
		{"zero seconds", "usage:\n  refresh_interval: \"0s\"\n", 0, false},
		{"zero minutes", "usage:\n  refresh_interval: \"0m\"\n", 0, false},
		{"off lowercase", "usage:\n  refresh_interval: off\n", 0, false},
		{"off mixed case and spaces", "usage:\n  refresh_interval: \"  OFF  \"\n", 0, false},
		{"minimum 30s", "usage:\n  refresh_interval: 30s\n", 30 * time.Second, true},
		{"ten minutes", "usage:\n  refresh_interval: 10m\n", 10 * time.Minute, true},
		{"one hour", "usage:\n  refresh_interval: 1h\n", time.Hour, true},
	}
	for _, tc := range validCases {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			t.Parallel()
			var cfg config.Config
			if err := yaml.Unmarshal([]byte(tc.yaml), &cfg); err != nil {
				t.Fatalf("yaml.Unmarshal: %v", err)
			}
			if err := cfg.ValidateUsage(); err != nil {
				t.Fatalf("ValidateUsage() unexpected error: %v", err)
			}
			gotDur, gotEnabled := cfg.UsageRefreshInterval()
			if gotDur != tc.wantDur || gotEnabled != tc.wantEnabled {
				t.Errorf("UsageRefreshInterval() = (%v, %v), want (%v, %v)", gotDur, gotEnabled, tc.wantDur, tc.wantEnabled)
			}
		})
	}

	invalidCases := []struct {
		name string
		raw  string
	}{
		{"below minimum 29s", "29s"},
		{"sub-second 500ms", "500ms"},
		{"negative duration", "-5m"},
		{"invalid string", "notaduration"},
	}
	for _, tc := range invalidCases {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := &config.Config{Usage: &config.UsageConfig{RefreshInterval: tc.raw}}
			if err := cfg.ValidateUsage(); err == nil {
				t.Errorf("ValidateUsage(%q) = nil, want error", tc.raw)
			}
		})
	}
}

func TestShowInfoMode_BoolAndStringCompat(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		yaml string
		want config.ShowInfoMode
	}{
		{"bool true", "preferences:\n  show_info: true\n", config.ShowInfoAlways},
		{"bool false", "preferences:\n  show_info: false\n", config.ShowInfoOff},
		{"string always", "preferences:\n  show_info: always\n", config.ShowInfoAlways},
		{"string warnings", "preferences:\n  show_info: warnings\n", config.ShowInfoWarnings},
		{"string off", "preferences:\n  show_info: off\n", config.ShowInfoOff},
		{"case-insensitive trimmed", "preferences:\n  show_info: \" WaRnInGs \"\n", config.ShowInfoWarnings},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var cfg config.Config
			if err := yaml.Unmarshal([]byte(tc.yaml), &cfg); err != nil {
				t.Fatalf("yaml.Unmarshal: %v", err)
			}
			if cfg.Preferences == nil || cfg.Preferences.ShowInfo == nil {
				t.Fatal("expected Preferences.ShowInfo to be non-nil")
			}
			if got := *cfg.Preferences.ShowInfo; got != tc.want {
				t.Errorf("ShowInfo = %q, want %q", got, tc.want)
			}
			if got := cfg.Preferences.ShowInfo.EffectiveMode(); got != tc.want {
				t.Errorf("EffectiveMode() = %q, want %q", got, tc.want)
			}
			if got, wantEnabled := cfg.Preferences.ShowInfo.Enabled(), tc.want != config.ShowInfoOff; got != wantEnabled {
				t.Errorf("Enabled() = %v, want %v", got, wantEnabled)
			}
		})
	}

	var bogus config.Config
	if err := yaml.Unmarshal([]byte("preferences:\n  show_info: bogus\n"), &bogus); err == nil {
		t.Error("expected yaml.Unmarshal error for show_info: bogus")
	}

	// Project layer override "warnings" over global true.
	global := &config.Preferences{ShowInfo: config.ShowInfoBool(true)}
	project := &config.Preferences{ShowInfo: config.ShowInfoModePtr(config.ShowInfoWarnings)}
	resolved := config.ResolvePreferences(global, project)
	if resolved.ShowInfo.EffectiveMode() != config.ShowInfoWarnings {
		t.Errorf("ResolvePreferences ShowInfo = %q, want %q", resolved.ShowInfo.EffectiveMode(), config.ShowInfoWarnings)
	}
}

func TestPreferences_LaunchpadLayoutValidationAndResolution(t *testing.T) {
	t.Parallel()

	var nilPrefs *config.Preferences
	if got := nilPrefs.EffectiveLaunchpadLayout(); got != config.LaunchpadLayoutCentered {
		t.Fatalf("nil.EffectiveLaunchpadLayout() = %q, want %q", got, config.LaunchpadLayoutCentered)
	}
	if got := (&config.Preferences{}).EffectiveLaunchpadLayout(); got != config.LaunchpadLayoutCentered {
		t.Fatalf("empty.EffectiveLaunchpadLayout() = %q, want %q", got, config.LaunchpadLayoutCentered)
	}

	for _, layout := range []string{"", config.LaunchpadLayoutCentered, config.LaunchpadLayoutInline, config.LaunchpadLayoutFullscreen} {
		if err := (&config.Preferences{LaunchpadLayout: layout}).Validate(); err != nil {
			t.Fatalf("Validate(%q) unexpected error: %v", layout, err)
		}
	}
	if err := (&config.Preferences{LaunchpadLayout: "floating"}).Validate(); err == nil {
		t.Fatal("expected Validate error for invalid launchpad_layout")
	}

	def := config.ResolvePreferences(nil, nil)
	if def.LaunchpadLayout != config.LaunchpadLayoutCentered {
		t.Fatalf("default LaunchpadLayout = %q, want %q", def.LaunchpadLayout, config.LaunchpadLayoutCentered)
	}
	glob := &config.Preferences{LaunchpadLayout: config.LaunchpadLayoutInline}
	if got := config.ResolvePreferences(glob, nil); got.LaunchpadLayout != config.LaunchpadLayoutInline {
		t.Fatalf("global LaunchpadLayout = %q, want %q", got.LaunchpadLayout, config.LaunchpadLayoutInline)
	}
	proj := &config.Preferences{LaunchpadLayout: config.LaunchpadLayoutFullscreen}
	if got := config.ResolvePreferences(glob, proj); got.LaunchpadLayout != config.LaunchpadLayoutFullscreen {
		t.Fatalf("project override LaunchpadLayout = %q, want %q", got.LaunchpadLayout, config.LaunchpadLayoutFullscreen)
	}
	if got := config.ResolvePreferences(glob, &config.Preferences{}); got.LaunchpadLayout != config.LaunchpadLayoutInline {
		t.Fatalf("empty project override dropped LaunchpadLayout: got %q, want %q", got.LaunchpadLayout, config.LaunchpadLayoutInline)
	}
}

func TestDefaultKeyBindings_IncludesInfo(t *testing.T) {
	t.Parallel()

	if got := config.DefaultKeyBindings().Info; got != "i" {
		t.Errorf("DefaultKeyBindings().Info = %q, want %q", got, "i")
	}
	def := config.ResolvePreferences(nil, nil)
	if def.Bindings == nil || def.Bindings.Info != "i" {
		t.Errorf("ResolvePreferences default Bindings.Info = %v, want %q", def.Bindings, "i")
	}
	if err := (&config.Preferences{Bindings: &config.KeyBindings{Info: "bad key"}}).Validate(); err == nil {
		t.Error("expected Validate() error for invalid bindings.info")
	}
}

func TestDefaultKeyBindings_IncludesAsk(t *testing.T) {
	t.Parallel()

	if got := config.DefaultKeyBindings().Ask; got != "a" {
		t.Errorf("DefaultKeyBindings().Ask = %q, want %q", got, "a")
	}
	def := config.ResolvePreferences(nil, nil)
	if def.Bindings == nil || def.Bindings.Ask != "a" {
		t.Errorf("ResolvePreferences default Bindings.Ask = %v, want %q", def.Bindings, "a")
	}
	merged := config.ResolvePreferences(
		&config.Preferences{Bindings: &config.KeyBindings{Ask: "q"}},
		&config.Preferences{Bindings: &config.KeyBindings{Sandbox: "x"}},
	)
	if merged.Bindings == nil || merged.Bindings.Ask != "q" {
		t.Errorf("ResolvePreferences merged Bindings.Ask = %v, want %q", merged.Bindings, "q")
	}
	if err := (&config.Preferences{Bindings: &config.KeyBindings{Ask: "bad key"}}).Validate(); err == nil {
		t.Error("expected Validate() error for invalid bindings.ask")
	}
}

func TestResolveStatusline_EnabledOverride(t *testing.T) {
	t.Parallel()

	if def := config.ResolveStatusline(nil, nil); !def.IsEnabled() {
		t.Error("expected default StatuslineConfig.IsEnabled() == true")
	}
	tr, fl := true, false
	got := config.ResolveStatusline(&config.StatuslineConfig{Enabled: &tr}, &config.StatuslineConfig{Enabled: &fl})
	if got.IsEnabled() {
		t.Error("expected project enabled=false to override global enabled=true")
	}
	reEnabled := config.ResolveStatusline(&config.StatuslineConfig{Enabled: &fl}, &config.StatuslineConfig{Enabled: &tr})
	if !reEnabled.IsEnabled() {
		t.Error("expected project enabled=true to override global enabled=false")
	}
}

func TestValidateMux_RejectsForbiddenCharacters(t *testing.T) {
	t.Parallel()

	badValues := []struct {
		name string
		val  string
	}{
		{"control_char", "ctrl+a\x00"},
		{"del_char", "a\x7fb"},
		{"newline", "a\nb"},
		{"internal_space", "ctrl+a b"},
		{"double_quote", `a"b`},
		{"single_quote", `a'b`},
		{"hash", "a#b"},
		{"semicolon", "a;b"},
	}

	for _, tc := range badValues {
		t.Run("prefix_"+tc.name, func(t *testing.T) {
			cfg := &config.Config{
				Mux: map[string]config.MuxIntegrationConfig{
					"tmux": {Prefix: tc.val},
				},
			}
			if err := cfg.ValidateMux(); err == nil {
				t.Fatalf("expected ValidateMux error for prefix %q", tc.val)
			}
		})
		t.Run("key_"+tc.name, func(t *testing.T) {
			cfg := &config.Config{
				Mux: map[string]config.MuxIntegrationConfig{
					"tmux": {Prefix: "ctrl+a", Keys: config.KeyBindings{Menu: tc.val}},
				},
			}
			if err := cfg.ValidateMux(); err == nil {
				t.Fatalf("expected ValidateMux error for keys.menu %q", tc.val)
			}
		})
		t.Run("ask_"+tc.name, func(t *testing.T) {
			cfg := &config.Config{
				Mux: map[string]config.MuxIntegrationConfig{
					"tmux": {Prefix: "ctrl+a", Keys: config.KeyBindings{Ask: tc.val}},
				},
			}
			if err := cfg.ValidateMux(); err == nil {
				t.Fatalf("expected ValidateMux error for keys.ask %q", tc.val)
			}
		})
	}
}
