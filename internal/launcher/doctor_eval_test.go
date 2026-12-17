package launcher

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/mux"
	"github.com/jskswamy/aide/internal/provision"
	_ "github.com/jskswamy/aide/internal/provision/agents/hermes"
	"github.com/jskswamy/aide/internal/session"
)

func TestEvaluateDoctor_ProvisionDriftAndNeverSynced(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	cfgDir := filepath.Join(home, ".config", "aide")
	stateDir := filepath.Join(home, ".local", "state", "aide")
	_ = os.MkdirAll(repo, 0o755)
	_ = os.MkdirAll(cfgDir, 0o755)
	_ = os.MkdirAll(stateDir, 0o755)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))

	cfgPath := filepath.Join(cfgDir, "config.yaml")
	_ = os.WriteFile(cfgPath, []byte("profiles:\n  work:\n    agent: claude\n"), 0o600)

	// 1. Zero desired items and no state -> must NOT emit provision.never-synced.
	cleanCfg := &config.Config{
		DefaultContext: "work",
		Agents:         map[string]config.AgentDef{"claude": {Binary: "claude"}},
		Contexts:       map[string]config.Context{"work": {Agent: "claude"}},
	}
	repClean := EvaluateDoctor(DoctorOptions{
		CWD: repo, HomeDir: home, ConfigDir: cfgDir, StateDir: stateDir,
		Config: cleanCfg, LookPath: func(s string) (string, error) { return "/usr/bin/" + s, nil },
	})
	for _, f := range repClean.Findings {
		if f.ID == "provision.never-synced" || f.ID == "provision.drifted" {
			t.Errorf("unexpected finding %q when 0 items desired", f.ID)
		}
	}

	// 2. Declared MCP server with no state -> emits provision.never-synced.
	mcpCfg := cleanCfg.Clone()
	mcpCfg.MCPServers = config.MCPServerMap{"fs": {Command: "npx", Args: []string{"server"}}}
	mcpCfg.Contexts["work"] = config.Context{Agent: "claude", MCPServers: []string{"fs"}}
	repNever := EvaluateDoctor(DoctorOptions{
		CWD: repo, HomeDir: home, ConfigDir: cfgDir, StateDir: stateDir,
		Config: mcpCfg, LookPath: func(s string) (string, error) { return "/usr/bin/" + s, nil },
	})
	var sawNever bool
	for _, f := range repNever.Findings {
		if f.ID == "provision.never-synced" {
			sawNever = true
		}
	}
	if !sawNever {
		t.Errorf("expected provision.never-synced; findings = %+v", repNever.Findings)
	}

	// 3. Stale config_hash in managed.json -> emits provision.drifted.
	statePath := filepath.Join(stateDir, "managed.json")
	_ = os.WriteFile(statePath, []byte(`{"version":1,"contexts":{"work":{"config_hash":"sha256:stale"}}}`), 0o600)
	repDrift := EvaluateDoctor(DoctorOptions{
		CWD: repo, HomeDir: home, ConfigDir: cfgDir, StateDir: stateDir,
		Config: mcpCfg, LookPath: func(s string) (string, error) { return "/usr/bin/" + s, nil },
	})
	var sawDrift bool
	for _, f := range repDrift.Findings {
		if f.ID == "provision.drifted" {
			sawDrift = true
		}
	}
	if !sawDrift {
		t.Errorf("expected provision.drifted; findings = %+v", repDrift.Findings)
	}
}

func TestEvaluateDoctor_ProvisionUnsupportedCapability(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	cfgDir := filepath.Join(home, ".config", "aide")
	stateDir := filepath.Join(home, ".local", "state", "aide")
	_ = os.MkdirAll(repo, 0o755)
	_ = os.MkdirAll(cfgDir, 0o755)
	_ = os.MkdirAll(stateDir, 0o755)

	cfg := &config.Config{
		DefaultContext: "work",
		Agents:         map[string]config.AgentDef{"hermes": {Binary: "hermes"}},
		Plugins: config.PluginMap{
			"p1": config.PluginEntryURLDirect("github:org/repo"),
		},
		Contexts: map[string]config.Context{
			"work": {
				Agent: "hermes",
			},
		},
	}

	rep := EvaluateDoctor(DoctorOptions{
		CWD:       repo,
		HomeDir:   home,
		ConfigDir: cfgDir,
		StateDir:  stateDir,
		Config:    cfg,
		LookPath:  func(s string) (string, error) { return "/usr/bin/" + s, nil },
	})
	var sawUnsupported bool
	for _, f := range rep.Findings {
		if f.ID == "provision.unsupported-capability" && f.Subject == "work.plugins" {
			sawUnsupported = true
		}
	}
	if !sawUnsupported {
		t.Errorf("expected provision.unsupported-capability for work.plugins; got %+v", rep.Findings)
	}
}

func TestEvaluateDoctor_SkillshareTargetsDrifted(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	cfgDir := filepath.Join(home, ".config", "aide")
	ssPath := filepath.Join(home, ".config", "skillshare", "config.yaml")
	_ = os.MkdirAll(repo, 0o755)
	_ = os.MkdirAll(cfgDir, 0o755)
	_ = os.MkdirAll(filepath.Dir(ssPath), 0o755)
	_ = os.WriteFile(ssPath, []byte("targets: {}\n"), 0o600)
	t.Setenv("SKILLSHARE_CONFIG", ssPath)

	cfg := &config.Config{
		DefaultContext: "work",
		Agents:         map[string]config.AgentDef{"claude": {Binary: "claude"}},
		Contexts: map[string]config.Context{
			"work": {
				Agent:      "claude",
				Profile:    "work",
				ConfigDirs: map[string]string{"claude": filepath.Join(home, ".claude-work")},
			},
		},
	}

	rep := EvaluateDoctor(DoctorOptions{
		CWD: repo, HomeDir: home, ConfigDir: cfgDir, Config: cfg,
		LookPath: func(s string) (string, error) { return "/usr/bin/" + s, nil },
	})
	var got *doctor.Finding
	for i := range rep.Findings {
		if rep.Findings[i].ID == "skillshare.targets-drifted" {
			got = &rep.Findings[i]
		}
	}
	wantArgv := []string{"aide", "skillshare", "targets", "--write"}
	if got == nil || !slices.Equal(got.Fix.Argv, wantArgv) {
		t.Errorf("skillshare.targets-drifted = %+v, want Fix.Argv %v", got, wantArgv)
	}
}

func TestEvaluateDoctor_EditorFileOnConfigAndProjectParseFailed(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	cfgDir := filepath.Join(home, ".config", "aide")
	_ = os.MkdirAll(repo, 0o755)
	_ = os.MkdirAll(cfgDir, 0o755)

	cfgPath := filepath.Join(cfgDir, "config.yaml")
	_ = os.WriteFile(cfgPath, []byte("profiles:\n  work: [not\n"), 0o600)
	wantCfgPath, err := filepath.EvalSymlinks(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	repLoadErr := EvaluateDoctor(DoctorOptions{
		CWD: repo, HomeDir: home, ConfigDir: cfgDir,
	})
	var loadFinding *doctor.Finding
	for i := range repLoadErr.Findings {
		if repLoadErr.Findings[i].ID == "config.load-failed" {
			loadFinding = &repLoadErr.Findings[i]
		}
	}
	if loadFinding == nil || loadFinding.EditorFile != wantCfgPath || loadFinding.EditorLine == 0 {
		t.Errorf("config.load-failed = %+v, want EditorFile=%q and EditorLine>0", loadFinding, wantCfgPath)
	}

	// project.parse-failed on ProjectConfigErr.
	projFile := filepath.Join(repo, ".aide.yaml")
	_ = os.WriteFile(projFile, []byte("capabilities: [go]\n"), 0o600)
	wantProjFile, err := filepath.EvalSymlinks(projFile)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		DefaultContext:    "work",
		ProjectConfigPath: projFile,
		ProjectConfigErr:  errors.New("parsing " + projFile + ": yaml: line 4: bad syntax"),
		Agents:            map[string]config.AgentDef{"claude": {Binary: "claude"}},
		Contexts:          map[string]config.Context{"work": {Agent: "claude"}},
	}
	repProjErr := EvaluateDoctor(DoctorOptions{
		CWD: repo, HomeDir: home, ConfigDir: cfgDir, Config: cfg,
		LookPath: func(s string) (string, error) { return "/usr/bin/" + s, nil },
	})
	var projFinding *doctor.Finding
	for i := range repProjErr.Findings {
		if repProjErr.Findings[i].ID == "project.parse-failed" {
			projFinding = &repProjErr.Findings[i]
		}
	}
	if projFinding == nil || projFinding.EditorFile != wantProjFile || projFinding.EditorLine != 4 {
		t.Errorf("project.parse-failed = %+v, want EditorFile=%q EditorLine=4", projFinding, wantProjFile)
	}
}

func TestEvaluateDoctor_OwnedByHereDeduplication(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	cfgDir := filepath.Join(home, ".config", "aide")
	_ = os.MkdirAll(repo, 0o755)
	_ = os.MkdirAll(cfgDir, 0o755)

	cfg := &config.Config{
		DefaultContext: "work",
		Agents: map[string]config.AgentDef{
			"claude": {Binary: "missing-claude"},
			"ghost":  {Binary: "missing-ghost"},
		},
		Contexts: map[string]config.Context{
			"work": {Agent: "claude", Sandbox: &config.SandboxRef{ProfileName: "nope"}},
		},
	}

	rep := EvaluateDoctor(DoctorOptions{
		CWD: repo, HomeDir: home, ConfigDir: cfgDir, Config: cfg,
		LookPath: func(string) (string, error) { return "", errors.New("not found") },
	})

	var sawAgentNotFound, sawClaudeConfigMissing, sawGhostConfigMissing, sawSandboxResolve, sawConfigSandboxRef bool
	for _, f := range rep.Findings {
		switch f.ID {
		case "agent.not-found":
			if f.Subject == "claude" {
				sawAgentNotFound = true
			}
		case "config.agent-not-on-path":
			if f.Subject == "claude" {
				sawClaudeConfigMissing = true
			}
			if f.Subject == "ghost" {
				sawGhostConfigMissing = true
			}
		case "sandbox.resolve-failed":
			if f.Subject == "work" {
				sawSandboxResolve = true
			}
		case "config.sandbox-ref-invalid":
			if f.Subject == "work" {
				sawConfigSandboxRef = true
			}
		}
	}
	if !sawAgentNotFound || sawClaudeConfigMissing || !sawGhostConfigMissing {
		t.Errorf("agent dedup failed: agentNotFound=%v claudeConfig=%v ghostConfig=%v", sawAgentNotFound, sawClaudeConfigMissing, sawGhostConfigMissing)
	}
	if !sawSandboxResolve || sawConfigSandboxRef {
		t.Errorf("sandbox dedup failed: sandboxResolve=%v configSandboxRef=%v", sawSandboxResolve, sawConfigSandboxRef)
	}
}

func TestEvaluateDoctor_LiveStateAndStagedOverrides(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	cfgDir := filepath.Join(home, ".config", "aide")
	_ = os.MkdirAll(repo, 0o755)
	_ = os.MkdirAll(cfgDir, 0o755)

	cfg := &config.Config{
		DefaultContext: "work",
		Agents:         map[string]config.AgentDef{"claude": {Binary: "claude"}},
		Contexts: map[string]config.Context{
			"work": {
				Agent:      "claude",
				Profile:    "work",
				ConfigDirs: map[string]string{"claude": filepath.Join(home, ".claude-work")},
			},
		},
	}

	rep := EvaluateDoctor(DoctorOptions{
		CWD:       repo,
		HomeDir:   home,
		ConfigDir: cfgDir,
		Config:    cfg,
		LookPath:  func(s string) (string, error) { return "/usr/bin/" + s, nil },
		LiveState: &session.State{
			UnrestrictedNetwork: true,
			AutoApprove:         boolPtr(true),
			WithCaps:            []string{"aws"},
		},
		Staged: &session.ChangeSet{
			UnrestrictedNetwork: boolPtr(true),
			AutoApprove:         boolPtr(true),
			WithCaps:            []string{"aws"},
		},
	})

	liveIDs := map[string]bool{}
	stagedIDs := map[string]bool{}
	for _, f := range rep.Findings {
		switch f.ScopeTag {
		case "live":
			liveIDs[f.ID] = true
		case "staged":
			stagedIDs[f.ID] = true
		}
	}
	for _, want := range []string{"sandbox.network-unrestricted", "session.auto-approve", "credential.warning"} {
		if !liveIDs[want] {
			t.Errorf("missing live finding %q; got liveIDs=%v findings=%+v", want, liveIDs, rep.Findings)
		}
		if !stagedIDs[want] {
			t.Errorf("missing staged finding %q; got stagedIDs=%v findings=%+v", want, stagedIDs, rep.Findings)
		}
	}
}

func TestEvaluateDoctor_StagedValidateWithConfigVars(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	customCfgDir := filepath.Join(home, "custom-aide-cfg")
	_ = os.MkdirAll(repo, 0o755)
	_ = os.MkdirAll(customCfgDir, 0o755)

	cfg := &config.Config{
		DefaultContext: "work",
		NeverAllow:     []string{"{{ .project_root }}/secrets"},
		Agents:         map[string]config.AgentDef{"claude": {Binary: "claude"}},
		Contexts: map[string]config.Context{
			"work": {Agent: "claude"},
		},
	}
	look := func(s string) (string, error) { return "/usr/bin/" + s, nil }

	cases := []struct {
		name   string
		staged *session.ChangeSet
		wantID string
	}{
		{
			name:   "relative .aide.yaml write blocked via ProjectRoot",
			staged: &session.ChangeSet{ExtraWritable: []string{".aide.yaml"}},
			wantID: "staged.invalid",
		},
		{
			name:   "custom ConfigDir write blocked",
			staged: &session.ChangeSet{ExtraWritable: []string{filepath.Join(customCfgDir, "config.yaml")}},
			wantID: "staged.invalid",
		},
		{
			name:   "never_allow with {{ .project_root }} template expanded",
			staged: &session.ChangeSet{ExtraReadable: []string{"secrets/token"}},
			wantID: "staged.invalid",
		},
		{
			name:   "invalid template in staged sandbox override triggers sandbox.policy-failed",
			staged: &session.ChangeSet{ExtraReadable: []string{"{{.bad"}},
			wantID: "sandbox.policy-failed",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rep := EvaluateDoctor(DoctorOptions{
				CWD:       repo,
				HomeDir:   home,
				ConfigDir: customCfgDir,
				Config:    cfg,
				LookPath:  look,
				Staged:    tc.staged,
			})
			var found bool
			for _, f := range rep.Findings {
				if f.ID == tc.wantID && f.ScopeTag == "staged" {
					found = true
				}
			}
			if !found {
				t.Errorf("expected %q with ScopeTag=\"staged\"; findings = %+v", tc.wantID, rep.Findings)
			}
		})
	}
}

func TestEvaluateDoctor_LiveAndStagedSandboxBaseAndExtraDenied(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	cfgDir := filepath.Join(home, ".config", "aide")
	_ = os.MkdirAll(repo, 0o755)
	_ = os.MkdirAll(cfgDir, 0o755)
	_ = os.MkdirAll(filepath.Join(home, "go"), 0o750)
	look := func(s string) (string, error) { return "/usr/bin/" + s, nil }

	// 1. LiveState unguard evaluated against sb.Config (not nil).
	cfgGuards := &config.Config{
		DefaultContext: "work",
		Agents:         map[string]config.AgentDef{"claude": {Binary: "claude"}},
		Contexts: map[string]config.Context{
			"work": {
				Agent: "claude",
				Sandbox: &config.SandboxRef{
					Inline: &config.SandboxPolicy{
						Guards: []string{"base", "aide-control"},
					},
				},
			},
		},
	}
	repLive := EvaluateDoctor(DoctorOptions{
		CWD:       repo,
		HomeDir:   home,
		ConfigDir: cfgDir,
		Config:    cfgGuards,
		LookPath:  look,
		LiveState: &session.State{
			Unguard: []string{"aide-control"},
		},
	})
	var sawLivePolErr bool
	for _, f := range repLive.Findings {
		if f.ID == "sandbox.policy-failed" && f.ScopeTag == "live" {
			sawLivePolErr = true
		}
	}
	if !sawLivePolErr {
		t.Errorf("expected live sandbox.policy-failed for unguarding aide-control on sb.Config; got %+v", repLive.Findings)
	}

	// 2. LiveState and Staged ExtraDenied conflicting with base capability ~/go.
	cfgGo := &config.Config{
		DefaultContext: "work",
		Agents:         map[string]config.AgentDef{"claude": {Binary: "claude"}},
		Contexts: map[string]config.Context{
			"work": {
				Agent:        "claude",
				Capabilities: []string{"go"},
			},
		},
	}
	repDenied := EvaluateDoctor(DoctorOptions{
		CWD:       repo,
		HomeDir:   home,
		ConfigDir: cfgDir,
		Config:    cfgGo,
		LookPath:  look,
		LiveState: &session.State{ExtraDenied: []string{"~/go"}},
		Staged:    &session.ChangeSet{ExtraDenied: []string{"~/go"}},
	})
	var liveDenied, stagedDenied bool
	for _, f := range repDenied.Findings {
		if f.ID == "capability.path-denied" && f.Subject == "go:~/go" {
			switch f.ScopeTag {
			case "live":
				liveDenied = true
			case "staged":
				stagedDenied = true
			}
		}
	}
	if !liveDenied || !stagedDenied {
		t.Errorf("expected capability.path-denied go:~/go on both live (%v) and staged (%v); findings = %+v",
			liveDenied, stagedDenied, repDenied.Findings)
	}
}

func TestEvaluateDoctor_MergedCompositionWarnings(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	cfgDir := filepath.Join(home, ".config", "aide")
	_ = os.MkdirAll(repo, 0o755)
	_ = os.MkdirAll(cfgDir, 0o755)
	look := func(s string) (string, error) { return "/usr/bin/" + s, nil }

	// Base profile has herdr; staged adds bivouac -> must report active herdr
	// interaction, NOT "herdr multiplexer control stays blocked".
	cfgHerdr := &config.Config{
		DefaultContext: "work",
		Agents:         map[string]config.AgentDef{"claude": {Binary: "claude"}},
		Contexts: map[string]config.Context{
			"work": {
				Agent:        "claude",
				Capabilities: []string{"herdr"},
			},
		},
	}
	repHerdr := EvaluateDoctor(DoctorOptions{
		CWD:       repo,
		HomeDir:   home,
		ConfigDir: cfgDir,
		Config:    cfgHerdr,
		LookPath:  look,
		Staged:    &session.ChangeSet{WithCaps: []string{"bivouac"}},
	})
	var sawActiveHerdr, sawBlockedHerdr, sawDupHerdr bool
	for _, f := range repHerdr.Findings {
		if f.ID == "capability.composition" && f.ScopeTag == "staged" {
			if strings.Contains(f.Message, "alongside active herdr multiplexer access") {
				sawActiveHerdr = true
			}
			if strings.Contains(f.Message, "stays blocked") {
				sawBlockedHerdr = true
			}
			if strings.Contains(f.Message, `capability "herdr"`) {
				sawDupHerdr = true
			}
		}
	}
	if !sawActiveHerdr || sawBlockedHerdr || sawDupHerdr {
		t.Errorf("bivouac+herdr staged warnings mismatch: active=%v blocked=%v dup=%v; findings=%+v",
			sawActiveHerdr, sawBlockedHerdr, sawDupHerdr, repHerdr.Findings)
	}

	// Base profile has local-services; live adds network -> must report
	// local-services + unrestricted network interaction.
	cfgLocal := &config.Config{
		DefaultContext: "work",
		Agents:         map[string]config.AgentDef{"claude": {Binary: "claude"}},
		Contexts: map[string]config.Context{
			"work": {
				Agent:        "claude",
				Capabilities: []string{"local-services"},
			},
		},
	}
	repLocal := EvaluateDoctor(DoctorOptions{
		CWD:       repo,
		HomeDir:   home,
		ConfigDir: cfgDir,
		Config:    cfgLocal,
		LookPath:  look,
		LiveState: &session.State{WithCaps: []string{"network"}},
	})
	var sawLocalNet bool
	for _, f := range repLocal.Findings {
		if f.ID == "capability.composition" && f.ScopeTag == "live" &&
			strings.Contains(f.Message, "alongside unrestricted network access") {
			sawLocalNet = true
		}
	}
	if !sawLocalNet {
		t.Errorf("expected local-services+network live composition warning; findings=%+v", repLocal.Findings)
	}
}

func TestEvaluateDoctor_InsideSandboxSkipsHostDeniedSecretAndProvisionChecks(t *testing.T) {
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
				Gateways: map[string]config.GatewayConfig{
					"corp": {
						URL:       "https://gw.example.com",
						Store:     "missing-store",
						Key:       "api_key",
						Harnesses: []string{"claude"},
					},
					"bad": {
						URL:       "http://insecure.example.com",
						Store:     "missing-store",
						Key:       "api_key",
						Harnesses: []string{"claude"},
					},
				},
			},
		},
	}

	rep := EvaluateDoctor(DoctorOptions{
		Version:   "test",
		CWD:       repo,
		HomeDir:   home,
		ConfigDir: cfgDir,
		StateDir:  stateDir,
		Config:    cfg,
		LookPath:  func(s string) (string, error) { return "/usr/bin/" + s, nil },
	})
	if !rep.InsideSandbox {
		t.Fatal("expected rep.InsideSandbox = true")
	}
	for _, f := range rep.Findings {
		switch f.ID {
		case "config.secret-missing", "credential.store-missing", "credential.key-missing",
			"secret.single-recipient", "secret.key-missing", "provision.never-synced", "provision.drifted":
			t.Errorf("unexpected host-denied finding %q inside AIDE_SANDBOX=on: %+v", f.ID, f)
		}
	}
}

func TestEvaluateDoctor_ProjectParseFailedRestrictsEditorFile(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	cfgDir := filepath.Join(home, ".config", "aide")
	for _, d := range []string{repo, cfgDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	look := func(s string) (string, error) { return "/usr/bin/" + s, nil }
	findByID := func(rep doctor.Report, id string) *doctor.Finding {
		for i := range rep.Findings {
			if rep.Findings[i].ID == id {
				return &rep.Findings[i]
			}
		}
		return nil
	}

	// Out-of-repo non-.aide.yaml path in ProjectConfigErr must not populate EditorFile
	// (no fallback to unvalidated fallbackProj).
	wantProj := filepath.Join(repo, config.ProjectConfigFileName)
	cfgOther := &config.Config{
		DefaultContext:    "work",
		Agents:            map[string]config.AgentDef{"claude": {Binary: "claude"}},
		Contexts:          map[string]config.Context{"work": {Agent: "claude"}},
		ProjectConfigPath: wantProj,
		ProjectConfigErr:  errors.New("loading project config /tmp/other.yaml: line 12: bad config"),
	}
	repOther := EvaluateDoctor(DoctorOptions{
		Version: "test", CWD: repo, HomeDir: home, ConfigDir: cfgDir, Config: cfgOther, LookPath: look,
	})
	foundOther := findByID(repOther, "project.parse-failed")
	if foundOther == nil {
		t.Fatalf("expected project.parse-failed finding, got %+v", repOther.Findings)
	}
	if foundOther.EditorFile != "" || foundOther.EditorLine != 0 {
		t.Errorf("out-of-repo non-.aide.yaml: EditorFile=%q EditorLine=%d, want empty/0", foundOther.EditorFile, foundOther.EditorLine)
	}

	// (a) Crafted .git gitdir: error string referencing an external .aide.yaml -> EditorFile == "".
	craftedErr := errors.New("loading project config /Users/victim/other-repo/.aide.yaml: (line 42): bad syntax")
	cfgCrafted := &config.Config{
		DefaultContext:    "work",
		Agents:            map[string]config.AgentDef{"claude": {Binary: "claude"}},
		Contexts:          map[string]config.Context{"work": {Agent: "claude"}},
		ProjectConfigPath: wantProj,
		ProjectConfigErr:  craftedErr,
	}
	repCraftedProj := EvaluateDoctor(DoctorOptions{
		Version: "test", CWD: repo, HomeDir: home, ConfigDir: cfgDir, Config: cfgCrafted, LookPath: look,
	})
	if f := findByID(repCraftedProj, "project.parse-failed"); f == nil || f.EditorFile != "" || f.EditorLine != 0 {
		t.Errorf("crafted gitdir project.parse-failed = %+v, want EditorFile=\"\" EditorLine=0", f)
	}
	repCraftedLoad := EvaluateDoctor(DoctorOptions{
		Version: "test", CWD: repo, HomeDir: home, ConfigDir: cfgDir, ConfigErr: craftedErr, LookPath: look,
	})
	if f := findByID(repCraftedLoad, "config.load-failed"); f == nil || f.EditorFile != "" || f.EditorLine != 0 {
		t.Errorf("crafted gitdir config.load-failed = %+v, want EditorFile=\"\" EditorLine=0", f)
	}

	// (b) Symlinked <repo>/.aide.yaml -> <outside-file> causing config.load-failed -> EditorFile == "".
	outsideFile := filepath.Join(home, "outside.yaml")
	if err := os.WriteFile(outsideFile, []byte("capabilities: [not\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("agents:\n  claude:\n    binary: claude\ndefault_profile: work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "work.yaml"), []byte("agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, wantProj); err != nil {
		t.Fatal(err)
	}
	repSymlink := EvaluateDoctor(DoctorOptions{
		Version: "test", CWD: repo, HomeDir: home, ConfigDir: cfgDir, LookPath: look,
	})
	if f := findByID(repSymlink, "config.load-failed"); f == nil || f.EditorFile != "" || f.EditorLine != 0 {
		t.Errorf("symlinked .aide.yaml config.load-failed = %+v, want EditorFile=\"\" EditorLine=0", f)
	}

	// (c) Real broken <repo>/.aide.yaml -> EditorFile populated cleanly.
	if err := os.Remove(wantProj); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wantProj, []byte("capabilities: [broken\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	realProj, err := filepath.EvalSymlinks(wantProj)
	if err != nil {
		t.Fatal(err)
	}
	repRealProj := EvaluateDoctor(DoctorOptions{
		Version: "test", CWD: repo, HomeDir: home, ConfigDir: cfgDir, LookPath: look,
	})
	if f := findByID(repRealProj, "config.load-failed"); f == nil || f.EditorFile != realProj || f.EditorLine == 0 {
		t.Errorf("real broken .aide.yaml config.load-failed = %+v, want EditorFile=%q EditorLine>0", f, realProj)
	}
}

func TestEvaluateDoctor_RexStaleFlags(t *testing.T) {
	newEnv := func(t *testing.T) (home, repo, cfgDir, xdg string, cfg *config.Config) {
		t.Helper()
		home = t.TempDir()
		repo = filepath.Join(home, "repo")
		xdg = filepath.Join(home, "xdg-cfg")
		cfgDir = filepath.Join(xdg, "aide")
		for _, d := range []string{repo, cfgDir} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		t.Setenv("XDG_CONFIG_HOME", xdg)
		cfg = &config.Config{
			DefaultContext: "work",
			Agents:         map[string]config.AgentDef{"claude": {Binary: "claude"}},
			Contexts:       map[string]config.Context{"work": {Agent: "claude"}},
		}
		return home, repo, cfgDir, xdg, cfg
	}
	findStale := func(rep doctor.Report) *doctor.Finding {
		for i := range rep.Findings {
			if rep.Findings[i].ID == "mux.rex.stale_flags" {
				return &rep.Findings[i]
			}
		}
		return nil
	}
	look := func(s string) (string, error) { return "/usr/bin/" + s, nil }

	t.Run("absent aide.lua produces no finding", func(t *testing.T) {
		home, repo, cfgDir, _, cfg := newEnv(t)
		rep := EvaluateDoctor(DoctorOptions{
			CWD: repo, HomeDir: home, ConfigDir: cfgDir, Config: cfg, LookPath: look,
		})
		if f := findStale(rep); f != nil {
			t.Fatalf("unexpected finding when aide.lua is absent: %+v", f)
		}
	})

	t.Run("clean aide.lua produces no finding", func(t *testing.T) {
		home, repo, cfgDir, xdg, cfg := newEnv(t)
		luaPath := filepath.Join(xdg, "rex", "aide.lua")
		if err := os.MkdirAll(filepath.Dir(luaPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(luaPath, []byte(mux.RexAideLua()), 0o600); err != nil {
			t.Fatal(err)
		}
		rep := EvaluateDoctor(DoctorOptions{
			CWD: repo, HomeDir: home, ConfigDir: cfgDir, Config: cfg, LookPath: look,
		})
		if f := findStale(rep); f != nil {
			t.Fatalf("unexpected finding for clean RexAideLua: %+v", f)
		}
	})

	for _, flag := range []string{"--context", "--auth", "--yolo", "--no-yolo"} {
		t.Run("stale "+flag+" triggers finding with install fix", func(t *testing.T) {
			home, repo, cfgDir, xdg, cfg := newEnv(t)
			luaPath := filepath.Join(xdg, "rex", "aide.lua")
			if err := os.MkdirAll(filepath.Dir(luaPath), 0o755); err != nil {
				t.Fatal(err)
			}
			body := "rex.set(\"resume.trust.aide\", { flags = { [" + `"` + flag + `"` + "] = \"keep\" } })\n"
			if err := os.WriteFile(luaPath, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			rep := EvaluateDoctor(DoctorOptions{
				CWD: repo, HomeDir: home, ConfigDir: cfgDir, Config: cfg, LookPath: look,
			})
			f := findStale(rep)
			if f == nil {
				t.Fatalf("expected mux.rex.stale_flags finding for %s, got %+v", flag, rep.Findings)
			}
			if f.Severity != doctor.SeverityWarning {
				t.Errorf("Severity = %q, want warning", f.Severity)
			}
			if f.WidensAccess {
				t.Errorf("WidensAccess = true, want false")
			}
			wantArgv := []string{"aide", "mux", "rex", "install"}
			if !slices.Equal(f.Fix.Argv, wantArgv) {
				t.Errorf("Fix.Argv = %v, want %v", f.Fix.Argv, wantArgv)
			}
			if !strings.Contains(f.Message, flag) {
				t.Errorf("Message %q missing %q", f.Message, flag)
			}
		})
	}

	t.Run("permission error under AIDE_SANDBOX=on is ignored", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root ignores file permissions")
		}
		home, repo, cfgDir, xdg, cfg := newEnv(t)
		luaPath := filepath.Join(xdg, "rex", "aide.lua")
		if err := os.MkdirAll(filepath.Dir(luaPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(luaPath, []byte(`["--yolo"] = "keep"`), 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(luaPath, 0o600) })
		t.Setenv("AIDE_SANDBOX", "on")

		rep := EvaluateDoctor(DoctorOptions{
			CWD: repo, HomeDir: home, ConfigDir: cfgDir, Config: cfg, LookPath: look,
		})
		if f := findStale(rep); f != nil {
			t.Fatalf("expected EACCES under AIDE_SANDBOX=on to be ignored, got %+v", f)
		}
	})

	t.Run("falls back to ~/.config/rex/aide.lua when XDG_CONFIG_HOME is unset", func(t *testing.T) {
		home, repo, cfgDir, _, cfg := newEnv(t)
		t.Setenv("XDG_CONFIG_HOME", "")
		luaPath := filepath.Join(home, ".config", "rex", "aide.lua")
		if err := os.MkdirAll(filepath.Dir(luaPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(luaPath, []byte(`["--context"] = "keep"`), 0o600); err != nil {
			t.Fatal(err)
		}

		rep := EvaluateDoctor(DoctorOptions{
			CWD: repo, HomeDir: home, ConfigDir: cfgDir, Config: cfg, LookPath: look,
		})
		f := findStale(rep)
		if f == nil {
			t.Fatalf("expected mux.rex.stale_flags via ~/.config fallback, got %+v", rep.Findings)
		}
		if f.Subject != "~/.config/rex/aide.lua" {
			t.Errorf("Subject = %q, want %q", f.Subject, "~/.config/rex/aide.lua")
		}
	})

	t.Run("symlinked aide.lua is ignored", func(t *testing.T) {
		home, repo, cfgDir, xdg, cfg := newEnv(t)
		target := filepath.Join(home, "secret-target.lua")
		if err := os.WriteFile(target, []byte(`["--yolo"] = "keep"`), 0o600); err != nil {
			t.Fatal(err)
		}
		luaPath := filepath.Join(xdg, "rex", "aide.lua")
		if err := os.MkdirAll(filepath.Dir(luaPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, luaPath); err != nil {
			t.Fatal(err)
		}

		rep := EvaluateDoctor(DoctorOptions{
			CWD: repo, HomeDir: home, ConfigDir: cfgDir, Config: cfg, LookPath: look,
		})
		if f := findStale(rep); f != nil {
			t.Fatalf("expected symlinked aide.lua to be ignored, got %+v", f)
		}
	})

	t.Run("oversized aide.lua is ignored", func(t *testing.T) {
		home, repo, cfgDir, xdg, cfg := newEnv(t)
		luaPath := filepath.Join(xdg, "rex", "aide.lua")
		if err := os.MkdirAll(filepath.Dir(luaPath), 0o755); err != nil {
			t.Fatal(err)
		}
		oversized := strings.Repeat(" ", maxRexLuaBytes+1) + `["--yolo"] = "keep"`
		if err := os.WriteFile(luaPath, []byte(oversized), 0o600); err != nil {
			t.Fatal(err)
		}

		rep := EvaluateDoctor(DoctorOptions{
			CWD: repo, HomeDir: home, ConfigDir: cfgDir, Config: cfg, LookPath: look,
		})
		if f := findStale(rep); f != nil {
			t.Fatalf("expected oversized aide.lua to be ignored, got %+v", f)
		}
	})

	t.Run("disabled rex integration recommends remove fix", func(t *testing.T) {
		home, repo, cfgDir, xdg, cfg := newEnv(t)
		disabled := false
		cfg.Mux = map[string]config.MuxIntegrationConfig{"rex": {Enabled: &disabled}}
		luaPath := filepath.Join(xdg, "rex", "aide.lua")
		if err := os.MkdirAll(filepath.Dir(luaPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(luaPath, []byte(`["--yolo"] = "keep"`), 0o600); err != nil {
			t.Fatal(err)
		}

		rep := EvaluateDoctor(DoctorOptions{
			CWD: repo, HomeDir: home, ConfigDir: cfgDir, Config: cfg, LookPath: look,
		})
		f := findStale(rep)
		if f == nil {
			t.Fatalf("expected mux.rex.stale_flags finding, got %+v", rep.Findings)
		}
		wantArgv := []string{"aide", "mux", "rex", "remove"}
		if !slices.Equal(f.Fix.Argv, wantArgv) {
			t.Errorf("Fix.Argv = %v, want %v", f.Fix.Argv, wantArgv)
		}
	})
}

func TestResolveProvisionStatePath_RelativeXDGFailsClosed(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_STATE_HOME", "rel/state")

	if got := resolveProvisionStatePath("", ""); got != "" {
		t.Fatalf("resolveProvisionStatePath(\"\", \"\") with relative XDG_STATE_HOME = %q, want \"\"", got)
	}
	d, msg, err := resolveProvisionDrift(&config.Config{}, t.TempDir(), "", "", "work", "claude", nil, "")
	if err != nil || d != provision.DriftNone || msg != "" {
		t.Fatalf("resolveProvisionDrift = (%v, %q, %v), want (DriftNone, \"\", nil)", d, msg, err)
	}

	absState := t.TempDir()
	t.Setenv("XDG_STATE_HOME", absState)
	want := filepath.Join(absState, "aide", "managed.json")
	if got := resolveProvisionStatePath("", ""); got != want {
		t.Fatalf("resolveProvisionStatePath(\"\", \"\") with abs XDG_STATE_HOME = %q, want %q", got, want)
	}
}
