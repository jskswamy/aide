package launcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"filippo.io/age/plugin"
	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/session"
)

type captureSandbox struct {
	policy     sandbox.Policy
	runtimeDir string
}

func (c *captureSandbox) Name() string                             { return "capture" }
func (c *captureSandbox) Available() bool                          { return true }
func (c *captureSandbox) GenerateProfile(sandbox.Policy) (string, error) { return "", nil }
func (c *captureSandbox) Apply(_ *exec.Cmd, p sandbox.Policy, runtimeDir string) (sandbox.ApplyResult, error) {
	c.policy = p
	c.runtimeDir = runtimeDir
	return sandbox.ApplyResult{}, nil
}

func TestReadOnlySpawner_AllSixHarnessesAndPolicyContracts(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "rosp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })

	proj := filepath.Join(home, "repo")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeAide := filepath.Join(home, "aide")
	if err := os.WriteFile(fakeAide, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	// Verify each of the 6 harnesses materializes its scratch config and ReadOnlyQuery policy.
	for _, h := range []string{"claude", "codex", "omp", "opencode", "pi", "agy"} {
		t.Run(h, func(t *testing.T) {
			scratch, serr := NewHeadlessScratchDir(home)
			if serr != nil {
				t.Fatalf("NewHeadlessScratchDir: %v", serr)
			}
			t.Cleanup(func() { _ = os.RemoveAll(scratch) })

			capSB := &captureSandbox{}
			cleanTrue := true
			sp := NewReadOnlySpawner(ReadOnlySpawnerOptions{
				Config: &config.Config{
					NeverAllow: []string{filepath.Join(home, "secrets")},
				},
				ProfileName:   config.DefaultProfileName,
				Context:       config.Context{Name: config.DefaultProfileName},
				HomeDir:       home,
				ProjectRoot:   proj,
				SandboxConfig: &config.SandboxPolicy{CleanEnv: &cleanTrue},
				Sandbox:       capSB,
				LookPath:      func(string) (string, error) { return fakeAide, nil },
			})
			spec, err := sp.Prepare(context.Background(), agentquery.SpawnRequest{
				Role:        agentquery.RolePermissionAdvisor,
				Harness:     h,
				ProfileName: config.DefaultProfileName,
				ProjectRoot: proj,
				ScratchDir:  scratch,
				SocketPath:  filepath.Join(scratch, "s"),
				BridgeToken: "tok-test",
				AideBinary:  fakeAide,
				Prompt:      "what permissions?",
			})
			if err != nil {
				t.Fatalf("Prepare(%s) error: %v", h, err)
			}
			for _, p := range spec.CleanupPaths {
				t.Cleanup(func() { _ = os.RemoveAll(p) })
			}
			if !capSB.policy.ReadOnlyWorkspace || capSB.policy.ScratchDir != scratch {
				t.Errorf("%s: expected ReadOnlyWorkspace=true and ScratchDir=%q, got %+v", h, scratch, capSB.policy)
			}
			if strings.HasPrefix(capSB.runtimeDir, scratch) {
				t.Errorf("%s: .sb runtimeDir %q must not live inside scratch %q", h, capSB.runtimeDir, scratch)
			}
			if !slices.Contains(capSB.policy.ExplicitEnv, "AIDE_HEADLESS_QUERY") {
				t.Errorf("%s: ExplicitEnv missing AIDE_HEADLESS_QUERY: %v", h, capSB.policy.ExplicitEnv)
			}
			if !slices.Contains(capSB.policy.ExtraReadable, fakeAide) {
				t.Errorf("%s: ExtraReadable missing file-only aide binary %q: %v", h, fakeAide, capSB.policy.ExtraReadable)
			}
			if h == "pi" {
				raw, rerr := os.ReadFile(filepath.Join(scratch, "pi-agent", "mcp.json"))
				if rerr != nil || !strings.Contains(string(raw), `"exposure": "direct"`) {
					t.Errorf("pi mcp.json missing exposure:direct: err=%v raw=%s", rerr, raw)
				}
			}
			if h == "opencode" {
				if capSB.policy.AgentModule == nil || capSB.policy.AgentModule.Name() != "OpenCode Probed-Only" {
					t.Errorf("opencode must use OpenCodeProbedOnlyModule, got %v", capSB.policy.AgentModule)
				}
				if spec.Cmd.Dir != scratch {
					t.Errorf("opencode cmd.Dir = %q, want scratch %q", spec.Cmd.Dir, scratch)
				}
			}
			if h == "agy" && !spec.UseACP {
				t.Error("agy must set UseACP=true")
			}
		})
	}
}

func TestReadOnlySpawner_AirGapConsentAndLoopbackDarwin(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "roair-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	scratch, err := NewHeadlessScratchDir(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(scratch) })

	// Remote gateway under network.mode: none requires consent.
	spRemote := NewReadOnlySpawner(ReadOnlySpawnerOptions{
		ProfileName:   config.DefaultProfileName,
		Context:       config.Context{Name: config.DefaultProfileName},
		HomeDir:       home,
		SandboxConfig: &config.SandboxPolicy{Network: &config.NetworkPolicy{Mode: "none"}},
		GatewayHost:   "api.anthropic.com",
		GatewayPort:   443,
		LookPath:      func(string) (string, error) { return "/bin/sh", nil },
	})
	spec, err := spRemote.Prepare(context.Background(), agentquery.SpawnRequest{
		Role:       agentquery.RolePermissionAdvisor,
		Harness:    "claude",
		ScratchDir: scratch,
		SocketPath: filepath.Join(scratch, "s"),
		Prompt:     "hi",
	})
	if err != nil || !spec.NeedsAirGapConsent || spec.AirGapTarget != "api.anthropic.com:443" {
		t.Fatalf("remote air-gap = (%+v, %v), want NeedsAirGapConsent", spec, err)
	}

	// macOS loopback gateway under network.mode: none uses kernel localhost:<port> without prompting.
	if runtime.GOOS == "darwin" {
		capSB := &captureSandbox{}
		spLoop := NewReadOnlySpawner(ReadOnlySpawnerOptions{
			ProfileName:   config.DefaultProfileName,
			Context:       config.Context{Name: config.DefaultProfileName},
			HomeDir:       home,
			SandboxConfig: &config.SandboxPolicy{Network: &config.NetworkPolicy{Mode: "none"}},
			Sandbox:       capSB,
			GatewayHost:   "127.0.0.1",
			GatewayPort:   18080,
			LookPath:      func(string) (string, error) { return "/bin/sh", nil },
		})
		spec, err := spLoop.Prepare(context.Background(), agentquery.SpawnRequest{
			Role:       agentquery.RolePermissionAdvisor,
			Harness:    "claude",
			ScratchDir: scratch,
			SocketPath: filepath.Join(scratch, "s"),
			Prompt:     "hi",
		})
		if err != nil || spec.NeedsAirGapConsent {
			t.Fatalf("darwin loopback air-gap = (%+v, %v), want no prompt", spec, err)
		}
		for _, p := range spec.CleanupPaths {
			_ = os.RemoveAll(p)
		}
		if capSB.policy.Network != sandbox.NetworkNone || !slices.Contains(capSB.policy.ExtraAllow, `network-outbound (remote tcp "localhost:18080")`) {
			t.Errorf("expected NetworkNone + localhost:18080 ExtraAllow, got %+v", capSB.policy)
		}
	}
}

func TestCleanStaleIn_ReapsDeadHeadlessDirs(t *testing.T) {
	base := t.TempDir()
	deadHQ := filepath.Join(base, "hq-999999-deadbeef")
	deadSB := filepath.Join(base, "hq-sb-999999-deadbeef")
	liveHQ := filepath.Join(base, "hq-"+strconv.Itoa(os.Getpid())+"-cafebabe")
	for _, d := range []string{deadHQ, deadSB, liveHQ} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := CleanStaleIn(base); err != nil {
		t.Fatalf("CleanStaleIn: %v", err)
	}
	for _, gone := range []string{deadHQ, deadSB} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("expected dead dir %q removed", gone)
		}
	}
	if _, err := os.Stat(liveHQ); err != nil {
		t.Errorf("expected live dir %q preserved: %v", liveHQ, err)
	}
}

func TestReadOnlySpawner_ProfileFaithfulEnvGatewayAndClaudeIsolation(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	scratch := t.TempDir()

	// Create both default ~/.claude.json AND profile-local ~/.claude-work/.claude.json.
	defaultClaudeJSON := filepath.Join(home, ".claude.json")
	if err := os.WriteFile(defaultClaudeJSON, []byte(`{"default":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	workClaudeDir := filepath.Join(home, ".claude-work")
	if err := os.MkdirAll(workClaudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	workClaudeJSON := filepath.Join(workClaudeDir, ".claude.json")
	if err := os.WriteFile(workClaudeJSON, []byte(`{"work":true}`), 0o600); err != nil {
		t.Fatal(err)
	}

	cleanEnvTrue := true
	capSB := &captureSandbox{}
	workCtx := config.Context{
		Profile: "work",
		Env: map[string]string{
			"CUSTOM_DIR":      "~/my-work-dir",
			"LD_PRELOAD":      "/evil.so",
			"AIDE_INJECTED":   "nope",
			"NEVER_ALLOW_KEY": "blocked",
			"RAW_SECRET_TMPL": "{{ .secrets.api_key }}",
		},
		Gateways: map[string]config.GatewayConfig{
			"local-gw": {URL: "http://127.0.0.1:4000", NoAuth: true, API: "anthropic-messages"},
		},
		GatewayChoice: map[string]string{"claude": "local-gw"},
	}
	cfg := &config.Config{
		NeverAllowEnv: []string{"NEVER_ALLOW_*"},
		Contexts: map[string]config.Context{
			"claude-work": workCtx,
			"default":     {Agent: "claude"},
		},
	}

	spawner := NewReadOnlySpawner(ReadOnlySpawnerOptions{
		Config:        cfg,
		ProfileName:   "claude-work",
		Context:       workCtx,
		HomeDir:       home,
		ProjectRoot:   proj,
		SandboxConfig: &config.SandboxPolicy{CleanEnv: &cleanEnvTrue},
		Sandbox:       capSB,
		LookPath:      func(bin string) (string, error) { return "/usr/bin/" + bin, nil },
		BaseEnv:       []string{"PATH=/usr/bin"},
	})

	spec, err := spawner.Prepare(context.Background(), agentquery.SpawnRequest{
		Role:        agentquery.RolePermissionAdvisor,
		Harness:     "claude",
		ProfileName: "claude-work",
		ScratchDir:  scratch,
		SocketPath:  filepath.Join(scratch, "s"),
		BridgeToken: "tok",
		Prompt:      "hi",
	})
	if err != nil {
		t.Fatalf("Prepare(claude-work): %v", err)
	}
	for _, p := range spec.CleanupPaths {
		_ = os.RemoveAll(p)
	}

	// 1. Verify default ~/.claude.json is NOT mounted, while work's .claude.json IS mounted.
	if slices.Contains(capSB.policy.ExtraReadable, defaultClaudeJSON) {
		t.Errorf("isolated claude-work must NOT mount default ~/.claude.json")
	}
	if !slices.Contains(capSB.policy.ExtraReadable, workClaudeJSON) {
		t.Errorf("isolated claude-work must mount its own .claude.json (%s); got %v", workClaudeJSON, capSB.policy.ExtraReadable)
	}

	// 2. Verify Context.Env + keyless gateway env survive CleanEnv:true while dangerous/blocked vars are stripped.
	envSet := map[string]string{}
	for _, kv := range spec.Cmd.Env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			envSet[k] = v
		}
	}
	if envSet["CUSTOM_DIR"] != filepath.Join(home, "my-work-dir") {
		t.Errorf("CUSTOM_DIR = %q, want expanded path", envSet["CUSTOM_DIR"])
	}
	if envSet["ANTHROPIC_BASE_URL"] != "http://127.0.0.1:4000" {
		t.Errorf("ANTHROPIC_BASE_URL = %q, want http://127.0.0.1:4000", envSet["ANTHROPIC_BASE_URL"])
	}
	for _, forbidden := range []string{"LD_PRELOAD", "AIDE_INJECTED", "NEVER_ALLOW_KEY", "RAW_SECRET_TMPL"} {
		if _, exists := envSet[forbidden]; exists {
			t.Errorf("forbidden env %s leaked into helper env", forbidden)
		}
	}

	// 3. Locked secret-store gateway without pre-resolved env fails cleanly (no TUI block).
	lockedCtx := config.Context{
		Profile:       "work",
		Gateways:      map[string]config.GatewayConfig{"corp": {URL: "https://gw.corp.example", Store: "work-secrets"}},
		GatewayChoice: map[string]string{"claude": "corp"},
	}
	lockedSpawner := NewReadOnlySpawner(ReadOnlySpawnerOptions{
		Config:      cfg,
		ProfileName: "claude-work",
		Context:     lockedCtx,
		HomeDir:     home,
		ProjectRoot: proj,
		Sandbox:     capSB,
		LookPath:    func(bin string) (string, error) { return "/usr/bin/" + bin, nil },
	})
	if _, err := lockedSpawner.Prepare(context.Background(), agentquery.SpawnRequest{
		Role:        agentquery.RolePermissionAdvisor,
		Harness:     "claude",
		ProfileName: "claude-work",
		ScratchDir:  scratch,
		SocketPath:  filepath.Join(scratch, "s"),
		Prompt:      "hi",
	}); err == nil || !strings.Contains(err.Error(), "work-secrets") {
		t.Errorf("expected actionable locked-store error, got %v", err)
	}

	// 4. ResolveProfileHarness handles empty ctx.Agent cleanly (never returns ".") and honors overrides.
	if got := ResolveProfileHarness(cfg, "claude-work", ""); got == "." {
		t.Errorf("ResolveProfileHarness(empty ctx.Agent) = %q, must not return '.'", got)
	}
	if got := ResolveProfileHarness(cfg, "claude-work", "codex"); got != "codex" {
		t.Errorf("ResolveProfileHarness(override=codex) = %q, want codex", got)
	}
}

func TestDashboardQueryDeps_HonorsExplicitSessionHarness(t *testing.T) {
	home := t.TempDir()
	cfgDir := t.TempDir()
	proj := t.TempDir()
	cfg := &config.Config{
		DefaultContext: "default",
		Contexts: map[string]config.Context{
			"default": {Agent: "agy"},
		},
	}
	agentQueryFn, postureFn := DashboardQueryDeps(cfgDir, home, func(bin string) (string, error) {
		return "/usr/bin/" + bin, nil
	}, nil)

	// Standalone aide config uses the profile default harness (agy).
	defaultPosture := postureFn(cfg, "default", proj, home)
	if defaultPosture.Harness != "agy" {
		t.Fatalf("postureFn default harness = %q, want agy", defaultPosture.Harness)
	}

	// Mid-session Ctrl+] override (--agent claude / --agent pi) must bind to that active session harness.
	for _, want := range []string{"claude", "pi"} {
		overridePosture := defaultPosture
		overridePosture.Harness = want
		sess, err := agentQueryFn(cfg, "default", proj, home, overridePosture)
		if err != nil {
			t.Fatalf("agentQueryFn(%s) error: %v", want, err)
		}
		defer sess.Close()
		if got := sess.Harness(); got != want {
			t.Errorf("agentQueryFn(%s) session harness = %q, want %q", want, got, want)
		}
	}
}

func TestModalRunner_PersistStagedCapabilitiesWithRollback(t *testing.T) {
	cfgDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "default.yaml"), []byte("agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	r := &launcherModalRunner{launcher: &Launcher{ConfigDir: cfgDir}, homeDir: t.TempDir()}
	staged := map[string]session.NewCapabilitySpec{
		"deployctl": {
			Name:        "deployctl",
			Description: "Internal deploy CLI",
			Writable:    []string{"~/.deployctl"},
			EnvAllow:    []string{"DEPLOY_ENV"},
		},
	}

	rollback, err := r.persistStagedCapabilitiesWithRollback(staged)
	if err != nil {
		t.Fatalf("persistStagedCapabilitiesWithRollback: %v", err)
	}
	loaded, err := config.Load(cfgDir, "")
	if err != nil {
		t.Fatalf("config.Load after persist: %v", err)
	}
	if _, ok := loaded.Capabilities["deployctl"]; !ok {
		t.Fatalf("expected deployctl persisted in config, got %+v", loaded.Capabilities)
	}

	// Rollback removes staged capability cleanly.
	rollback()
	afterRB, err := config.Load(cfgDir, "")
	if err != nil {
		t.Fatalf("config.Load after rollback: %v", err)
	}
	if _, ok := afterRB.Capabilities["deployctl"]; ok {
		t.Errorf("expected deployctl removed after rollback, got %+v", afterRB.Capabilities)
	}
}

func TestReadOnlySpawner_EncryptedGatewayStoreResolution(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	cfgDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfgDir, "secrets"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "secrets", "work.enc.yaml"), []byte("dummy: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	origLoader := loadSecretStore
	t.Cleanup(func() { loadSecretStore = origLoader })

	decryptCalls := 0
	loadSecretStore = func(_ string) (map[string]string, error) {
		decryptCalls++
		return map[string]string{"api_token": "tok-decrypted-123"}, nil
	}

	gwCtx := config.Context{
		Profile: "work",
		Gateways: map[string]config.GatewayConfig{
			"aifactory": {
				URL:       "https://gw.work.example",
				Store:     "work",
				Key:       "api_token",
				API:       string(config.GatewayAPIAnthropicMessages),
				Harnesses: []string{"claude", "pi"},
			},
		},
		GatewayChoice: map[string]string{
			"claude": "aifactory",
			"pi":     "aifactory",
		},
	}
	cfg := &config.Config{Contexts: map[string]config.Context{"work": gwCtx}}
	cleanEnvTrue := true

	// 1. Standalone (no pre-resolved env): decrypts store non-interactively for claude.
	capSB := &captureSandbox{}
	spClaude := NewReadOnlySpawner(ReadOnlySpawnerOptions{
		Config:        cfg,
		ConfigDir:     cfgDir,
		ProfileName:   "work",
		Context:       gwCtx,
		HomeDir:       home,
		ProjectRoot:   proj,
		SandboxConfig: &config.SandboxPolicy{CleanEnv: &cleanEnvTrue},
		Sandbox:       capSB,
		LookPath:      func(bin string) (string, error) { return "/usr/bin/" + bin, nil },
		BaseEnv:       []string{"PATH=/usr/bin"},
	})
	scratch := t.TempDir()
	spec, err := spClaude.Prepare(context.Background(), agentquery.SpawnRequest{
		Role:        agentquery.RolePermissionAdvisor,
		Harness:     "claude",
		ProfileName: "work",
		ScratchDir:  scratch,
		SocketPath:  filepath.Join(scratch, "s"),
		BridgeToken: "bt",
		Prompt:      "hi",
	})
	if err != nil {
		t.Fatalf("Prepare(claude, encrypted store): %v", err)
	}
	for _, p := range spec.CleanupPaths {
		_ = os.RemoveAll(p)
	}
	envSet := map[string]string{}
	for _, kv := range spec.Cmd.Env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			envSet[k] = v
		}
	}
	if envSet["ANTHROPIC_BASE_URL"] != "https://gw.work.example" {
		t.Errorf("ANTHROPIC_BASE_URL = %q, want https://gw.work.example", envSet["ANTHROPIC_BASE_URL"])
	}
	if envSet["ANTHROPIC_AUTH_TOKEN"] != "tok-decrypted-123" {
		t.Errorf("ANTHROPIC_AUTH_TOKEN = %q, want tok-decrypted-123", envSet["ANTHROPIC_AUTH_TOKEN"])
	}
	if !slices.Contains(spec.ExactSecrets, "tok-decrypted-123") {
		t.Errorf("claude spec.ExactSecrets = %v, want tok-decrypted-123 included for ScrubText masking", spec.ExactSecrets)
	}
	if decryptCalls != 1 {
		t.Errorf("decryptCalls = %d, want 1", decryptCalls)
	}

	// 2. Non-claude harness (pi): AIDE_GW_AIFACTORY_KEY survives injectProfileEnv.
	spPi := NewReadOnlySpawner(ReadOnlySpawnerOptions{
		Config:        cfg,
		ConfigDir:     cfgDir,
		ProfileName:   "work",
		Context:       gwCtx,
		HomeDir:       home,
		ProjectRoot:   proj,
		SandboxConfig: &config.SandboxPolicy{CleanEnv: &cleanEnvTrue},
		Sandbox:       &captureSandbox{},
		LookPath:      func(bin string) (string, error) { return "/usr/bin/" + bin, nil },
		BaseEnv:       []string{"PATH=/usr/bin"},
	})
	scratchPi := t.TempDir()
	specPi, err := spPi.Prepare(context.Background(), agentquery.SpawnRequest{
		Role:        agentquery.RolePermissionAdvisor,
		Harness:     "pi",
		ProfileName: "work",
		ScratchDir:  scratchPi,
		SocketPath:  filepath.Join(scratchPi, "s"),
		BridgeToken: "bt",
		Prompt:      "hi",
	})
	if err != nil {
		t.Fatalf("Prepare(pi, encrypted store): %v", err)
	}
	for _, p := range specPi.CleanupPaths {
		_ = os.RemoveAll(p)
	}
	piEnv := map[string]string{}
	for _, kv := range specPi.Cmd.Env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			piEnv[k] = v
		}
	}
	if piEnv["AIDE_GW_AIFACTORY_KEY"] != "tok-decrypted-123" {
		t.Errorf("AIDE_GW_AIFACTORY_KEY = %q, want tok-decrypted-123", piEnv["AIDE_GW_AIFACTORY_KEY"])
	}
	if !slices.Contains(specPi.ExactSecrets, "tok-decrypted-123") {
		t.Errorf("pi specPi.ExactSecrets = %v, want tok-decrypted-123 included for ScrubText masking", specPi.ExactSecrets)
	}

	// 3. Active session pre-resolved env skips store decryption.
	decryptBefore := decryptCalls
	spLive := NewReadOnlySpawner(ReadOnlySpawnerOptions{
		Config:             cfg,
		ConfigDir:          cfgDir,
		ProfileName:        "work",
		Context:            gwCtx,
		HomeDir:            home,
		ProjectRoot:        proj,
		SandboxConfig:      &config.SandboxPolicy{CleanEnv: &cleanEnvTrue},
		Sandbox:            &captureSandbox{},
		LookPath:           func(bin string) (string, error) { return "/usr/bin/" + bin, nil },
		BaseEnv:            []string{"PATH=/usr/bin"},
		ResolvedProfileEnv: map[string]string{"ANTHROPIC_AUTH_TOKEN": "tok-live-session"},
	})
	scratchLive := t.TempDir()
	specLive, err := spLive.Prepare(context.Background(), agentquery.SpawnRequest{
		Role:        agentquery.RolePermissionAdvisor,
		Harness:     "claude",
		ProfileName: "work",
		ScratchDir:  scratchLive,
		SocketPath:  filepath.Join(scratchLive, "s"),
		BridgeToken: "bt",
		Prompt:      "hi",
	})
	if err != nil {
		t.Fatalf("Prepare(claude, live env): %v", err)
	}
	for _, p := range specLive.CleanupPaths {
		_ = os.RemoveAll(p)
	}
	if decryptCalls != decryptBefore {
		t.Errorf("live session pre-resolved env should not re-decrypt store; decryptCalls went %d -> %d", decryptBefore, decryptCalls)
	}
	liveEnv := map[string]string{}
	for _, kv := range specLive.Cmd.Env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			liveEnv[k] = v
		}
	}
	if liveEnv["ANTHROPIC_AUTH_TOKEN"] != "tok-live-session" {
		t.Errorf("ANTHROPIC_AUTH_TOKEN = %q, want tok-live-session", liveEnv["ANTHROPIC_AUTH_TOKEN"])
	}
	if !slices.Contains(specLive.ExactSecrets, "tok-live-session") {
		t.Errorf("live specLive.ExactSecrets = %v, want tok-live-session included for ScrubText masking", specLive.ExactSecrets)
	}
}

func TestReadOnlySpawner_ResolvedProfileEnvOnlyResolvesDeclaredSecretTemplates(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	scratch := t.TempDir()
	cleanEnvTrue := true

	ctx := config.Context{
		Profile: "work",
		Env: map[string]string{
			"LITERAL_KEY":    "fresh-from-config",
			"SECRET_KEY":     "{{ .secrets.my_token }}",
			"HYPHENATED_KEY": `{{ index .secrets "my-token" }}`,
		},
	}
	cfg := &config.Config{Contexts: map[string]config.Context{"work": ctx}}

	// Simulate full initialSpec.Env from an earlier session state that had a gateway URL,
	// an older LITERAL_KEY value, an ambient variable removed from config, and the unlocked secret.
	sp := NewReadOnlySpawner(ReadOnlySpawnerOptions{
		Config:        cfg,
		ProfileName:   "work",
		Context:       ctx,
		HomeDir:       home,
		ProjectRoot:   proj,
		SandboxConfig: &config.SandboxPolicy{CleanEnv: &cleanEnvTrue},
		Sandbox:       &captureSandbox{},
		LookPath:      func(bin string) (string, error) { return "/usr/bin/" + bin, nil },
		BaseEnv:       []string{"PATH=/usr/bin"},
		ResolvedProfileEnv: map[string]string{
			"LITERAL_KEY":        "stale-from-launch",
			"SECRET_KEY":         "unlocked-secret-val",
			"HYPHENATED_KEY":     "unlocked-hyphen-val",
			"ANTHROPIC_BASE_URL": "https://stale-gateway.work.example",
			"REMOVED_WORK_VAR":   "should-not-inject",
		},
	})
	spec, err := sp.Prepare(context.Background(), agentquery.SpawnRequest{
		Role:        agentquery.RolePermissionAdvisor,
		Harness:     "claude",
		ProfileName: "work",
		ScratchDir:  scratch,
		SocketPath:  filepath.Join(scratch, "s"),
		BridgeToken: "bt",
		Prompt:      "hi",
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	for _, p := range spec.CleanupPaths {
		_ = os.RemoveAll(p)
	}

	envSet := map[string]string{}
	for _, kv := range spec.Cmd.Env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			envSet[k] = v
		}
	}
	if envSet["LITERAL_KEY"] != "fresh-from-config" {
		t.Errorf("LITERAL_KEY = %q, want fresh-from-config (must not be overwritten by cached launch env)", envSet["LITERAL_KEY"])
	}
	if envSet["SECRET_KEY"] != "unlocked-secret-val" {
		t.Errorf("SECRET_KEY = %q, want unlocked-secret-val", envSet["SECRET_KEY"])
	}
	if envSet["HYPHENATED_KEY"] != "unlocked-hyphen-val" {
		t.Errorf("HYPHENATED_KEY = %q, want unlocked-hyphen-val", envSet["HYPHENATED_KEY"])
	}
	if !slices.Contains(spec.ExactSecrets, "unlocked-secret-val") || !slices.Contains(spec.ExactSecrets, "unlocked-hyphen-val") {
		t.Errorf("spec.ExactSecrets = %v, want unlocked-secret-val and unlocked-hyphen-val masked", spec.ExactSecrets)
	}
	for _, leaked := range []string{"ANTHROPIC_BASE_URL", "REMOVED_WORK_VAR"} {
		if v, ok := envSet[leaked]; ok {
			t.Errorf("stale launch env %s=%q leaked into helper env", leaked, v)
		}
	}
}

func TestModalRunnerQueryDeps_CrossProfileGatewayAndSecretSwitchDropsCachedCredentials(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "rodb-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	proj := t.TempDir()
	cfgDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfgDir, "secrets"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"work.enc.yaml", "personal.enc.yaml", "staging.enc.yaml"} {
		if err := os.WriteFile(filepath.Join(cfgDir, "secrets", name), []byte("dummy: true\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	origLoader := loadSecretStore
	t.Cleanup(func() { loadSecretStore = origLoader })

	var loadedStores []string
	loadSecretStore = func(path string) (map[string]string, error) {
		base := filepath.Base(path)
		loadedStores = append(loadedStores, base)
		return nil, os.ErrPermission
	}

	workCtx := config.Context{
		Profile: "work",
		Agent:   "claude",
		Secret:  "work",
		Env:     map[string]string{"WORK_API_KEY": "{{ .secrets.work_key }}"},
		Gateways: map[string]config.GatewayConfig{
			"corp": {
				URL:       "https://gw.work.example",
				Store:     "work",
				Key:       "api_token",
				API:       string(config.GatewayAPIAnthropicMessages),
				Harnesses: []string{"claude"},
			},
		},
		GatewayChoice: map[string]string{"claude": "corp"},
	}
	personalCtx := config.Context{
		Profile: "personal",
		Agent:   "claude",
		Gateways: map[string]config.GatewayConfig{
			"home-gw": {
				URL:       "https://gw.personal.example",
				Store:     "personal",
				Key:       "api_token",
				API:       string(config.GatewayAPIAnthropicMessages),
				Harnesses: []string{"claude"},
			},
		},
		GatewayChoice: map[string]string{"claude": "home-gw"},
	}
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work":     workCtx,
			"personal": personalCtx,
		},
	}

	l := &Launcher{
		ConfigDir: cfgDir,
		LookPath:  func(bin string) (string, error) { return "/usr/bin/" + bin, nil },
	}
	mr, ok := l.newModalRunnerWithBoundCache(
		proj, home, proj,
		"work", workCtx, "claude",
		[]string{"tok-work-cached", "wk-secret"},
		[]string{
			"AIDE_PROFILE=work",
			"AIDE_CONTEXT=work",
			"WORK_API_KEY=wk-secret",
			"ANTHROPIC_BASE_URL=https://gw.work.example",
			"ANTHROPIC_AUTH_TOKEN=tok-work-cached",
		},
		true,
	).(*launcherModalRunner)
	if !ok {
		t.Fatal("expected *launcherModalRunner")
	}
	agentQueryFn, postureFn := mr.dashboardQueryDeps(home)

	// 1. Switching to "personal" must NOT reuse "work"'s cached ANTHROPIC_AUTH_TOKEN;
	// it must attempt to load "personal.enc.yaml" (and fail closed when locked).
	personalPosture := postureFn(cfg, "personal", proj, home)
	personalSess, err := agentQueryFn(cfg, "personal", proj, home, personalPosture)
	if err != nil {
		t.Fatalf("agentQueryFn(personal): %v", err)
	}
	defer personalSess.Close()
	_, askErr := personalSess.Ask(context.Background(), "what permissions?")
	if askErr == nil || !strings.Contains(askErr.Error(), `secret store "personal"`) {
		t.Fatalf("personal Ask err = %v, want locked personal store error (must not reuse work token)", askErr)
	}
	if !slices.Contains(loadedStores, "personal.enc.yaml") {
		t.Errorf("expected personal.enc.yaml decryption attempt, got loadedStores=%v", loadedStores)
	}

	// 2. Editing "work"'s gateway endpoint/store must ALSO drop cached "work" gateway credentials.
	loadedStores = nil
	editedWork := workCtx
	editedWork.Gateways = map[string]config.GatewayConfig{
		"corp": {
			URL:       "https://gw.staging.example",
			Store:     "staging",
			Key:       "staging_token",
			API:       string(config.GatewayAPIAnthropicMessages),
			Harnesses: []string{"claude"},
		},
	}
	cfgEdited := &config.Config{Contexts: map[string]config.Context{"work": editedWork}}
	workPosture := postureFn(cfgEdited, "work", proj, home)
	workSess, err := agentQueryFn(cfgEdited, "work", proj, home, workPosture)
	if err != nil {
		t.Fatalf("agentQueryFn(work edited): %v", err)
	}
	defer workSess.Close()
	_, workAskErr := workSess.Ask(context.Background(), "what permissions?")
	if workAskErr == nil || !strings.Contains(workAskErr.Error(), `secret store "staging"`) {
		t.Fatalf("edited work Ask err = %v, want locked staging store error (must not reuse old corp token)", workAskErr)
	}
	if !slices.Contains(loadedStores, "staging.enc.yaml") {
		t.Errorf("expected staging.enc.yaml decryption attempt, got loadedStores=%v", loadedStores)
	}

	// 3. Bound modal runner also drops cached credentials when Store/Key changes on the SAME URL.
	loadedStores = nil
	sameURLNewStore := workCtx
	sameURLNewStore.Gateways = map[string]config.GatewayConfig{
		"corp": {
			URL:       "https://gw.work.example",
			Store:     "staging",
			Key:       "rotated_token",
			API:       string(config.GatewayAPIAnthropicMessages),
			Harnesses: []string{"claude"},
		},
	}
	cfgSameURL := &config.Config{Contexts: map[string]config.Context{"work": sameURLNewStore}}
	sameURLSess, err := agentQueryFn(cfgSameURL, "work", proj, home, postureFn(cfgSameURL, "work", proj, home))
	if err != nil {
		t.Fatalf("agentQueryFn(same URL, new store): %v", err)
	}
	defer sameURLSess.Close()
	if _, err := sameURLSess.Ask(context.Background(), "hi"); err == nil || !strings.Contains(err.Error(), `secret store "staging"`) {
		t.Fatalf("same-URL store rotation Ask err = %v, want locked staging store error", err)
	}
	if !slices.Contains(loadedStores, "staging.enc.yaml") {
		t.Errorf("expected staging.enc.yaml decryption attempt on same-URL store rotation, got %v", loadedStores)
	}

	// 4. Changing Context.Secret or {{ .secrets.* }} template drops stale pre-resolved env.
	rotatedSecretCtx := workCtx
	rotatedSecretCtx.Secret = "staging"
	cfgRotatedSecret := &config.Config{Contexts: map[string]config.Context{"work": rotatedSecretCtx}}
	if got := mr.resolvedEnvFor(cfgRotatedSecret, "work", "claude"); got != nil {
		t.Errorf("expected resolvedEnvFor to drop cached env when Context.Secret changed, got %v", got)
	}

	// 5. Embedded dashboard honors live session `--gateway none` override even when disk profile sets gateway_choice.
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o700); err != nil {
		t.Fatal(err)
	}
	diskWorkYAML := "agent: claude\ngateways:\n  corp:\n    url: https://gw.work.example\n    store: work\n    key: api_token\n    api: anthropic_messages\n    harnesses: [claude]\ngateway_choice:\n  claude: corp\n"
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "work.yaml"), []byte(diskWorkYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	loadedStores = nil
	liveNoneQueryFn, liveNonePostureFn := mr.dashboardQueryDepsWithLiveSession(home, "work", "claude", "none")
	liveNoneSess, err := liveNoneQueryFn(cfg, "work", proj, home, liveNonePostureFn(cfg, "work", proj, home))
	if err != nil {
		t.Fatalf("liveNoneQueryFn: %v", err)
	}
	defer liveNoneSess.Close()
	_, noneAskErr := liveNoneSess.Ask(context.Background(), "hi")
	if noneAskErr != nil && strings.Contains(noneAskErr.Error(), `secret store "work"`) {
		t.Fatalf("live --gateway none session must not touch corp gateway store: %v", noneAskErr)
	}
	if len(loadedStores) != 0 {
		t.Errorf("expected zero gateway store loads under live --gateway none, got %v", loadedStores)
	}

	// 6. Clearing gateway_choice in the embedded dashboard draft must NOT restore liveGateway.
	loadedStores = nil
	liveCorpQueryFn, liveCorpPostureFn := mr.dashboardQueryDepsWithLiveSession(home, "work", "claude", "corp")
	clearedWork := workCtx
	clearedWork.GatewayChoice = nil
	cfgCleared := &config.Config{Contexts: map[string]config.Context{"work": clearedWork}}
	clearedSess, err := liveCorpQueryFn(cfgCleared, "work", proj, home, liveCorpPostureFn(cfgCleared, "work", proj, home))
	if err != nil {
		t.Fatalf("liveCorpQueryFn(cleared): %v", err)
	}
	defer clearedSess.Close()
	_, clearedAskErr := clearedSess.Ask(context.Background(), "hi")
	if clearedAskErr != nil && strings.Contains(clearedAskErr.Error(), `secret store "work"`) {
		t.Fatalf("cleared gateway_choice must not restore live corp gateway: %v", clearedAskErr)
	}
	if len(loadedStores) != 0 {
		t.Errorf("expected zero gateway store loads when dashboard cleared gateway_choice, got %v", loadedStores)
	}
}

func TestReadOnlySpawner_OpenCodeAuthExportImportAndNoRawDBCopy(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "rooc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	proj := t.TempDir()

	// Fake opencode binary supporting `auth export --standalone` and `auth import --standalone`.
	binDir := t.TempDir()
	fakeOC := filepath.Join(binDir, "opencode")
	exportTrace := filepath.Join(binDir, "export-db.log")
	script := "#!/bin/sh\n" +
		"if [ ! -f \"$OPENCODE_CONFIG_DIR/opencode.jsonc\" ] || [ \"$XDG_CONFIG_HOME\" != \"$OPENCODE_CONFIG_DIR\" ]; then\n" +
		"  echo \"unisolated OPENCODE_CONFIG_DIR=$OPENCODE_CONFIG_DIR XDG_CONFIG_HOME=$XDG_CONFIG_HOME\" >&2\n" +
		"  exit 2\n" +
		"fi\n" +
		"if grep -q '__mcp-bridge' \"$OPENCODE_CONFIG_DIR/opencode.jsonc\" 2>/dev/null; then\n" +
		"  echo 'auth command saw aide MCP socket config prematurely' >&2\n" +
		"  exit 3\n" +
		"fi\n" +
		"if [ \"$1\" = \"auth\" ] && [ \"$2\" = \"export\" ]; then\n" +
		"  printf '%s\\n' \"${OPENCODE_DB:-DEFAULT}\" >> " + exportTrace + "\n" +
		"  if [ -n \"$OPENCODE_DB\" ]; then\n" +
		"    cat \"${OPENCODE_DB}.auth\" 2>/dev/null || printf '[]'\n" +
		"  else\n" +
		"    cat \"$HOME/.local/share/opencode/opencode.db.auth\" 2>/dev/null || printf '[]'\n" +
		"  fi\n" +
		"  exit 0\n" +
		"fi\n" +
		"if [ \"$1\" = \"auth\" ] && [ \"$2\" = \"import\" ]; then\n" +
		"  printf 'IMPORTED:' > \"$OPENCODE_DB\"\n" +
		"  cat >> \"$OPENCODE_DB\"\n" +
		"  exit 0\n" +
		"fi\n" +
		"exit 0\n"
	if err := os.WriteFile(fakeOC, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	globalOCData := filepath.Join(home, ".local", "share", "opencode")
	if err := os.MkdirAll(globalOCData, 0o700); err != nil {
		t.Fatal(err)
	}
	// Raw DB contains sensitive cross-workspace transcript text that MUST NOT land in scratch.
	if err := os.WriteFile(filepath.Join(globalOCData, "opencode.db"), []byte("RAW-SECRET-TRANSCRIPT-DATA"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(globalOCData, "opencode.db.auth"), []byte(`[{"id":"anthropic","key":"oc-global-tok"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(globalOCData, "auth.json"), []byte(`{"global":true}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Default profile (!SelectsConfigDir): scrubs poisoned BaseEnv OPENCODE_DB, exports auth JSON only.
	poisonFile := filepath.Join(proj, ".env.secret")
	if err := os.WriteFile(poisonFile, []byte("TOP-SECRET=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	scratchDef := t.TempDir()
	spDef := NewReadOnlySpawner(ReadOnlySpawnerOptions{
		ProfileName: config.DefaultProfileName,
		Context:     config.Context{Name: config.DefaultProfileName, Agent: "opencode"},
		HomeDir:     home,
		ProjectRoot: proj,
		Sandbox:     &captureSandbox{},
		LookPath:    func(string) (string, error) { return fakeOC, nil },
		BaseEnv:     []string{"PATH=/usr/bin:/bin", "OPENCODE_DB=" + poisonFile},
	})
	specDef, err := spDef.Prepare(context.Background(), agentquery.SpawnRequest{
		Role:        agentquery.RolePermissionAdvisor,
		Harness:     "opencode",
		ProfileName: config.DefaultProfileName,
		ScratchDir:  scratchDef,
		SocketPath:  filepath.Join(scratchDef, "s"),
		BridgeToken: "bt",
		Prompt:      "hi",
	})
	if err != nil {
		t.Fatalf("Prepare(default opencode): %v", err)
	}
	for _, p := range specDef.CleanupPaths {
		_ = os.RemoveAll(p)
	}
	seededDef, err := os.ReadFile(filepath.Join(scratchDef, "opencode.db"))
	if err != nil {
		t.Fatalf("default scratch opencode.db missing: %v", err)
	}
	if strings.Contains(string(seededDef), "RAW-SECRET-TRANSCRIPT-DATA") || strings.Contains(string(seededDef), "TOP-SECRET") {
		t.Fatalf("raw transcript or poisoned OPENCODE_DB leaked into scratch: %q", seededDef)
	}
	if string(seededDef) != `IMPORTED:[{"id":"anthropic","key":"oc-global-tok"}]` {
		t.Errorf("default scratch opencode.db = %q, want imported auth JSON", seededDef)
	}

	// 2. Isolated profile (SelectsConfigDir): exports from profile opencode.db and does NOT copy global auth.json.
	workOCDir := filepath.Join(home, ".opencode-work")
	if err := os.MkdirAll(workOCDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workOCDir, "opencode.db"), []byte("WORK-TRANSCRIPT-DATA"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workOCDir, "opencode.db.auth"), []byte(`[{"id":"openai","key":"oc-work-tok"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	workCtx := config.Context{
		Name:       "work",
		Profile:    "work",
		Agent:      "opencode",
		ConfigDirs: map[string]string{"opencode": workOCDir},
	}
	scratchWork := t.TempDir()
	spWork := NewReadOnlySpawner(ReadOnlySpawnerOptions{
		ProfileName: "work",
		Context:     workCtx,
		HomeDir:     home,
		ProjectRoot: proj,
		Sandbox:     &captureSandbox{},
		LookPath:    func(string) (string, error) { return fakeOC, nil },
		BaseEnv:     []string{"PATH=/usr/bin:/bin"},
	})
	specWork, err := spWork.Prepare(context.Background(), agentquery.SpawnRequest{
		Role:        agentquery.RolePermissionAdvisor,
		Harness:     "opencode",
		ProfileName: "work",
		ScratchDir:  scratchWork,
		SocketPath:  filepath.Join(scratchWork, "s"),
		BridgeToken: "bt",
		Prompt:      "hi",
	})
	if err != nil {
		t.Fatalf("Prepare(work opencode): %v", err)
	}
	for _, p := range specWork.CleanupPaths {
		_ = os.RemoveAll(p)
	}
	seededWork, err := os.ReadFile(filepath.Join(scratchWork, "opencode.db"))
	if err != nil || string(seededWork) != `IMPORTED:[{"id":"openai","key":"oc-work-tok"}]` {
		t.Errorf("work scratch opencode.db = (%q, %v), want imported work auth", seededWork, err)
	}
	if _, err := os.Stat(filepath.Join(scratchWork, "xdg-data", "opencode", "auth.json")); !os.IsNotExist(err) {
		t.Errorf("isolated work profile must NOT copy global auth.json into scratch xdg-data (err=%v)", err)
	}

	// 3. Host-side auth copy refuses symlinks pointing to never_allow / secret targets.
	claudeProfDir := filepath.Join(home, ".claude-work")
	if err := os.MkdirAll(claudeProfDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(poisonFile, filepath.Join(claudeProfDir, ".credentials.json")); err != nil {
		t.Fatal(err)
	}
	scratchClaude := t.TempDir()
	spClaude := NewReadOnlySpawner(ReadOnlySpawnerOptions{
		Config:      &config.Config{NeverAllow: []string{"{{ .project_root }}/.env.secret"}},
		ProfileName: "work",
		Context:     config.Context{Name: "work", Profile: "work", ConfigDirs: map[string]string{"claude": claudeProfDir}},
		HomeDir:     home,
		ProjectRoot: proj,
		Sandbox:     &captureSandbox{},
		LookPath:    func(bin string) (string, error) { return "/usr/bin/" + bin, nil },
		BaseEnv:     []string{"PATH=/usr/bin"},
	})
	specClaude, err := spClaude.Prepare(context.Background(), agentquery.SpawnRequest{
		Role:        agentquery.RolePermissionAdvisor,
		Harness:     "claude",
		ProfileName: "work",
		ScratchDir:  scratchClaude,
		SocketPath:  filepath.Join(scratchClaude, "s"),
		BridgeToken: "bt",
		Prompt:      "hi",
	})
	if err != nil {
		t.Fatalf("Prepare(claude symlink cred): %v", err)
	}
	for _, p := range specClaude.CleanupPaths {
		_ = os.RemoveAll(p)
	}
	if _, err := os.Stat(filepath.Join(scratchClaude, "claude", ".credentials.json")); !os.IsNotExist(err) {
		t.Errorf("symlinked .credentials.json must NOT be copied into scratch (err=%v)", err)
	}
}

func TestReadOnlySpawner_GatewayScopingKeylessDenyAndRankerProjectRoot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	proj := t.TempDir()

	// 1. Cross-harness gateway (claude-only corp) must NOT inject bare OPENAI_BASE_URL into codex helper.
	ctx := config.Context{
		Name:  "work",
		Agent: "claude",
		Gateways: map[string]config.GatewayConfig{
			"corp": {
				URL:       "http://127.0.0.1:4000",
				NoAuth:    true,
				API:       string(config.GatewayAPIAnthropicMessages),
				Harnesses: []string{"claude"},
			},
		},
		GatewayChoice: map[string]string{"claude": "corp"},
	}
	capSB := &captureSandbox{}
	scratchCodex := t.TempDir()
	spCodex := NewReadOnlySpawner(ReadOnlySpawnerOptions{
		Config: &config.Config{
			NeverAllow: []string{"{{ .project_root }}/.env"},
			Contexts:   map[string]config.Context{"work": ctx},
		},
		ProfileName:   "work",
		Context:       ctx,
		HomeDir:       home,
		ProjectRoot:   proj,
		SandboxConfig: &config.SandboxPolicy{Denied: []string{"{{ .project_root }}/secrets", "~/private"}},
		Sandbox:       capSB,
		LookPath:      func(bin string) (string, error) { return "/usr/bin/" + bin, nil },
		BaseEnv:       []string{"PATH=/usr/bin"},
	})
	specCodex, err := spCodex.Prepare(context.Background(), agentquery.SpawnRequest{
		Role:        agentquery.RoleConversationRanker,
		Harness:     "codex",
		ProfileName: "work",
		ScratchDir:  scratchCodex,
		SocketPath:  filepath.Join(scratchCodex, "s"),
		BridgeToken: "bt",
		Prompt:      "rank",
	})
	if err != nil {
		t.Fatalf("Prepare(codex ranker): %v", err)
	}
	for _, p := range specCodex.CleanupPaths {
		_ = os.RemoveAll(p)
	}
	for _, kv := range specCodex.Cmd.Env {
		if strings.HasPrefix(kv, "ANTHROPIC_BASE_URL=") || strings.HasPrefix(kv, "OPENAI_BASE_URL=") {
			t.Errorf("cross-harness gateway leaked into codex env: %s", kv)
		}
	}
	// RoleConversationRanker runs with Cmd.Dir = scratchCodex while preserving pol.ProjectRoot = proj.
	if specCodex.Cmd.Dir != scratchCodex {
		t.Errorf("RoleConversationRanker Cmd.Dir = %q, want scratch %q", specCodex.Cmd.Dir, scratchCodex)
	}
	if capSB.policy.ProjectRoot != filepath.Clean(proj) {
		t.Errorf("RoleConversationRanker policy.ProjectRoot = %q, want %q", capSB.policy.ProjectRoot, filepath.Clean(proj))
	}
	if !slices.Contains(capSB.policy.ExtraDenied, filepath.Join(proj, ".env")) || !slices.Contains(capSB.policy.ExtraDenied, filepath.Join(proj, "secrets")) {
		t.Errorf("expected project_root never_allow and denied paths in ExtraDenied, got %v", capSB.policy.ExtraDenied)
	}
	if slices.Contains(capSB.policy.ExtraDenied, "/.env") || slices.Contains(capSB.policy.ExtraDenied, "/secrets") {
		t.Errorf("unresolved project_root template expanded to root path in ExtraDenied: %v", capSB.policy.ExtraDenied)
	}

	// 2. Keyless gateway fails closed if never_allow_env strips ANTHROPIC_AUTH_TOKEN placeholder.
	scratchClaude := t.TempDir()
	spBlocked := NewReadOnlySpawner(ReadOnlySpawnerOptions{
		Config: &config.Config{
			NeverAllowEnv: []string{"ANTHROPIC_AUTH_TOKEN"},
			Contexts:      map[string]config.Context{"work": ctx},
		},
		ProfileName: "work",
		Context:     ctx,
		HomeDir:     home,
		ProjectRoot: proj,
		Sandbox:     &captureSandbox{},
		LookPath:    func(bin string) (string, error) { return "/usr/bin/" + bin, nil },
		BaseEnv:     []string{"PATH=/usr/bin"},
	})
	if _, err := spBlocked.Prepare(context.Background(), agentquery.SpawnRequest{
		Role:        agentquery.RolePermissionAdvisor,
		Harness:     "claude",
		ProfileName: "work",
		ScratchDir:  scratchClaude,
		SocketPath:  filepath.Join(scratchClaude, "s"),
		BridgeToken: "bt",
		Prompt:      "hi",
	}); err == nil || !strings.Contains(err.Error(), "never_allow_env") {
		t.Fatalf("expected Prepare to fail closed on never_allow_env stripping keyless placeholder, got %v", err)
	}

	// 3. Non-loopback keyless gateway is rejected by ValidateGatewayTarget.
	remoteKeylessCtx := config.Context{
		Name:  "work",
		Agent: "claude",
		Gateways: map[string]config.GatewayConfig{
			"bad": {
				URL:       "https://gw.work.example",
				NoAuth:    true,
				API:       string(config.GatewayAPIAnthropicMessages),
				Harnesses: []string{"claude"},
			},
		},
		GatewayChoice: map[string]string{"claude": "bad"},
	}
	spRemoteKeyless := NewReadOnlySpawner(ReadOnlySpawnerOptions{
		ProfileName: "work",
		Context:     remoteKeylessCtx,
		HomeDir:     home,
		ProjectRoot: proj,
		Sandbox:     &captureSandbox{},
		LookPath:    func(bin string) (string, error) { return "/usr/bin/" + bin, nil },
		BaseEnv:     []string{"PATH=/usr/bin"},
	})
	if _, err := spRemoteKeyless.Prepare(context.Background(), agentquery.SpawnRequest{
		Role:        agentquery.RolePermissionAdvisor,
		Harness:     "claude",
		ProfileName: "work",
		ScratchDir:  t.TempDir(),
		SocketPath:  filepath.Join(scratchClaude, "s2"),
		BridgeToken: "bt",
		Prompt:      "hi",
	}); err == nil || !strings.Contains(err.Error(), "keyless but not on localhost") {
		t.Fatalf("expected ValidateGatewayTarget rejection for non-loopback keyless gateway, got %v", err)
	}
}

func TestReadOnlySpawner_OpenCodeWritesSelectedGatewayProviderAndModel(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	proj := t.TempDir()
	ocDir := filepath.Join(home, ".opencode-work")
	if err := os.MkdirAll(ocDir, 0o700); err != nil {
		t.Fatal(err)
	}
	srcCfg := `{
		"model": "aide-corp/claude-sonnet-4",
		"plugin": ["should-not-copy"],
		"providers": {
			"aide-corp": {
				"package": "@ai-sdk/anthropic",
				"name": "aide-corp",
				"settings": {"baseURL": "https://old.example/v1"},
				"models": {
					"claude-sonnet-4": {
						"name": "Claude Sonnet 4",
						"limit": {"context": 200000, "output": 16384},
						"capabilities": {"reasoning": {"supported": true}},
						"cost": {"input": 3, "output": 15, "cache": {"read": 0.3, "write": 3.75}}
					}
				}
			}
		}
	}`
	if err := os.WriteFile(filepath.Join(ocDir, "opencode.jsonc"), []byte(srcCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	ocCtx := config.Context{
		Name:       "work",
		Profile:    "work",
		Agent:      "opencode",
		ConfigDirs: map[string]string{"opencode": ocDir},
		Gateways: map[string]config.GatewayConfig{
			"corp": {
				URL:       "https://gw.corp.example",
				Store:     "work",
				Key:       "api_token",
				API:       string(config.GatewayAPIAnthropicMessages),
				Harnesses: []string{"opencode"},
			},
		},
		GatewayChoice: map[string]string{"opencode": "corp"},
	}
	scratch := t.TempDir()
	sp := NewReadOnlySpawner(ReadOnlySpawnerOptions{
		ProfileName:        "work",
		Context:            ocCtx,
		HomeDir:            home,
		ProjectRoot:        proj,
		Sandbox:            &captureSandbox{},
		LookPath:           func(bin string) (string, error) { return "/usr/bin/" + bin, nil },
		BaseEnv:            []string{"PATH=/usr/bin"},
		ResolvedProfileEnv: map[string]string{"AIDE_GW_CORP_KEY": "tok-opencode-gw"},
	})
	spec, err := sp.Prepare(context.Background(), agentquery.SpawnRequest{
		Role:        agentquery.RolePermissionAdvisor,
		Harness:     "opencode",
		ProfileName: "work",
		ScratchDir:  scratch,
		SocketPath:  filepath.Join(scratch, "s"),
		BridgeToken: "bt",
		Prompt:      "hi",
	})
	if err != nil {
		t.Fatalf("Prepare(opencode gateway): %v", err)
	}
	for _, p := range spec.CleanupPaths {
		_ = os.RemoveAll(p)
	}
	raw, err := os.ReadFile(filepath.Join(scratch, "opencode", "opencode.jsonc"))
	if err != nil {
		t.Fatalf("read scratch opencode.jsonc: %v", err)
	}
	body := string(raw)
	if !strings.Contains(body, `"https://gw.corp.example/v1"`) || !strings.Contains(body, `"aide-corp/claude-sonnet-4"`) {
		t.Fatalf("scratch opencode.jsonc missing gateway provider/model:\n%s", body)
	}
	for _, want := range []string{`"context": 200000`, `"output": 16384`, `"supported": true`, `"input": 3`, `"read": 0.3`} {
		if !strings.Contains(body, want) {
			t.Errorf("scratch opencode.jsonc dropped synced model metadata (%s):\n%s", want, body)
		}
	}
	if strings.Contains(body, "should-not-copy") {
		t.Fatalf("scratch opencode.jsonc must not copy user plugins:\n%s", body)
	}
	if !slices.Contains(spec.ExactSecrets, "tok-opencode-gw") {
		t.Errorf("expected tok-opencode-gw in ExactSecrets, got %v", spec.ExactSecrets)
	}
}

func TestIsNeutralDir(t *testing.T) {
	home := t.TempDir()
	homeParent := filepath.Dir(home)
	normalRepo := filepath.Join(home, "repo")
	if err := os.MkdirAll(normalRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	linkToHome := filepath.Join(normalRepo, "home-link")
	if err := os.Symlink(home, linkToHome); err != nil {
		t.Fatal(err)
	}
	linkToTmp := filepath.Join(normalRepo, "tmp-link")
	if err := os.Symlink("/tmp", linkToTmp); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		dir  string
		want bool
	}{
		{"root", "/", true},
		{"home", home, true},
		{"home-parent", homeParent, true},
		{"os-tempdir", os.TempDir(), true},
		{"slash-tmp", "/tmp", true},
		{"symlink-to-home", linkToHome, true},
		{"symlink-to-tmp", linkToTmp, true},
		{"normal-repo-in-home", normalRepo, false},
		{"normal-subdir-in-tempdir", t.TempDir(), false},
	}
	if runtime.GOOS == "darwin" {
		cases = append(cases, struct {
			name string
			dir  string
			want bool
		}{"private-tmp", "/private/tmp", true})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsNeutralDir(tc.dir, home); got != tc.want {
				t.Errorf("IsNeutralDir(%q, %q) = %v, want %v", tc.dir, home, got, tc.want)
			}
		})
	}
}

func TestReadOnlySpawner_NeutralDirClearsProjectRoot(t *testing.T) {
	home := t.TempDir()
	scratch := t.TempDir()
	fakeBin := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	linkToTmp := filepath.Join(home, "tmp-alias")
	if err := os.Symlink("/tmp", linkToTmp); err != nil {
		t.Fatal(err)
	}

	for _, dir := range []string{"/", home, filepath.Dir(home), os.TempDir(), "/tmp", linkToTmp} {
		capSB := &captureSandbox{}
		sp := NewReadOnlySpawner(ReadOnlySpawnerOptions{
			ProfileName: config.DefaultProfileName,
			Context:     config.Context{Name: config.DefaultProfileName},
			HomeDir:     home,
			ProjectRoot: dir,
			Sandbox:     capSB,
			LookPath:    func(string) (string, error) { return fakeBin, nil },
		})
		spec, err := sp.Prepare(context.Background(), agentquery.SpawnRequest{
			Role:        agentquery.RolePermissionAdvisor,
			Harness:     "claude",
			ProfileName: config.DefaultProfileName,
			ProjectRoot: dir,
			ScratchDir:  scratch,
			SocketPath:  filepath.Join(scratch, "s"),
			BridgeToken: "tok-neutral",
			AideBinary:  fakeBin,
			Prompt:      "hi",
		})
		if err != nil {
			t.Fatalf("Prepare(%q) error: %v", dir, err)
		}
		for _, p := range spec.CleanupPaths {
			_ = os.RemoveAll(p)
		}
		if capSB.policy.ProjectRoot != "" {
			t.Errorf("Prepare(%q): policy.ProjectRoot = %q, want empty", dir, capSB.policy.ProjectRoot)
		}
		if spec.Cmd.Dir != scratch {
			t.Errorf("Prepare(%q): cmd.Dir = %q, want scratch %q", dir, spec.Cmd.Dir, scratch)
		}
	}
}

func TestClassifyStoreLockedError(t *testing.T) {
	tests := []struct {
		name          string
		err           error
		wantLocked    bool
		wantUnplugged bool
	}{
		{
			name:          "non-tty prompt locked",
			err:           fmt.Errorf("failed to decrypt data key: %w", secrets.ErrNoTTYPrompt),
			wantLocked:    true,
			wantUnplugged: false,
		},
		{
			name:          "non-tty prompt requesting yubikey insert",
			err:           fmt.Errorf("yubikey: Please insert YubiKey: %w", secrets.ErrNoTTYPrompt),
			wantLocked:    true,
			wantUnplugged: true,
		},
		{
			name:          "no yubikey found",
			err:           errors.New("failed to decrypt data key: age-plugin-yubikey: no YubiKey found"),
			wantLocked:    true,
			wantUnplugged: true,
		},
		{
			name:          "pcsc sharing violation",
			err:           errors.New("failed to decrypt data key: PC/SC sharing violation"),
			wantLocked:    true,
			wantUnplugged: true,
		},
		{
			name:       "missing store file is permanent",
			err:        fmt.Errorf("stat store: %w", os.ErrNotExist),
			wantLocked: false,
		},
		{
			name:       "context canceled is permanent",
			err:        context.Canceled,
			wantLocked: false,
		},
		{
			name:       "deadline exceeded is permanent",
			err:        context.DeadlineExceeded,
			wantLocked: false,
		},
		{
			name:       "missing key in decrypted store is permanent",
			err:        fmt.Errorf("gateway: %w", ErrCredentialKeyMissing),
			wantLocked: false,
		},
		{
			name:       "corrupt sops file is permanent",
			err:        errors.New("failed to load encrypted secrets file: yaml: invalid"),
			wantLocked: false,
		},
		{
			name:       "mac mismatch is permanent",
			err:        errors.New("failed to verify secrets data integrity: MAC mismatch"),
			wantLocked: false,
		},
		{
			name:       "wrong recipient / no identity matched is permanent",
			err:        errors.New("failed to decrypt sops data key with age: no identity matched any of the recipients"),
			wantLocked: false,
		},
		{
			name:       "no age identities available is permanent",
			err:        errors.New("no age identities available for decryption"),
			wantLocked: false,
		},
		{
			name:       "symlink rejected is permanent",
			err:        errors.New(`secret store "/tmp/x" must not be a symlink`),
			wantLocked: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyStoreLockedError("work", "corp", "/cfg/secrets/corp.enc.yaml", tc.err)
			if tc.wantLocked {
				if got == nil {
					t.Fatalf("classifyStoreLockedError(%v) = nil, want *StoreLockedError", tc.err)
				}
				if got.ProfileName != "work" || got.StoreName != "corp" || got.StorePath != "/cfg/secrets/corp.enc.yaml" {
					t.Errorf("unexpected StoreLockedError metadata: %+v", got)
				}
				if got.Unplugged != tc.wantUnplugged {
					t.Errorf("Unplugged = %v, want %v", got.Unplugged, tc.wantUnplugged)
				}
				if !errors.Is(got, tc.err) {
					t.Errorf("StoreLockedError does not unwrap original error %v", tc.err)
				}
			} else if got != nil {
				t.Fatalf("classifyStoreLockedError(%v) = %+v, want nil", tc.err, got)
			}
		})
	}
}

func TestReadOnlySpawner_ContextSecretResolutionViaSecretCache(t *testing.T) {
	home := t.TempDir()
	cfgDir := t.TempDir()
	scratch := t.TempDir()
	proj := t.TempDir()
	secretsDir := filepath.Join(cfgDir, "secrets")
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(secretsDir, "work.enc.yaml")
	if err := os.WriteFile(storePath, []byte("dummy: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeBin := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(fakeBin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	var decryptCalls atomic.Int32
	var sawUI atomic.Bool
	cache := NewSecretCache("work")
	cache.decrypt = func(ctx context.Context, _ string) (map[string]string, error) {
		decryptCalls.Add(1)
		if _, ok := secrets.ClientUIFromContext(ctx); ok {
			sawUI.Store(true)
			return map[string]string{"api_tok": "sk-ctx-secret-999"}, nil
		}
		return nil, secrets.ErrNoTTYPrompt
	}

	workCtx := config.Context{
		Name:   "work",
		Agent:  "claude",
		Secret: "work",
		Env: map[string]string{
			"CORP_API_KEY": "{{ .secrets.api_tok }}",
		},
	}
	cfg := &config.Config{
		DefaultContext: "work",
		Contexts:       map[string]config.Context{"work": workCtx},
	}

	var recorded []string
	capSB := &captureSandbox{}
	sp := NewReadOnlySpawner(ReadOnlySpawnerOptions{
		Config:      cfg,
		ConfigDir:   cfgDir,
		ProfileName: "work",
		Context:     workCtx,
		HomeDir:     home,
		ProjectRoot: proj,
		Sandbox:     capSB,
		LookPath:    func(string) (string, error) { return fakeBin, nil },
		SecretCache: cache,
		OnExactSecrets: func(vals []string) {
			recorded = append(recorded, vals...)
		},
	})

	req := agentquery.SpawnRequest{
		Role:        agentquery.RolePermissionAdvisor,
		Harness:     "claude",
		ProfileName: "work",
		ProjectRoot: proj,
		ScratchDir:  scratch,
		SocketPath:  filepath.Join(scratch, "s"),
		BridgeToken: "tok",
		AideBinary:  fakeBin,
		Prompt:      "hi",
	}

	// 1. Without ClientUI in ctx, Prepare returns typed *StoreLockedError.
	_, err := sp.Prepare(context.Background(), req)
	var locked *StoreLockedError
	if !errors.As(err, &locked) {
		t.Fatalf("Prepare without UI error = %v, want *StoreLockedError", err)
	}
	if locked.ProfileName != "work" || locked.StoreName != "work" || locked.StorePath != storePath {
		t.Fatalf("unexpected StoreLockedError fields: %+v", locked)
	}

	// 2. With ClientUI in ctx, Prepare decrypts via SecretCache, injects env, and records ExactSecrets.
	ui := &plugin.ClientUI{}
	spec, err := sp.Prepare(secrets.WithClientUI(context.Background(), ui), req)
	if err != nil {
		t.Fatalf("Prepare with UI error = %v", err)
	}
	for _, p := range spec.CleanupPaths {
		_ = os.RemoveAll(p)
	}
	if !sawUI.Load() {
		t.Fatal("expected ClientUI from ctx threaded into SecretCache.decrypt")
	}
	if got, ok := envValue(spec.Cmd.Env, "CORP_API_KEY"); !ok || got != "sk-ctx-secret-999" {
		t.Fatalf("CORP_API_KEY = (%q, %v), want sk-ctx-secret-999", got, ok)
	}
	if !slices.Contains(spec.ExactSecrets, "sk-ctx-secret-999") {
		t.Fatalf("spec.ExactSecrets missing decrypted value: %v", spec.ExactSecrets)
	}
	if !slices.Contains(recorded, "sk-ctx-secret-999") {
		t.Fatalf("OnExactSecrets missing decrypted value: %v", recorded)
	}

	// 3. Second Prepare WITHOUT ClientUI hits the warmed SecretCache with no re-decrypt.
	callsBefore := decryptCalls.Load()
	spec2, err := sp.Prepare(context.Background(), req)
	if err != nil {
		t.Fatalf("second Prepare (cache hit) error = %v", err)
	}
	for _, p := range spec2.CleanupPaths {
		_ = os.RemoveAll(p)
	}
	if decryptCalls.Load() != callsBefore {
		t.Fatalf("expected cache hit on second Prepare, decrypt calls went from %d to %d", callsBefore, decryptCalls.Load())
	}

	// 4. DashboardQueryDeps threads optional *SecretCache into ReadOnlySpawner.Prepare.
	agentQueryFn, postureFn := DashboardQueryDeps(cfgDir, home, func(string) (string, error) { return fakeBin, nil }, nil, cache)
	sess, err := agentQueryFn(cfg, "work", proj, home, postureFn(cfg, "work", proj, home))
	if err != nil || sess == nil {
		t.Fatalf("DashboardQueryDeps agentQuery = (%v, %v)", sess, err)
	}
	sess.Close()
}
