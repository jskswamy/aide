package launcher

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/pkg/conversation"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

func TestValidateContinuationWorkspace_RejectsFallbackForProfileWithMatchRules(t *testing.T) {
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")
	workRoot := filepath.Join(home, "work")
	workRepo := filepath.Join(workRoot, "billing")
	fallbackRepo := filepath.Join(home, "oss", "notes")
	personalRoot := filepath.Join(home, "personal")
	personalRepo := filepath.Join(personalRoot, "blog")
	for _, dir := range []string{cfgDir, workRepo, fallbackRepo, personalRepo} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	cfg := &config.Config{
		DefaultContext: config.DefaultProfileName,
		Contexts: map[string]config.Context{
			config.DefaultProfileName: {
				Name:  config.DefaultProfileName,
				Agent: "claude",
			},
			"work": {
				Name:  "work",
				Agent: "claude",
				Match: []config.MatchRule{{Path: workRoot + "/**"}},
			},
			"personal": {
				Name:  "personal",
				Agent: "claude",
				Match: []config.MatchRule{{Path: personalRoot + "/**"}},
			},
			"adhoc": {
				Name:  "adhoc",
				Agent: "claude",
			},
		},
	}

	// 1. Workspace matching "work" succeeds under "work".
	gotWS, err := ValidateContinuationWorkspace(cfg, cfgDir, "work", workRepo, home)
	if err != nil {
		t.Fatalf("ValidateContinuationWorkspace(work, workRepo) unexpected error: %v", err)
	}
	wantWorkRepo, _ := filepath.EvalSymlinks(workRepo)
	if gotWS != filepath.Clean(wantWorkRepo) {
		t.Fatalf("gotWS = %q, want %q", gotWS, wantWorkRepo)
	}

	// 2. Default-fallback workspace MUST be rejected when profileName == "work" defines match rules!
	if _, err := ValidateContinuationWorkspace(cfg, cfgDir, "work", fallbackRepo, home); err == nil || !strings.Contains(err.Error(), `does not match profile "work"`) {
		t.Fatalf("expected fallbackRepo rejected under profile 'work', got err=%v", err)
	}

	// 3. Even if DefaultContext == "work" (SourceFallback resolves Name=="work"), unmatched workspace MUST still be rejected because "work" defines match rules!
	cfgWorkDefault := *cfg
	cfgWorkDefault.DefaultContext = "work"
	if _, err := ValidateContinuationWorkspace(&cfgWorkDefault, cfgDir, "work", fallbackRepo, home); err == nil || !strings.Contains(err.Error(), `does not match profile "work"`) {
		t.Fatalf("expected fallbackRepo rejected under DefaultContext='work' with match rules, got err=%v", err)
	}

	// 4. Workspace matching "personal" is rejected under both "work" and "default".
	if _, err := ValidateContinuationWorkspace(cfg, cfgDir, "work", personalRepo, home); err == nil || !strings.Contains(err.Error(), `matches profile "personal"`) {
		t.Fatalf("expected personalRepo rejected under 'work', got err=%v", err)
	}
	if _, err := ValidateContinuationWorkspace(cfg, cfgDir, config.DefaultProfileName, personalRepo, home); err == nil || !strings.Contains(err.Error(), `matches profile "personal"`) {
		t.Fatalf("expected personalRepo rejected under 'default', got err=%v", err)
	}

	// 5. Default-fallback workspace remains allowed under "default" and under an ad-hoc profile without match rules.
	if _, err := ValidateContinuationWorkspace(cfg, cfgDir, config.DefaultProfileName, fallbackRepo, home); err != nil {
		t.Fatalf("ValidateContinuationWorkspace(default, fallbackRepo) unexpected error: %v", err)
	}
	if _, err := ValidateContinuationWorkspace(cfg, cfgDir, "adhoc", fallbackRepo, home); err != nil {
		t.Fatalf("ValidateContinuationWorkspace(adhoc, fallbackRepo) unexpected error: %v", err)
	}
}

func TestValidateContinuationWorkspace_SandboxDeniedAndCustomGuards(t *testing.T) {
	t.Cleanup(func() { _ = guards.SetCustomGuards(nil) })

	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")
	repo := filepath.Join(home, "repo")
	repoGit := filepath.Join(repo, ".git", "hooks")
	repoSub := filepath.Join(repo, "sub", "pkg")
	repoSecret := filepath.Join(repo, ".secret")
	parentDenied := filepath.Join(home, "restricted")
	parentDeniedSub := filepath.Join(parentDenied, "proj")
	clientRestricted := filepath.Join(home, "clients", "acme", "restricted")
	clientOpen := filepath.Join(home, "clients", "acme", "open")
	vault := filepath.Join(home, "vault")
	vaultSecret := filepath.Join(vault, "private")
	vaultPublic := filepath.Join(vault, "public")
	vaultPublicLink := filepath.Join(home, "vault-public-link")
	optinDir := filepath.Join(home, "team-optin")
	globalStaleDir := filepath.Join(home, "global-stale")

	for _, d := range []string{
		cfgDir, repoGit, repoSub, repoSecret,
		parentDeniedSub, clientRestricted, clientOpen,
		vaultSecret, vaultPublic, optinDir, globalStaleDir,
	} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(vaultPublic, vaultPublicLink); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init %s: %v (%s)", repo, err, out)
	}

	// Register a stale global custom guard to ensure per-config evaluation
	// neither leaks nor mutates process-global state.
	if err := guards.SetCustomGuards(map[string]guards.CustomGuardConfig{
		"global-stale": {Type: "default", Paths: []string{globalStaleDir}},
	}); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		DefaultContext: config.DefaultProfileName,
		GuardTypes: map[string]config.GuardType{
			"team-policy": {Behavior: "opt-in"},
		},
		CustomGuards: map[string]config.CustomGuard{
			"corp-vault": {
				Type:    "default",
				Paths:   []string{vault},
				Allowed: []string{vaultPublicLink}, // symlinked Allowed carve-out
			},
			"team-optin": {
				Type:  "team-policy",
				Paths: []string{optinDir},
			},
		},
		Contexts: map[string]config.Context{
			config.DefaultProfileName: {
				Name:  config.DefaultProfileName,
				Agent: "claude",
			},
			// Matchless non-default profile: must evaluate its own sandbox via ResolveSelected.
			"restricted-prof": {
				Name:  "restricted-prof",
				Agent: "claude",
				Sandbox: &config.SandboxRef{
					Inline: &config.SandboxPolicy{
						Denied: []string{
							parentDenied,
							"~/clients/*/restricted",
							"{{ .project_root }}/.secret",
							"{{ .project_root }}/.git/hooks",
							"{{ .runtime_dir }}/scratch-secret",
						},
					},
				},
			},
			"optin-extra": {
				Name:  "optin-extra",
				Agent: "claude",
				Sandbox: &config.SandboxRef{
					Inline: &config.SandboxPolicy{
						GuardsExtra: []string{"team-optin"},
					},
				},
			},
			"optin-cap": {
				Name:         "optin-cap",
				Agent:        "claude",
				Capabilities: []string{"ssh"},
			},
			"unguard-cap": {
				Name:  "unguard-cap",
				Agent: "claude",
				Sandbox: &config.SandboxRef{
					Inline: &config.SandboxPolicy{
						Unguard: []string{"corp-vault"},
					},
				},
			},
			"nosandbox": {
				Name:    "nosandbox",
				Agent:   "claude",
				Sandbox: &config.SandboxRef{Disabled: true},
			},
		},
	}

	// 1. sandbox.denied parent tree and single-segment glob block on matchless non-default profile.
	if _, err := ValidateContinuationWorkspace(cfg, cfgDir, "restricted-prof", parentDeniedSub, home); err == nil || !strings.Contains(err.Error(), "sandbox.denied") {
		t.Fatalf("expected parentDeniedSub blocked by sandbox.denied, got %v", err)
	}
	if _, err := ValidateContinuationWorkspace(cfg, cfgDir, "restricted-prof", clientRestricted, home); err == nil || !strings.Contains(err.Error(), "sandbox.denied") {
		t.Fatalf("expected clientRestricted blocked by glob sandbox.denied, got %v", err)
	}
	if _, err := ValidateContinuationWorkspace(cfg, cfgDir, "restricted-prof", clientOpen, home); err != nil {
		t.Fatalf("expected clientOpen allowed, got %v", err)
	}

	// 2. {{ .project_root }}/.secret and .git/hooks do NOT block repo root or subdirectory;
	// targeting .secret directly IS blocked.
	if _, err := ValidateContinuationWorkspace(cfg, cfgDir, "restricted-prof", repo, home); err != nil {
		t.Fatalf("expected repo root allowed despite denied subpaths, got %v", err)
	}
	if _, err := ValidateContinuationWorkspace(cfg, cfgDir, "restricted-prof", repoSub, home); err != nil {
		t.Fatalf("expected repo subdirectory allowed despite denied subpaths, got %v", err)
	}
	if _, err := ValidateContinuationWorkspace(cfg, cfgDir, "restricted-prof", repoSecret, home); err == nil || !strings.Contains(err.Error(), "sandbox.denied") {
		t.Fatalf("expected repo/.secret blocked directly, got %v", err)
	}

	// 3. Default custom guard blocks vault & vault/private even with no sandbox: block (sbRes.Config == nil),
	// while symlinked Allowed carve-out allows vault/public.
	if _, err := ValidateContinuationWorkspace(cfg, cfgDir, config.DefaultProfileName, vaultSecret, home); err == nil || !strings.Contains(err.Error(), `guard "corp-vault"`) {
		t.Fatalf("expected vaultSecret blocked by corp-vault, got %v", err)
	}
	if _, err := ValidateContinuationWorkspace(cfg, cfgDir, config.DefaultProfileName, vaultPublic, home); err != nil {
		t.Fatalf("expected symlinked Allowed carve-out vaultPublic allowed, got %v", err)
	}

	// 4. Stale global custom guard MUST NOT leak into per-config evaluation.
	if _, err := ValidateContinuationWorkspace(cfg, cfgDir, config.DefaultProfileName, globalStaleDir, home); err != nil {
		t.Fatalf("expected global-stale NOT leaked into per-config validation, got %v", err)
	}

	// 5. Opt-in custom guard via guard_types is enforced via guards_extra;
	// capability enable_guard ("ssh") resolves cleanly without error.
	if _, err := ValidateContinuationWorkspace(cfg, cfgDir, "optin-extra", optinDir, home); err == nil || !strings.Contains(err.Error(), `guard "team-optin"`) {
		t.Fatalf("expected optinDir blocked via guards_extra, got %v", err)
	}
	if _, err := ValidateContinuationWorkspace(cfg, cfgDir, "optin-cap", repo, home); err != nil {
		t.Fatalf("expected repo allowed under capability enable_guard (ssh), got %v", err)
	}
	if _, err := ValidateContinuationWorkspace(cfg, cfgDir, config.DefaultProfileName, optinDir, home); err != nil {
		t.Fatalf("expected optinDir allowed when opt-in guard is inactive, got %v", err)
	}

	// 6. Unguard disables corp-vault.
	if _, err := ValidateContinuationWorkspace(cfg, cfgDir, "unguard-cap", vaultSecret, home); err != nil {
		t.Fatalf("expected vaultSecret allowed under unguard-cap, got %v", err)
	}

	// 7. sandbox: false disables custom guard & sandbox.denied checks.
	if _, err := ValidateContinuationWorkspace(cfg, cfgDir, "nosandbox", vaultSecret, home); err != nil {
		t.Fatalf("expected vaultSecret allowed under sandbox:false, got %v", err)
	}

	// 8. Global registry must remain untouched.
	if got := guards.CustomGuardConfigs(); len(got) != 1 || got["global-stale"].Type != "default" {
		t.Fatalf("global registry mutated: %v", got)
	}

	// 9. Concurrent calls under -race must be safe.
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if idx%2 == 0 {
				if _, err := ValidateContinuationWorkspace(cfg, cfgDir, "restricted-prof", repoSub, home); err != nil {
					t.Errorf("concurrent allowed check failed: %v", err)
				}
			} else {
				if _, err := ValidateContinuationWorkspace(cfg, cfgDir, "optin-extra", optinDir, home); err == nil {
					t.Errorf("concurrent blocked check unexpectedly succeeded")
				}
			}
		}(i)
	}
	wg.Wait()
}

type stubRankerSpawner struct {
	prepareFn func(ctx context.Context, req agentquery.SpawnRequest) (*agentquery.SpawnSpec, error)
}

func (s stubRankerSpawner) Prepare(ctx context.Context, req agentquery.SpawnRequest) (*agentquery.SpawnSpec, error) {
	return s.prepareFn(ctx, req)
}

func TestRankerPool_ReuseSwitchWarmAndClose(t *testing.T) {
	var builds atomic.Int32
	var prepares atomic.Int32

	pool := NewRankerPool(RankerPoolOptions{
		ResolveHarness: func(target string) string {
			if target == "" {
				return "claude"
			}
			return target
		},
		Build: func(targetHarness string) (*agentquery.Session, error) {
			builds.Add(1)
			return agentquery.NewSession(agentquery.SessionConfig{
				Role:        agentquery.RoleConversationRanker,
				Harness:     targetHarness,
				ProfileName: config.DefaultProfileName,
				Spawner: stubRankerSpawner{
					prepareFn: func(_ context.Context, req agentquery.SpawnRequest) (*agentquery.SpawnSpec, error) {
						prepares.Add(1)
						return &agentquery.SpawnSpec{
							Harness:            req.Harness,
							NeedsAirGapConsent: true,
							AirGapTarget:       "test-endpoint:443",
						}, nil
					},
				},
			}), nil
		},
	})
	defer pool.Close()

	// 1. Warm("agy") creates session for agy and runs Session.Warm asynchronously.
	warmCmd := pool.Warm("agy")
	if warmCmd == nil {
		t.Fatal("expected non-nil Warm tea.Cmd")
	}
	if msg := warmCmd(); msg != nil {
		t.Fatalf("expected nil tea.Msg from Warm cmd, got %v", msg)
	}
	if builds.Load() != 1 || prepares.Load() != 1 {
		t.Fatalf("expected 1 build and 1 ACP warm prepare for agy, got builds=%d prepares=%d", builds.Load(), prepares.Load())
	}

	// 2. Subsequent Ask("agy", ...) reuses the existing agy session without rebuilding.
	res, err := pool.Ask(context.Background(), "agy", "find auth", []conversation.Session{{Harness: "agy", SessionID: "s1"}}, false)
	if err != nil {
		t.Fatalf("Ask(agy) unexpected error: %v", err)
	}
	if !res.NeedsAirGapConsent || builds.Load() != 1 {
		t.Fatalf("expected cached agy session reused (builds=1, airGap=true), got builds=%d res=%+v", builds.Load(), res)
	}

	// 3. Switching target harness to "claude" tears down "agy" and builds "claude".
	_, err = pool.Ask(context.Background(), "claude", "find billing", nil, false)
	if err != nil {
		t.Fatalf("Ask(claude) unexpected error: %v", err)
	}
	if builds.Load() != 2 {
		t.Fatalf("expected 2nd build on harness switch to claude, got %d", builds.Load())
	}

	// 4. Close resets pool cleanly.
	pool.Close()
	if snap := pool.Live(); snap.Stage != "" || snap.Text != "" {
		t.Fatalf("expected empty LiveSnapshot after Close, got %+v", snap)
	}
}

func TestStandaloneRankerPool_GatewaySecretResolutionAndNoTTYError(t *testing.T) {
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

	workCtx := config.Context{
		Name:    "work",
		Profile: "work",
		Agent:   "claude",
		Secret:  "work",
		Env: map[string]string{
			"CORP_PROXY_TOKEN": "{{ .secrets.proxy_tok }}",
			"AIDE_NET_PROBE":   "none",
		},
		Sandbox: &config.SandboxRef{
			Inline: &config.SandboxPolicy{
				Network: &config.NetworkPolicy{Mode: "none"},
			},
		},
		Gateways: map[string]config.GatewayConfig{
			"corp": {
				URL:       "https://gw.work.example",
				Store:     "work",
				Key:       "api_token",
				API:       string(config.GatewayAPIAnthropicMessages),
				Harnesses: []string{"claude"},
			},
		},
	}
	cfg := &config.Config{
		DefaultContext: "work",
		Contexts:       map[string]config.Context{"work": workCtx},
	}

	// 1. Software-age store + CLI `--gateway corp` + custom Launcher.LookPath:
	// air-gap consent is checked BEFORE decrypting secrets; once consented,
	// ReadOnlySpawner.Prepare resolves gateway secret + Context.Env secret template,
	// records ExactSecrets via OnExactSecrets, and forwards LookPath.
	fakeClaude := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(fakeClaude, []byte("#!/bin/sh\necho '{\"ranked\":[]}'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	var lookPathCalls atomic.Int32
	var loadCalls atomic.Int32
	l := &Launcher{
		ConfigDir:      cfgDir,
		Profile:        "work",
		Credentials:    []string{"corp"},
		CredentialsSet: true,
		LookPath: func(bin string) (string, error) {
			lookPathCalls.Add(1)
			if bin == "claude" {
				return fakeClaude, nil
			}
			return "/opt/custom-bin/" + bin, nil
		},
	}
	loadSecretStore = func(_ string) (map[string]string, error) {
		loadCalls.Add(1)
		return map[string]string{
			"api_token": "gw-secret-value-123",
			"proxy_tok": "proxy-secret-value-456",
		}, nil
	}

	sharedCache := NewSecretCache("work")
	pool := NewStandaloneRankerPool(StandaloneRankerOptions{
		Config:      cfg,
		ConfigDir:   cfgDir,
		ProfileName: "work",
		ProfileCtx:  workCtx,
		HomeDir:     home,
		CWD:         proj,
		Launcher:    l,
		SecretCache: sharedCache,
	})

	// Network mode "none" returns NeedsAirGapConsent from ReadOnlySpawner.Prepare
	// BEFORE decrypting any secrets (no premature YubiKey prompt).
	res, err := pool.Ask(context.Background(), "claude", "find webhook", nil, false)
	if err != nil {
		t.Fatalf("StandaloneRankerPool.Ask(air-gap check) unexpected error: %v", err)
	}
	if !res.NeedsAirGapConsent || res.AirGapTarget != "gw.work.example:443" {
		t.Fatalf("expected gateway endpoint gw.work.example:443 resolved from --gateway corp, got %+v", res)
	}
	if lookPathCalls.Load() == 0 {
		t.Fatal("expected Launcher.LookPath forwarded into standalone ranker spawner")
	}
	if loadCalls.Load() != 0 {
		t.Fatalf("expected zero secret decryption before air-gap consent, got %d", loadCalls.Load())
	}

	// Once air-gap consent is granted, ReadOnlySpawner.Prepare resolves both gateway
	// and Context.Secret template values and records them in pool.ExactSecrets().
	_, _ = pool.Ask(context.Background(), "claude", "find webhook", nil, true)
	if loadCalls.Load() == 0 {
		t.Fatal("expected ReadOnlySpawner.Prepare to decrypt secrets after air-gap consent")
	}
	gotSecrets := pool.ExactSecrets()
	var hasGWSecret, hasProxySecret bool
	for _, s := range gotSecrets {
		if s == "gw-secret-value-123" {
			hasGWSecret = true
		}
		if s == "proxy-secret-value-456" {
			hasProxySecret = true
		}
	}
	if !hasGWSecret || !hasProxySecret {
		t.Fatalf("expected decrypted gateway & template secrets recorded in ExactSecrets, got %v", gotSecrets)
	}

	// Closing a pool with an injected SecretCache must NOT close the caller's cache.
	pool.Close()
	sharedCache.mu.Lock()
	sharedClosed := sharedCache.closed
	sharedCache.mu.Unlock()
	if sharedClosed {
		t.Fatal("expected injected SecretCache to remain open after RankerPool.Close()")
	}
	sharedCache.Close()

	// 2. Interactive YubiKey store (`secrets.ErrNoTTYPrompt`):
	// Warm stays strictly NonTTYClientUI and fails silently in background, while
	// Ask surfaces *StoreLockedError wrapping ErrNoTTYPrompt with TUI guidance.
	loadSecretStore = func(_ string) (map[string]string, error) {
		return nil, secrets.ErrNoTTYPrompt
	}
	ykPool := NewStandaloneRankerPool(StandaloneRankerOptions{
		Config:      cfg,
		ConfigDir:   cfgDir,
		ProfileName: "work",
		ProfileCtx:  workCtx,
		HomeDir:     home,
		CWD:         proj,
		Launcher:    l,
	})
	defer ykPool.Close()

	if msg := ykPool.Warm("claude")(); msg != nil {
		t.Fatalf("expected Warm on YubiKey-gated store to fail silently with nil msg, got %v", msg)
	}
	_, ykErr := ykPool.Ask(context.Background(), "claude", "find webhook", nil, true)
	var lockedErr *StoreLockedError
	if ykErr == nil || !errors.As(ykErr, &lockedErr) {
		t.Fatalf("expected Ask error wrapping *StoreLockedError, got %v", ykErr)
	}
	if !errors.Is(ykErr, secrets.ErrNoTTYPrompt) {
		t.Fatalf("expected Ask error wrapping secrets.ErrNoTTYPrompt, got %v", ykErr)
	}
	if !strings.Contains(ykErr.Error(), `gateway "corp" requires secret store "work"`) || !strings.Contains(ykErr.Error(), "use / to filter locally") {
		t.Fatalf("expected actionable TUI guidance in error, got %q", ykErr.Error())
	}
}
