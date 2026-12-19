package launcher

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/transcript"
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
	res, err := pool.Ask(context.Background(), "agy", "find auth", []transcript.SessionEntry{{Harness: "agy", SessionID: "s1"}}, false)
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
	// resolves gateway secret + Context.Env secret template, records ExactSecrets, and forwards LookPath.
	var lookPathCalls atomic.Int32
	l := &Launcher{
		ConfigDir:      cfgDir,
		Profile:        "work",
		Credentials:    []string{"corp"},
		CredentialsSet: true,
		LookPath: func(bin string) (string, error) {
			lookPathCalls.Add(1)
			return "/opt/custom-bin/" + bin, nil
		},
	}
	loadSecretStore = func(_ string) (map[string]string, error) {
		return map[string]string{
			"api_token": "gw-secret-value-123",
			"proxy_tok": "proxy-secret-value-456",
		}, nil
	}

	pool := NewStandaloneRankerPool(StandaloneRankerOptions{
		Config:      cfg,
		ConfigDir:   cfgDir,
		ProfileName: "work",
		ProfileCtx:  workCtx,
		HomeDir:     home,
		CWD:         proj,
		Launcher:    l,
	})
	defer pool.Close()

	// Network mode "none" returns NeedsAirGapConsent from ReadOnlySpawner.Prepare
	// after LookPath and gateway endpoint resolution succeed without spawning a binary.
	res, err := pool.Ask(context.Background(), "claude", "find webhook", nil, false)
	if err != nil {
		t.Fatalf("StandaloneRankerPool.Ask(software age gateway) unexpected error: %v", err)
	}
	if !res.NeedsAirGapConsent || res.AirGapTarget != "gw.work.example:443" {
		t.Fatalf("expected gateway endpoint gw.work.example:443 resolved from --gateway corp, got %+v", res)
	}
	if lookPathCalls.Load() == 0 {
		t.Fatal("expected Launcher.LookPath forwarded into standalone ranker spawner")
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

	// 2. Interactive YubiKey store (`secrets.ErrNoTTYPrompt`):
	// Warm fails silently in background, while Ask surfaces an actionable error wrapping ErrNoTTYPrompt.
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
	_, ykErr := ykPool.Ask(context.Background(), "claude", "find webhook", nil, false)
	if ykErr == nil || !errors.Is(ykErr, secrets.ErrNoTTYPrompt) {
		t.Fatalf("expected Ask error wrapping secrets.ErrNoTTYPrompt, got %v", ykErr)
	}
	if !strings.Contains(ykErr.Error(), `gateway "corp" requires secret store "work"`) || !strings.Contains(ykErr.Error(), "use / to filter locally") {
		t.Fatalf("expected actionable TUI guidance in error, got %q", ykErr.Error())
	}
}
