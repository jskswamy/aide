package launcher

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/provision"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/trust"
	"github.com/jskswamy/aide/internal/ui"
)

func boolPtr(b bool) *bool { return &b }

func TestBuildStatusSnapshot_AgentBinaryAndAutoApprove(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	cfgDir := filepath.Join(home, ".config", "aide")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		DefaultContext: "work",
		Preferences:    &config.Preferences{Yolo: boolPtr(true)},
		Agents: map[string]config.AgentDef{
			"claude": {Binary: "custom-claude"},
		},
		Contexts: map[string]config.Context{
			"work": {Agent: "claude"},
		},
	}

	lookPath := func(bin string) (string, error) {
		if bin == "custom-claude" {
			return "/mock/bin/custom-claude", nil
		}
		return "", errors.New("not found")
	}

	snap, err := BuildStatusSnapshot(SnapshotOptions{
		Config:    cfg,
		CWD:       repo,
		HomeDir:   home,
		ConfigDir: cfgDir,
		LookPath:  lookPath,
	})
	if err != nil {
		t.Fatalf("BuildStatusSnapshot() error = %v", err)
	}
	if snap.AgentBinaryPath != "/mock/bin/custom-claude" {
		t.Errorf("AgentBinaryPath = %q, want /mock/bin/custom-claude", snap.AgentBinaryPath)
	}
	if !snap.AutoApprove {
		t.Errorf("AutoApprove = false, want true from Preferences.Yolo")
	}

	// --no-yolo overrides Preferences.Yolo=true.
	snapNoYolo, err := BuildStatusSnapshot(SnapshotOptions{
		Config:    cfg,
		CWD:       repo,
		HomeDir:   home,
		ConfigDir: cfgDir,
		LookPath:  lookPath,
		NoYolo:    true,
	})
	if err != nil {
		t.Fatalf("BuildStatusSnapshot(NoYolo) error = %v", err)
	}
	if snapNoYolo.AutoApprove {
		t.Errorf("AutoApprove with NoYolo=true = true, want false")
	}
}

func TestBuildStatusSnapshot_GuardsActiveSkippedAndOverrides(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	cfgDir := filepath.Join(home, ".config", "aide")
	overrideGitCfg := filepath.Join(home, "custom-gitconfig")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(overrideGitCfg, []byte("[user]\n\tname = test\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg-cfg"))
	t.Setenv("GIT_CONFIG_GLOBAL", overrideGitCfg)

	cfg := &config.Config{
		DefaultContext: "work",
		Agents:         map[string]config.AgentDef{"claude": {Binary: "claude"}},
		Contexts:       map[string]config.Context{"work": {Agent: "claude"}},
	}

	snap, err := BuildStatusSnapshot(SnapshotOptions{
		Config:    cfg,
		CWD:       repo,
		HomeDir:   home,
		ConfigDir: cfgDir,
		LookPath:  func(s string) (string, error) { return "/usr/bin/" + s, nil },
	})
	if err != nil {
		t.Fatalf("BuildStatusSnapshot() error = %v", err)
	}

	if len(snap.ActiveGuards) == 0 {
		t.Fatal("expected active guards")
	}
	if len(snap.SkippedGuards) == 0 {
		t.Fatal("expected skipped guards (e.g. dev-credentials or aide-secrets)")
	}
	for _, g := range snap.ActiveGuards {
		if g.Reason != "" {
			t.Errorf("active guard %q unexpectedly has skip reason %q", g.Name, g.Reason)
		}
	}
	for _, g := range snap.SkippedGuards {
		if len(g.Protected) > 0 || len(g.Allowed) > 0 || len(g.Readable) > 0 {
			t.Errorf("skipped guard %q should not be mixed with active rules: %+v", g.Name, g)
		}
	}

	var sawGitOverride bool
	for _, g := range snap.ActiveGuards {
		if g.Name == "git-integration" {
			for _, ov := range g.Overrides {
				if ov.EnvVar == "GIT_CONFIG_GLOBAL" && ov.Value == overrideGitCfg {
					sawGitOverride = true
				}
			}
		}
	}
	if !sawGitOverride {
		t.Errorf("expected GIT_CONFIG_GLOBAL GuardOverride on git-integration; active guards = %+v", snap.ActiveGuards)
	}
	if !slices.Contains(snap.OptInGuardsOff, "ssh") {
		t.Errorf("OptInGuardsOff = %v, want ssh", snap.OptInGuardsOff)
	}
}

func TestBuildStatusSnapshot_NeverAllowEnvWithZeroCapabilities(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	cfgDir := filepath.Join(home, ".config", "aide")
	_ = os.MkdirAll(repo, 0o755)
	_ = os.MkdirAll(cfgDir, 0o755)

	cfg := &config.Config{
		DefaultContext: "work",
		NeverAllowEnv:  []string{"AWS_SECRET_ACCESS_KEY", "STRIPE_API_KEY"},
		Agents:         map[string]config.AgentDef{"claude": {Binary: "claude"}},
		Contexts:       map[string]config.Context{"work": {Agent: "claude"}},
	}

	snap, err := BuildStatusSnapshot(SnapshotOptions{
		Config:    cfg,
		CWD:       repo,
		HomeDir:   home,
		ConfigDir: cfgDir,
		LookPath:  func(s string) (string, error) { return "/usr/bin/" + s, nil },
	})
	if err != nil {
		t.Fatalf("BuildStatusSnapshot() error = %v", err)
	}
	if len(snap.Capabilities) != 0 {
		t.Fatalf("expected 0 active capabilities, got %d", len(snap.Capabilities))
	}
	found := map[string]ui.EnvItem{}
	for _, item := range snap.EnvItems {
		found[item.Key] = item
	}
	for _, key := range cfg.NeverAllowEnv {
		it, ok := found[key]
		if !ok {
			t.Fatalf("EnvItems missing never_allow_env %q; got %+v", key, snap.EnvItems)
		}
		if !it.Blocked || it.Annotation != "never-allow" {
			t.Errorf("EnvItem %q = %+v, want Blocked=true Annotation=never-allow", key, it)
		}
	}
}

func TestBuildStatusSnapshot_PostureAlerts(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	cfgDir := filepath.Join(home, ".config", "aide")
	stateDir := filepath.Join(home, ".local", "state", "aide")
	_ = os.MkdirAll(repo, 0o755)
	_ = os.MkdirAll(cfgDir, 0o755)
	_ = os.MkdirAll(stateDir, 0o755)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))

	// Write untrusted .aide.yaml.
	if err := os.WriteFile(filepath.Join(repo, ".aide.yaml"), []byte("capabilities: [go]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Write config.yaml + profiles/work.yaml so DriftStatus sees a valid file and declared MCP triggers drift.
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(cfgDir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("default_profile: work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "work.yaml"), []byte("agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.LoadQuiet(cfgDir, repo)
	if err != nil {
		t.Fatalf("LoadQuiet: %v", err)
	}
	cfg.Contexts["work"] = config.Context{
		Agent:      "claude",
		MCPServers: []string{"fs"},
	}
	cfg.MCPServers = config.MCPServerMap{
		"fs": {Command: "npx", Args: []string{"server"}},
	}

	snap, err := BuildStatusSnapshot(SnapshotOptions{
		Config:              cfg,
		CWD:                 repo,
		HomeDir:             home,
		ConfigDir:           cfgDir,
		StateDir:            stateDir,
		Yolo:                true,
		UnrestrictedNetwork: true,
		LookPath:            func(s string) (string, error) { return "/usr/bin/" + s, nil },
	})
	if err != nil {
		t.Fatalf("BuildStatusSnapshot() error = %v", err)
	}

	codes := map[string]bool{}
	for _, a := range snap.PostureAlerts {
		codes[a.Code] = true
	}
	for _, want := range []string{"auto_approve", "project.untrusted", "network.unrestricted", "provision.drift"} {
		if !codes[want] {
			t.Errorf("PostureAlerts missing %q; got %+v", want, snap.PostureAlerts)
		}
	}
}

func TestBuildStatusSnapshot_DegradedFromEnvInsideSandbox(t *testing.T) {
	t.Setenv("AIDE_SANDBOX", "on")
	t.Setenv("AIDE_PROFILE", "work")
	t.Setenv("AIDE_AGENT", "claude")
	t.Setenv("AIDE_CAPS", "go,aws")
	t.Setenv("AIDE_NETWORK_MODE", "unrestricted")
	t.Setenv("AIDE_AUTO_APPROVE", "1")
	t.Setenv("AIDE_TRUST", "untrusted")
	t.Setenv("AIDE_GATEWAY", "corp")

	snap, err := BuildStatusSnapshot(SnapshotOptions{
		ConfigErr: fs.ErrPermission,
		CWD:       "/tmp/repo",
	})
	if err != nil {
		t.Fatalf("expected nil error on degraded sandbox snapshot, got %v", err)
	}
	if !snap.DegradedFromEnv || !snap.InsideSandbox {
		t.Fatalf("DegradedFromEnv=%v InsideSandbox=%v, want both true", snap.DegradedFromEnv, snap.InsideSandbox)
	}
	if snap.Profile != "work" || snap.Agent != "claude" || snap.NetworkMode != "unrestricted" || !snap.AutoApprove {
		t.Errorf("unexpected degraded fields: %+v", snap)
	}
	if len(snap.Capabilities) != 2 || snap.Capabilities[0].Name != "go" || snap.Capabilities[1].Name != "aws" {
		t.Errorf("Capabilities = %+v, want [go aws]", snap.Capabilities)
	}
	if len(snap.PostureAlerts) == 0 {
		t.Error("expected PostureAlerts in degraded snapshot")
	}
}

func TestBuildStatusSnapshot_RecentDiagnoseAndLiveSessions(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	cfgDir := filepath.Join(home, ".config", "aide")
	stateDir := filepath.Join(home, "state")
	cacheDir := filepath.Join(home, "cache")
	diagDir := filepath.Join(cacheDir, "aide", "diagnose")
	_ = os.MkdirAll(repo, 0o755)
	_ = os.MkdirAll(cfgDir, 0o755)
	_ = os.MkdirAll(diagDir, 0o755)

	oldFile := filepath.Join(diagDir, "2020-01-01T00-00-00Z-11111111.md")
	recentFile := filepath.Join(diagDir, "2026-12-10T10-00-00Z-22222222.md")
	_ = os.WriteFile(oldFile, []byte("# aide diagnose report\n\n## TL;DR\n\nexit=1 runtime=100ms - fast-fail (<500ms)\n"), 0o600)
	_ = os.WriteFile(recentFile, []byte("# aide diagnose report\n\n## TL;DR\n\nexit=2 runtime=300ms - fast-fail (<500ms)\n\n## Child output (last 10 bytes)\n\n```\nbam\n```\n"), 0o600)
	oldTime := time.Now().Add(-30 * time.Hour)
	recentTime := time.Now().Add(-2 * time.Hour)
	_ = os.Chtimes(oldFile, oldTime, oldTime)
	_ = os.Chtimes(recentFile, recentTime, recentTime)

	// Register live sessionctl metadata for current test process.
	pid := os.Getpid()
	startTime, err := sessionctl.ProcessStartTime(pid)
	if err != nil {
		t.Fatalf("ProcessStartTime(%d): %v", pid, err)
	}
	sid := "550e8400-e29b-41d4-a716-446655440000"
	metaBytes, err := json.Marshal(sessionctl.Meta{
		SchemaVersion: sessionctl.SchemaVersion,
		PID:           pid,
		StartTime:     startTime,
		AideSessionID: sid,
		Socket:        filepath.Join(stateDir, "ctl", "api.sock"),
		CWD:           repo,
		ProjectRoot:   repo,
		Profile:       "work",
		Harness:       "claude",
	})
	if err != nil {
		t.Fatalf("Marshal Meta: %v", err)
	}
	if err := os.MkdirAll(sessionctl.InstanceDir(stateDir, pid), 0o700); err != nil {
		t.Fatalf("MkdirAll InstanceDir: %v", err)
	}
	if err := os.WriteFile(sessionctl.MetaPath(stateDir, pid), metaBytes, 0o600); err != nil {
		t.Fatalf("WriteFile MetaPath: %v", err)
	}

	cfg := &config.Config{
		DefaultContext: "work",
		Agents:         map[string]config.AgentDef{"claude": {Binary: "claude"}},
		Contexts:       map[string]config.Context{"work": {Agent: "claude"}},
	}

	snap, err := BuildStatusSnapshot(SnapshotOptions{
		Config:      cfg,
		CWD:         repo,
		HomeDir:     home,
		ConfigDir:   cfgDir,
		StateDir:    stateDir,
		CacheDir:    cacheDir,
		LiveSession: &session.State{AideSessionID: sid},
		LookPath:    func(s string) (string, error) { return "/usr/bin/" + s, nil },
	})
	if err != nil {
		t.Fatalf("BuildStatusSnapshot() error = %v", err)
	}
	if snap.RecentDiagnose == nil {
		t.Fatal("expected RecentDiagnose to be populated")
	}
	if snap.RecentDiagnose.Path != recentFile {
		t.Errorf("RecentDiagnose.Path = %q, want %q", snap.RecentDiagnose.Path, recentFile)
	}
	if snap.RecentDiagnose.Classification != "fast-fail (<500ms)" {
		t.Errorf("Classification = %q, want fast-fail (<500ms)", snap.RecentDiagnose.Classification)
	}
	if len(snap.LiveSessions) != 1 || !snap.LiveSessions[0].Current || snap.LiveSessions[0].PID != pid {
		t.Errorf("LiveSessions = %+v, want 1 current session with PID %d", snap.LiveSessions, pid)
	}
}

func TestSnapshot_ToBannerDataRoundTrip(t *testing.T) {
	snap := &status.Snapshot{
		Profile:             "work",
		ProfileIcon:         "💼",
		MatchReason:         "default_context (work)",
		ProfileSource:       "default",
		Agent:               "claude",
		AgentIcon:           "🤖",
		AgentBinaryPath:     "/usr/bin/claude",
		Harness:             "claude",
		HarnessSource:       "profile",
		HarnessConfigDir:    "~/.claude-work",
		AvailableHarnesses:  []ui.HarnessOption{{Name: "pi", ConfigDir: "~/.pi-work"}},
		AuthMode:            "api",
		CredentialSource:    "profile",
		CredentialSelection: []string{"anthropic"},
		Credentials:         []ui.CredentialInfo{{Name: "anthropic", Env: []string{"ANTHROPIC_API_KEY"}}},
		GatewayChoices:      []ui.CredentialInfo{{Name: "anthropic", Harness: "claude", Choice: "anthropic"}},
		AvailableGateways:   []ui.GatewayOption{{Name: "corp"}},
		SecretStore:         "work",
		SecretKeys:          []string{"KEY_A"},
		ProjectLayers:       []ui.TrustInfo{{Status: "untrusted", Path: ".aide.yaml"}},
		InheritedGrants:     []ui.InheritedGrant{{Kind: "writable", Value: "~/w", Source: "../.aide.yaml"}},
		NetworkMode:         "outbound",
		AllowPorts:          []int{443, 8443},
		ActiveGuards:        []ui.GuardDisplay{{Name: "base"}},
		SkippedGuards:       []ui.GuardDisplay{{Name: "ssh", Reason: "disabled"}},
		OptInGuardsOff:      []string{"ssh"},
		GuardHints:          []string{"hint"},
		ExtraWritable:       []string{"~/out"},
		ExtraReadable:       []string{"~/data"},
		ExtraDenied:         []string{"~/secret"},
		NeverAllowPaths:     []string{"~/.ssh"},
		Capabilities:        []ui.CapabilityDisplay{{Name: "go", FreshGrant: true}},
		DisabledCaps:        []ui.CapabilityDisplay{{Name: "docker", Disabled: true}},
		SuggestedCaps:       []ui.CapabilityDisplay{{Name: "aws", Suggested: true}},
		EnvItems:            []ui.EnvItem{{Key: "FOO", Badge: "📌", Annotation: "= bar"}},
		CompositionWarnings: []string{"comp"},
		AutoApprove:         true,
		ProvisionDrift:      provision.DriftConfigChanged,
		ProvisionDriftMsg:   "drift",
		PreLaunchNotices:    []string{"notice"},
	}

	if !snap.HasFreshGrant() {
		t.Error("HasFreshGrant() = false, want true")
	}
	b := snap.ToBannerData()
	if b.ContextName != "work" || b.AgentName != "claude" || b.AgentPath != "/usr/bin/claude" {
		t.Errorf("unexpected banner identity fields: %+v", b)
	}
	if b.Sandbox == nil || b.Sandbox.Network != "outbound only" || b.Sandbox.Ports != "443, 8443" {
		t.Errorf("unexpected banner sandbox: %+v", b.Sandbox)
	}
	if b.Trust == nil || b.Trust.Status != "untrusted" || len(b.TrustFiles) != 1 {
		t.Errorf("unexpected banner trust: %+v / %+v", b.Trust, b.TrustFiles)
	}
	if !b.AutoApprove || !b.Yolo {
		t.Errorf("AutoApprove=%v Yolo=%v, want true", b.AutoApprove, b.Yolo)
	}
	if len(b.Warnings) != 2 { // PreLaunchNotices + ProvisionDriftMsg
		t.Errorf("Warnings = %v, want [notice, drift]", b.Warnings)
	}
}

func TestBuildStatusSnapshot_LiveSessionOverridesPathsAndSecretRefs(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	cfgDir := filepath.Join(home, ".config", "aide")
	_ = os.MkdirAll(repo, 0o755)
	_ = os.MkdirAll(cfgDir, 0o755)

	cfg := &config.Config{
		DefaultContext: "work",
		NeverAllow:     []string{"~/.ssh"},
		NeverAllowEnv:  []string{"BLOCKED_SECRET"},
		Agents:         map[string]config.AgentDef{"claude": {Binary: "claude"}},
		Sandboxes: map[string]config.SandboxPolicy{
			"base": {
				WritableExtra: []string{"~/cfg-rw", "~/shared-demoted"},
				ReadableExtra: []string{"~/cfg-ro"},
				DeniedExtra:   []string{"~/cfg-deny"},
			},
		},
		Contexts: map[string]config.Context{
			"work": {
				Agent:   "claude",
				Sandbox: &config.SandboxRef{ProfileName: "base"},
				Env:     map[string]string{"STATIC_VAR": "hello"},
			},
		},
	}

	live := &session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440099",
		Profile:       "work",
		ExtraWritable: []string{"~/live-rw/", filepath.Join(home, "cfg-rw"), "~/.ssh/id_ed25519"},
		ExtraReadable: []string{"~/live-ro", filepath.Join(home, "cfg-ro") + "/"},
		ExtraDenied:   []string{"~/live-deny", "~/shared-demoted"},
		SessionEnv:    map[string]string{"LIVE_ENV": "val"},
		SessionSecretRefs: map[string]session.SecretRef{
			"Z_TOKEN":        {Store: "work", Key: "z_key"},
			"A_TOKEN":        {Store: "default", Key: "a_key"},
			"BLOCKED_SECRET": {Store: "work", Key: "blocked_key"},
		},
	}

	snap, err := BuildStatusSnapshot(SnapshotOptions{
		Config:      cfg,
		CWD:         repo,
		HomeDir:     home,
		ConfigDir:   cfgDir,
		LiveSession: live,
		LookPath:    func(s string) (string, error) { return "/usr/bin/" + s, nil },
	})
	if err != nil {
		t.Fatalf("BuildStatusSnapshot() error = %v", err)
	}

	// ExtraWritable: ~/cfg-rw (deduped) + ~/live-rw; ~/shared-demoted removed because ExtraDenied wins; ~/.ssh/id_ed25519 filtered by never_allow.
	if !slices.Equal(snap.ExtraWritable, []string{"~/cfg-rw", "~/live-rw"}) {
		t.Errorf("ExtraWritable = %v, want [~/cfg-rw ~/live-rw]", snap.ExtraWritable)
	}
	if !slices.Equal(snap.ExtraReadable, []string{"~/cfg-ro", "~/live-ro"}) {
		t.Errorf("ExtraReadable = %v, want [~/cfg-ro ~/live-ro]", snap.ExtraReadable)
	}
	if !slices.Equal(snap.ExtraDenied, []string{"~/cfg-deny", "~/live-deny", "~/shared-demoted"}) {
		t.Errorf("ExtraDenied = %v, want [~/cfg-deny ~/live-deny ~/shared-demoted]", snap.ExtraDenied)
	}

	envByKey := make(map[string]ui.EnvItem, len(snap.EnvItems))
	for _, it := range snap.EnvItems {
		envByKey[it.Key] = it
	}
	for _, wantKey := range []string{"STATIC_VAR", "LIVE_ENV", "A_TOKEN", "Z_TOKEN", "BLOCKED_SECRET"} {
		if _, ok := envByKey[wantKey]; !ok {
			t.Fatalf("EnvItems missing %q; got %+v", wantKey, snap.EnvItems)
		}
	}
	if aTok := envByKey["A_TOKEN"]; aTok.Badge != "🔐" || !strings.Contains(aTok.Annotation, "default:a_key") || aTok.ResolvedValue != "" {
		t.Errorf("A_TOKEN EnvItem = %+v, want SOPS ref badge/annotation and empty ResolvedValue", aTok)
	}
	if zTok := envByKey["Z_TOKEN"]; zTok.Badge != "🔐" || !strings.Contains(zTok.Annotation, "work:z_key") {
		t.Errorf("Z_TOKEN EnvItem = %+v, want SOPS ref badge/annotation", zTok)
	}
	if blk := envByKey["BLOCKED_SECRET"]; !blk.Blocked || blk.Annotation != "never-allow" {
		t.Errorf("BLOCKED_SECRET EnvItem = %+v, want Blocked=true never-allow", blk)
	}
}

func TestResolveProvisionDrift_LegacyStateFallback(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	cfgDir := filepath.Join(home, ".config", "aide")
	emptyXDGState := filepath.Join(home, "xdg-state")
	for _, d := range []string{repo, cfgDir, emptyXDGState} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", emptyXDGState)

	// Seed legacy managed.json at ~/.local/state/aide/managed.json while XDG_STATE_HOME is empty.
	legacyStatePath := filepath.Join(home, ".local", "state", "aide", "managed.json")
	if err := provision.SaveState(legacyStatePath, &provision.ManagedState{
		Contexts: map[string]*provision.ContextState{
			"work": {
				ConfigHash: "stale-hash",
				SyncedAt:   time.Now().UTC(),
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "provisioning.yaml"), []byte("mcp_servers:\n  demo:\n    command: echo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "work.yaml"), []byte("agent: claude\nmcp_servers:\n  - demo\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.LoadQuiet(cfgDir, repo)
	if err != nil {
		t.Fatalf("config.LoadQuiet: %v", err)
	}

	look := func(s string) (string, error) { return "/usr/bin/" + s, nil }
	cliStateDir := fsutil.StateDir(home)

	snap, err := BuildStatusSnapshot(SnapshotOptions{
		CWD:       repo,
		HomeDir:   home,
		ConfigDir: cfgDir,
		StateDir:  cliStateDir,
		Config:    cfg,
		LookPath:  look,
	})
	if err != nil {
		t.Fatalf("BuildStatusSnapshot: %v", err)
	}
	if snap.ProvisionDrift != provision.DriftConfigChanged {
		t.Fatalf("BuildStatusSnapshot ProvisionDrift = %v, want %v (must honor legacy ~/.local/state/aide/managed.json)",
			snap.ProvisionDrift, provision.DriftConfigChanged)
	}

	rep := EvaluateDoctor(DoctorOptions{
		CWD:       repo,
		HomeDir:   home,
		ConfigDir: cfgDir,
		StateDir:  cliStateDir,
		Config:    cfg,
		LookPath:  look,
	})
	var sawDrifted, sawNeverSynced bool
	for _, f := range rep.Findings {
		if f.ID == "provision.drifted" {
			sawDrifted = true
		}
		if f.ID == "provision.never-synced" {
			sawNeverSynced = true
		}
	}
	if !sawDrifted || sawNeverSynced {
		t.Fatalf("EvaluateDoctor findings mismatch: sawDrifted=%v sawNeverSynced=%v findings=%+v",
			sawDrifted, sawNeverSynced, rep.Findings)
	}
}

func TestBuildStatusSnapshot_SuggestedCapsExcludesDisabled(t *testing.T) {
	makeEnv := func(t *testing.T, projectYAML string, trusted bool) (*status.Snapshot, error) {
		t.Helper()
		home := t.TempDir()
		repo := filepath.Join(home, "repo")
		cfgDir := filepath.Join(home, ".config", "aide")
		for _, d := range []string{repo, cfgDir} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		// Marker files so go and docker are detected by capability.DetectProject.
		if err := os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.com/test\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, "Dockerfile"), []byte("FROM scratch\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: work\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "work.yaml"), []byte("agent: claude\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		ts := trust.NewStore(filepath.Join(home, ".local", "state", "aide"))
		if projectYAML != "" {
			projPath := filepath.Join(repo, ".aide.yaml")
			raw := []byte(projectYAML)
			if err := os.WriteFile(projPath, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			if trusted {
				canon, _ := trust.CanonicalPath(projPath)
				if err := ts.Trust(canon, raw); err != nil {
					t.Fatal(err)
				}
			}
		}

		return BuildStatusSnapshot(SnapshotOptions{
			CWD:         repo,
			HomeDir:     home,
			ConfigDir:   cfgDir,
			TrustStore:  ts,
			WithoutCaps: []string{"go"},
			LookPath:    func(s string) (string, error) { return "/usr/bin/" + s, nil },
		})
	}

	hasSuggested := func(snap *status.Snapshot, name string) bool {
		for _, c := range snap.SuggestedCaps {
			if c.Name == name {
				return true
			}
		}
		return false
	}

	t.Run("WithoutCaps and trusted disabled_capabilities omit suggestions", func(t *testing.T) {
		snap, err := makeEnv(t, "disabled_capabilities:\n  - docker\n", true)
		if err != nil {
			t.Fatalf("BuildStatusSnapshot() error = %v", err)
		}
		if hasSuggested(snap, "go") {
			t.Errorf("go should be excluded from SuggestedCaps when in WithoutCaps; got %+v", snap.SuggestedCaps)
		}
		if hasSuggested(snap, "docker") {
			t.Errorf("docker should be excluded from SuggestedCaps when in trusted disabled_capabilities; got %+v", snap.SuggestedCaps)
		}
	})

	t.Run("untrusted disabled_capabilities does not suppress suggestions", func(t *testing.T) {
		snap, err := makeEnv(t, "disabled_capabilities:\n  - docker\n", false)
		if err != nil {
			t.Fatalf("BuildStatusSnapshot() error = %v", err)
		}
		if hasSuggested(snap, "go") {
			t.Errorf("go should still be excluded from SuggestedCaps via WithoutCaps; got %+v", snap.SuggestedCaps)
		}
		if !hasSuggested(snap, "docker") {
			t.Errorf("docker should still be suggested when .aide.yaml is untrusted; got %+v", snap.SuggestedCaps)
		}
	})
}

func TestBuildStatusSnapshot_InsideSandboxSkipsSecretStoreAndProvisionDrift(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	cfgDir := filepath.Join(home, ".config", "aide")
	stateDir := filepath.Join(home, ".local", "state", "aide")
	for _, d := range []string{repo, cfgDir, stateDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("AIDE_SANDBOX", "on")

	_ = os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o755)
	_ = os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: work\n"), 0o600)
	_ = os.WriteFile(filepath.Join(cfgDir, "profiles", "work.yaml"), []byte("agent: claude\n"), 0o600)

	cfg := &config.Config{
		DefaultContext: "work",
		Agents:         map[string]config.AgentDef{"claude": {Binary: "claude"}},
		MCPServers:     config.MCPServerMap{"fs": {Command: "npx", Args: []string{"server"}}},
		Contexts: map[string]config.Context{
			"work": {
				Agent:      "claude",
				Secret:     "missing-store",
				MCPServers: []string{"fs"},
			},
		},
	}

	snap, err := BuildStatusSnapshot(SnapshotOptions{
		Config:    cfg,
		CWD:       repo,
		HomeDir:   home,
		ConfigDir: cfgDir,
		StateDir:  stateDir,
		LookPath:  func(s string) (string, error) { return "/usr/bin/" + s, nil },
	})
	if err != nil {
		t.Fatalf("BuildStatusSnapshot() error = %v", err)
	}
	if !snap.InsideSandbox {
		t.Fatal("expected InsideSandbox = true")
	}
	if snap.SecretKeyCount != 0 {
		t.Errorf("SecretKeyCount = %d, want 0 inside AIDE_SANDBOX=on", snap.SecretKeyCount)
	}
	if snap.ProvisionDrift != provision.DriftNone {
		t.Errorf("ProvisionDrift = %v, want DriftNone inside AIDE_SANDBOX=on", snap.ProvisionDrift)
	}
	for _, a := range snap.PostureAlerts {
		if a.Code == "provision.drift" {
			t.Errorf("unexpected provision.drift alert inside AIDE_SANDBOX=on: %+v", a)
		}
	}
}

func TestBuildStatusSnapshot_VerifiesAbsoluteAgentBinaryViaLookPath(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	cfgDir := filepath.Join(home, ".config", "aide")
	for _, d := range []string{repo, cfgDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	missingBin := filepath.Join(home, "no-such-claude")
	cfg := &config.Config{
		DefaultContext: "work",
		Agents: map[string]config.AgentDef{
			"claude": {Binary: missingBin},
		},
		Contexts: map[string]config.Context{
			"work": {Agent: "claude"},
		},
	}

	snapMissing, err := BuildStatusSnapshot(SnapshotOptions{
		Config:    cfg,
		CWD:       repo,
		HomeDir:   home,
		ConfigDir: cfgDir,
	})
	if err != nil {
		t.Fatalf("BuildStatusSnapshot(missing abs) error = %v", err)
	}
	if snapMissing.AgentFound || snapMissing.AgentBinaryPath != "" {
		t.Errorf("missing abs binary: AgentFound=%v AgentBinaryPath=%q, want false and empty",
			snapMissing.AgentFound, snapMissing.AgentBinaryPath)
	}

	realBin := filepath.Join(home, "real-claude")
	if err := os.WriteFile(realBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg.Agents["claude"] = config.AgentDef{Binary: realBin}
	snapFound, err := BuildStatusSnapshot(SnapshotOptions{
		Config:    cfg,
		CWD:       repo,
		HomeDir:   home,
		ConfigDir: cfgDir,
	})
	if err != nil {
		t.Fatalf("BuildStatusSnapshot(existing abs) error = %v", err)
	}
	if !snapFound.AgentFound || snapFound.AgentBinaryPath != realBin {
		t.Errorf("existing abs binary: AgentFound=%v AgentBinaryPath=%q, want true and %q",
			snapFound.AgentFound, snapFound.AgentBinaryPath, realBin)
	}
}
