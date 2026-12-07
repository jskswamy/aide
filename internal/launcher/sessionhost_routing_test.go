package launcher

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"go.uber.org/mock/gomock"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/launcher/mocks"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/sessionhost"
	"github.com/jskswamy/aide/internal/trust"
)

func TestShouldUseSessionHost_Matrix(t *testing.T) {
	claudeDesc, hasClaude := harness.Lookup("claude")
	if !hasClaude {
		t.Fatal("claude harness missing")
	}

	cases := []struct {
		name          string
		interactive   bool
		noSessionHost bool
		desc          harness.Descriptor
		hasDesc       bool
		extraArgs     []string
		want          bool
	}{
		{"interactive tty session", true, false, claudeDesc, true, []string{"--model", "opus"}, true},
		{"non-interactive pipe", false, false, claudeDesc, true, nil, false},
		{"no-session-host flag", true, true, claudeDesc, true, nil, false},
		{"management mcp", true, false, claudeDesc, true, []string{"mcp", "list"}, false},
		{"management doctor", true, false, claudeDesc, true, []string{"doctor"}, false},
		{"management plugin", true, false, claudeDesc, true, []string{"plugin"}, false},
		{"short print -p", true, false, claudeDesc, true, []string{"-p", "hi"}, false},
		{"long --print", true, false, claudeDesc, true, []string{"--print", "hi"}, false},
		{"--help", true, false, claudeDesc, true, []string{"--help"}, false},
		{"-h", true, false, claudeDesc, true, []string{"-h"}, false},
		{"--version", true, false, claudeDesc, true, []string{"--version"}, false},
		{"-v", true, false, claudeDesc, true, []string{"-v"}, false},
		{"print after -- stays in sessionhost", true, false, claudeDesc, true, []string{"--", "-p"}, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ShouldUseSessionHost(tc.interactive, tc.noSessionHost, tc.desc, tc.hasDesc, tc.extraArgs); got != tc.want {
				t.Errorf("ShouldUseSessionHost = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLauncher_NoSessionHostDoesNotMintSessionFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	configDir := t.TempDir()
	cwd := t.TempDir()

	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
default_profile: work
`)

	ctrl := gomock.NewController(t)
	mockExec := mocks.NewMockExecer(ctrl)
	mockExec.EXPECT().Exec(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)

	l := &Launcher{
		Execer:        mockExec,
		ConfigDir:     configDir,
		LookPath:      func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		Interactive:   true,
		NoSessionHost: true,
		SessionHostRunner: func(sessionhost.Config) error {
			t.Fatal("SessionHostRunner must not be invoked when NoSessionHost=true")
			return nil
		},
	}

	if err := l.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if entries, err := os.ReadDir(session.DefaultSessionsDir(home)); err == nil && len(entries) > 0 {
		t.Errorf("--no-session-host must not create session files, got %v", entries)
	}
}

func TestLauncher_RoutesInteractiveToSessionHostAndCapturesOuterToken(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	t.Setenv("OSC7577_TOKEN", "outer-7577-token-xyz")
	configDir := t.TempDir()
	cwd := t.TempDir()

	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
default_profile: work
`)

	var capturedCfg sessionhost.Config
	l := &Launcher{
		ConfigDir:           configDir,
		LookPath:            func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		Interactive:         true,
		UnrestrictedNetwork: true,
		SessionHostRunner: func(cfg sessionhost.Config) error {
			capturedCfg = cfg
			return nil
		},
	}

	if err := l.Launch(cwd, "", []string{"--model", "opus"}, false, false, []string{"k8s"}, nil); err != nil {
		t.Fatalf("Launch() error = %v", err)
	}

	if capturedCfg.OuterToken != "outer-7577-token-xyz" {
		t.Errorf("OuterToken = %q, want outer-7577-token-xyz", capturedCfg.OuterToken)
	}
	if _, leaked := envValue(capturedCfg.Initial.Env, "OSC7577_TOKEN"); leaked {
		t.Errorf("OSC7577_TOKEN leaked into child Env")
	}
	if !capturedCfg.Initial.State.UnrestrictedNetwork || capturedCfg.Initial.State.NetworkMode != "unrestricted" {
		t.Errorf("UnrestrictedNetwork not persisted on Gen 1 State: %+v", capturedCfg.Initial.State)
	}
	if !slices.Contains(capturedCfg.Initial.KeptCLIArgs, "-N") || !slices.Contains(capturedCfg.Initial.KeptCLIArgs, "k8s") {
		t.Errorf("KeptCLIArgs = %v, expected -N and k8s", capturedCfg.Initial.KeptCLIArgs)
	}
}

func TestLauncher_PrepareGeneration_ValidationSOPSAndTrust(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	configDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Dir(configDir))
	cwd := t.TempDir()

	td := repoTestdataDir(t)
	t.Setenv("SOPS_AGE_KEY_FILE", filepath.Join(td, "age-key.txt"))
	secretsDir := filepath.Join(configDir, "secrets")
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	encData, err := os.ReadFile(filepath.Join(td, "test-secrets.enc.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretsDir, "work.enc.yaml"), encData, 0o600); err != nil {
		t.Fatal(err)
	}

	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
    sandbox: false
    gateways:
      corp:
        url: https://gw.example
        store: work
        key: anthropic_api_key
        harnesses: [claude, codex]
default_profile: work
`)

	var capturedCfg sessionhost.Config
	l := &Launcher{
		ConfigDir:      configDir,
		LookPath:       func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		Interactive:    true,
		Credentials:    nil,
		CredentialsSet: true,
		TrustStore:     trust.NewStore(filepath.Join(t.TempDir(), "trust")),
		SessionHostRunner: func(cfg sessionhost.Config) error {
			capturedCfg = cfg
			return nil
		},
	}

	if err := l.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if capturedCfg.Initial != nil {
		_ = capturedCfg.Initial.ApplyRes.Close()
	}
	if err := os.MkdirAll(capturedCfg.RuntimeDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// 1. Valid restart adding k8s + gateway + session secret ref.
	cs := &session.ChangeSet{
		WithCaps:          []string{"k8s"},
		Gateway:           "corp",
		SessionSecretRefs: map[string]session.SecretRef{"EXTRA_TOK": {Store: "work", Key: "context7_token"}},
	}
	cand, err := cs.Apply(capturedCfg.Initial.State)
	if err != nil {
		t.Fatal(err)
	}
	spec2, err := capturedCfg.PrepareGeneration(context.Background(), cand, cs, 2)
	if err != nil {
		t.Fatalf("PrepareGeneration gen2 error = %v", err)
	}
	_ = spec2.ApplyRes.Close()
	if val, ok := envValue(spec2.Env, "EXTRA_TOK"); !ok || val == "" || strings.Contains(val, "ENC[") {
		t.Errorf("Gen 2 did not decrypt session secret ref EXTRA_TOK: got (%q, %v)", val, ok)
	}
	if caps, _ := envValue(spec2.Env, "AIDE_CAPS"); !strings.Contains(caps, "k8s") {
		t.Errorf("Gen 2 AIDE_CAPS = %q, want k8s", caps)
	}

	// 2. Untrusted .aide.yaml must not activate docker without approval.
	if err := os.WriteFile(filepath.Join(cwd, ".aide.yaml"), []byte("capabilities: [docker]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	specUntrusted, err := capturedCfg.PrepareGeneration(context.Background(), cand, nil, 3)
	if err != nil {
		t.Fatalf("PrepareGeneration with untrusted .aide.yaml error = %v", err)
	}
	_ = specUntrusted.ApplyRes.Close()
	if caps, _ := envValue(specUntrusted.Env, "AIDE_CAPS"); strings.Contains(caps, "docker") {
		t.Errorf("untrusted .aide.yaml activated docker: AIDE_CAPS=%q", caps)
	}

	// 3. Invalid config.yaml fails PrepareGeneration before killing child.
	_ = os.WriteFile(filepath.Join(cwd, ".aide.yaml"), []byte("not: [valid: yaml"), 0o600)
	if _, err := capturedCfg.PrepareGeneration(context.Background(), cand, nil, 4); err == nil {
		t.Error("expected PrepareGeneration to fail on corrupt .aide.yaml")
	}

	// 4. Missing SOPS store fails PrepareGeneration before killing child.
	_ = os.Remove(filepath.Join(cwd, ".aide.yaml"))
	badCand := cand.Clone()
	badCand.SessionSecretRefs = map[string]session.SecretRef{"MISSING": {Store: "nonexistent", Key: "k"}}
	if _, err := capturedCfg.PrepareGeneration(context.Background(), badCand, nil, 5); err == nil {
		t.Error("expected PrepareGeneration to fail on missing SOPS store")
	}

	// 5. Harness switch clears HarnessSessionID cleanly and starts fresh (no resume/--last).
	switchCS := &session.ChangeSet{Harness: "codex"}
	candWithID := capturedCfg.Initial.State.Clone()
	candWithID.HarnessSessionID = "claude-only-123"
	switchCand, err := switchCS.Apply(candWithID)
	if err != nil {
		t.Fatal(err)
	}
	specSwitch, err := capturedCfg.PrepareGeneration(context.Background(), switchCand, switchCS, 6)
	if err != nil {
		t.Fatalf("PrepareGeneration harness switch error = %v", err)
	}
	_ = specSwitch.ApplyRes.Close()
	if specSwitch.State.Harness != "codex" || specSwitch.State.HarnessSessionID != "" ||
		slices.Contains(specSwitch.Args, "claude-only-123") ||
		slices.Contains(specSwitch.Args, "resume") ||
		slices.Contains(specSwitch.Args, "--last") {
		t.Errorf("harness switch did not start fresh codex session: state=%+v args=%v", specSwitch.State, specSwitch.Args)
	}

	// 6. Harness switch to a seeded harness (pi) mints a fresh --session-id != oldID.
	piSwitchCS := &session.ChangeSet{Harness: "pi"}
	piCand, err := piSwitchCS.Apply(candWithID)
	if err != nil {
		t.Fatal(err)
	}
	specPi, err := capturedCfg.PrepareGeneration(context.Background(), piCand, piSwitchCS, 7)
	if err != nil {
		t.Fatalf("PrepareGeneration pi harness switch error = %v", err)
	}
	_ = specPi.ApplyRes.Close()
	if specPi.State.Harness != "pi" || specPi.State.HarnessSessionID == "" || specPi.State.HarnessSessionID == "claude-only-123" {
		t.Errorf("pi harness switch did not mint fresh HarnessSessionID: state=%+v", specPi.State)
	}
	if !slices.Contains(specPi.Args, "--session-id") || !slices.Contains(specPi.Args, specPi.State.HarnessSessionID) {
		t.Errorf("pi harness switch args missing --session-id %q: args=%v", specPi.State.HarnessSessionID, specPi.Args)
	}
	if slices.Contains(specPi.Args, "claude-only-123") || slices.Contains(specPi.Args, "--continue") {
		t.Errorf("pi harness switch leaked old/continue flags: args=%v", specPi.Args)
	}

	// 7. Same-harness restart of a dir-scanned harness (codex) with empty HarnessSessionID
	// must refuse before stopping the running child rather than silently starting fresh or
	// falling back to `resume --last`.
	codexNoID := switchCand.Clone()
	codexNoID.Harness = "codex"
	codexNoID.HarnessSessionID = ""
	if specCodexNoID, err := capturedCfg.PrepareGeneration(context.Background(), codexNoID, nil, 8); err == nil {
		_ = specCodexNoID.ApplyRes.Close()
		t.Fatalf("expected PrepareGeneration to refuse codex restart without verified conversation ID, got args=%v", specCodexNoID.Args)
	} else if !strings.Contains(err.Error(), "verified conversation ID") {
		t.Fatalf("unexpected codex restart error = %v", err)
	}

	// With a verified HarnessSessionID, codex restart resumes that exact ID.
	codexWithID := codexNoID.Clone()
	codexWithID.HarnessSessionID = "codex-verified-123"
	specCodexWithID, err := capturedCfg.PrepareGeneration(context.Background(), codexWithID, nil, 9)
	if err != nil {
		t.Fatalf("PrepareGeneration codex with session ID error = %v", err)
	}
	_ = specCodexWithID.ApplyRes.Close()
	if !slices.Contains(specCodexWithID.Args, "resume") || !slices.Contains(specCodexWithID.Args, "codex-verified-123") {
		t.Errorf("codex restart with verified ID missing resume args: args=%v", specCodexWithID.Args)
	}
	_ = time.Second
}

func TestLauncher_PrepareGeneration_PreservesDefaultCredentialsWithoutGateways(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	configDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Dir(configDir))
	cwd := t.TempDir()

	td := repoTestdataDir(t)
	keyCopy := filepath.Join(t.TempDir(), "age-key.txt")
	keyBytes, err := os.ReadFile(filepath.Join(td, "age-key.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyCopy, keyBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOPS_AGE_KEY_FILE", keyCopy)

	secretsDir := filepath.Join(configDir, "secrets")
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	encData, err := os.ReadFile(filepath.Join(td, "test-secrets.enc.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretsDir, "work.enc.yaml"), encData, 0o600); err != nil {
		t.Fatal(err)
	}

	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
    sandbox: false
    credentials:
      work_tok:
        backend: age
        store: work
        key: context7_token
        env: [WORK_TOK]
        agents: [claude]
    default_credentials: [work_tok]
default_profile: work
`)

	var capturedCfg sessionhost.Config
	l := &Launcher{
		ConfigDir:   configDir,
		LookPath:    func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		Interactive: true,
		TrustStore:  trust.NewStore(filepath.Join(t.TempDir(), "trust")),
		SessionHostRunner: func(cfg sessionhost.Config) error {
			capturedCfg = cfg
			return nil
		},
	}
	if err := l.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if capturedCfg.Initial != nil {
		_ = capturedCfg.Initial.ApplyRes.Close()
	}
	if err := os.MkdirAll(capturedCfg.RuntimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if capturedCfg.Initial.State.Gateway != "" {
		t.Fatalf("Gen 1 State.Gateway = %q, want empty when profile has no gateways", capturedCfg.Initial.State.Gateway)
	}
	if val, ok := envValue(capturedCfg.Initial.Env, "WORK_TOK"); !ok || val == "" {
		t.Fatalf("Gen 1 missing WORK_TOK from default_credentials: (%q, %v)", val, ok)
	}

	// Gen 2 restart must keep resolving default_credentials and fail when age key is removed.
	if err := os.Remove(keyCopy); err != nil {
		t.Fatal(err)
	}
	cs := &session.ChangeSet{WithCaps: []string{"k8s"}}
	cand, err := cs.Apply(capturedCfg.Initial.State)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := capturedCfg.PrepareGeneration(context.Background(), cand, cs, 2); err == nil {
		t.Fatal("expected Gen 2 PrepareGeneration to fail when SOPS_AGE_KEY_FILE is missing")
	}
}

func TestLauncher_BuildKeptCLIArgs_UsesGatewayNotCredential(t *testing.T) {
	l := &Launcher{
		Profile:        "work",
		Credentials:    []string{"corp"},
		CredentialsSet: true,
		Auth:           AuthAPI,
	}
	got := l.buildKeptCLIArgs("claude", []string{"k8s"}, nil, false)
	if slices.Contains(got, "--credential") {
		t.Fatalf("buildKeptCLIArgs emitted nonexistent --credential: %v", got)
	}
	idx := slices.Index(got, "--gateway")
	if idx < 0 || idx+1 >= len(got) || got[idx+1] != "corp" {
		t.Fatalf("buildKeptCLIArgs = %v, want --gateway corp", got)
	}

	lEmpty := &Launcher{CredentialsSet: true}
	gotEmpty := lEmpty.buildKeptCLIArgs("", nil, nil, false)
	if idx := slices.Index(gotEmpty, "--gateway"); idx < 0 || idx+1 >= len(gotEmpty) || gotEmpty[idx+1] != "" {
		t.Fatalf("buildKeptCLIArgs empty flag = %v, want --gateway \"\"", gotEmpty)
	}
}

func TestLauncher_GatewayChoiceNone_PreservesDefaultCredentialsOnRestartAndResume(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	configDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Dir(configDir))
	cwd := t.TempDir()

	td := repoTestdataDir(t)
	keyCopy := filepath.Join(t.TempDir(), "age-key.txt")
	keyBytes, err := os.ReadFile(filepath.Join(td, "age-key.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyCopy, keyBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOPS_AGE_KEY_FILE", keyCopy)

	secretsDir := filepath.Join(configDir, "secrets")
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	encData, err := os.ReadFile(filepath.Join(td, "test-secrets.enc.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretsDir, "work.enc.yaml"), encData, 0o600); err != nil {
		t.Fatal(err)
	}

	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
    sandbox: false
    gateways:
      corp:
        url: https://gw.example
        store: work
        key: anthropic_api_key
        harnesses: [claude]
    gateway_choice:
      claude: none
    credentials:
      plain_tok:
        backend: age
        store: work
        key: context7_token
        env: [PLAIN_TOK]
        agents: [claude]
    default_credentials: [plain_tok]
default_profile: work
`)

	store := session.NewStore(filepath.Join(home, "state", "aide", "sessions"))

	var capturedCfg sessionhost.Config
	l := &Launcher{
		ConfigDir:    configDir,
		LookPath:     func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		Interactive:  true,
		SessionStore: store,
		TrustStore:   trust.NewStore(filepath.Join(t.TempDir(), "trust")),
		SessionHostRunner: func(cfg sessionhost.Config) error {
			capturedCfg = cfg
			return nil
		},
	}
	if err := l.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Gen 1 Launch() error = %v", err)
	}
	if capturedCfg.Initial != nil {
		_ = capturedCfg.Initial.ApplyRes.Close()
	}
	if err := os.MkdirAll(capturedCfg.RuntimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if capturedCfg.Initial.State.Gateway != "none" {
		t.Fatalf("Gen 1 State.Gateway = %q, want none", capturedCfg.Initial.State.Gateway)
	}
	wantTok, ok := envValue(capturedCfg.Initial.Env, "PLAIN_TOK")
	if !ok || wantTok == "" {
		t.Fatalf("Gen 1 missing PLAIN_TOK from default_credentials: (%q, %v)", wantTok, ok)
	}

	// 1. Gen 2 hot restart via PrepareGeneration must preserve PLAIN_TOK.
	cs := &session.ChangeSet{WithCaps: []string{"k8s"}}
	cand, err := cs.Apply(capturedCfg.Initial.State)
	if err != nil {
		t.Fatal(err)
	}
	spec2, err := capturedCfg.PrepareGeneration(context.Background(), cand, cs, 2)
	if err != nil {
		t.Fatalf("Gen 2 PrepareGeneration error = %v", err)
	}
	_ = spec2.ApplyRes.Close()
	if gotTok, ok := envValue(spec2.Env, "PLAIN_TOK"); !ok || gotTok != wantTok {
		t.Errorf("Gen 2 PLAIN_TOK = (%q, %v), want %q", gotTok, ok, wantTok)
	}

	// 2. Resuming via aide --resume <uuid> must also preserve PLAIN_TOK.
	if err := store.Save(capturedCfg.Initial.State); err != nil {
		t.Fatal(err)
	}
	var resumedCfg sessionhost.Config
	lResume := &Launcher{
		ConfigDir:    configDir,
		LookPath:     func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		Interactive:  true,
		Resume:       capturedCfg.Initial.State.AideSessionID,
		ResumeSet:    true,
		SessionStore: store,
		TrustStore:   trust.NewStore(filepath.Join(t.TempDir(), "trust")),
		SessionHostRunner: func(cfg sessionhost.Config) error {
			resumedCfg = cfg
			return nil
		},
	}
	if err := lResume.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Resume Launch() error = %v", err)
	}
	if resumedCfg.Initial != nil {
		_ = resumedCfg.Initial.ApplyRes.Close()
	}
	if gotTok, ok := envValue(resumedCfg.Initial.Env, "PLAIN_TOK"); !ok || gotTok != wantTok {
		t.Errorf("Resumed PLAIN_TOK = (%q, %v), want %q", gotTok, ok, wantTok)
	}

	// 3. Explicit --gateway none on CLI still suppresses default_credentials in Gen 1 & Gen 2.
	var explicitCfg sessionhost.Config
	lExplicitNone := &Launcher{
		ConfigDir:      configDir,
		LookPath:       func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		Interactive:    true,
		Credentials:    []string{"none"},
		CredentialsSet: true,
		TrustStore:     trust.NewStore(filepath.Join(t.TempDir(), "trust")),
		SessionHostRunner: func(cfg sessionhost.Config) error {
			explicitCfg = cfg
			return nil
		},
	}
	if err := lExplicitNone.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Explicit --gateway none Launch() error = %v", err)
	}
	if explicitCfg.Initial != nil {
		_ = explicitCfg.Initial.ApplyRes.Close()
	}
	if _, ok := envValue(explicitCfg.Initial.Env, "PLAIN_TOK"); ok {
		t.Errorf("explicit --gateway none unexpectedly injected PLAIN_TOK in Gen 1")
	}
	specNone2, err := explicitCfg.PrepareGeneration(context.Background(), explicitCfg.Initial.State, nil, 2)
	if err != nil {
		t.Fatalf("explicit --gateway none Gen 2 error = %v", err)
	}
	_ = specNone2.ApplyRes.Close()
	if _, ok := envValue(specNone2.Env, "PLAIN_TOK"); ok {
		t.Errorf("explicit --gateway none unexpectedly injected PLAIN_TOK in Gen 2")
	}
}

func TestLauncher_PrepareGeneration_AdditiveWritableExtraWithBaseWritable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	configDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Dir(configDir))
	cwd := filepath.Join(home, "proj")
	extraW := filepath.Join(home, "extra-w")
	extraR := filepath.Join(home, "extra-r")
	extraD := filepath.Join(home, "extra-d")
	for _, d := range []string{cwd, extraW, extraR, extraD} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
    sandbox:
      network: outbound
      writable:
        - "{{ .project_root }}"
default_profile: work
`)

	var capturedCfg sessionhost.Config
	var lastPolicy sandbox.Policy
	l := &Launcher{
		ConfigDir:   configDir,
		LookPath:    func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		Interactive: true,
		TrustStore:  trust.NewStore(filepath.Join(t.TempDir(), "trust")),
		PolicyHook: func(p sandbox.Policy) {
			lastPolicy = p
		},
		SessionHostRunner: func(cfg sessionhost.Config) error {
			capturedCfg = cfg
			return nil
		},
	}
	if err := l.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if capturedCfg.Initial != nil {
		_ = capturedCfg.Initial.ApplyRes.Close()
	}
	if err := os.MkdirAll(capturedCfg.RuntimeDir, 0o700); err != nil {
		t.Fatal(err)
	}

	cs := &session.ChangeSet{
		ExtraWritable: []string{extraW},
		ExtraReadable: []string{extraR},
		ExtraDenied:   []string{extraD},
	}
	cand, err := cs.Apply(capturedCfg.Initial.State)
	if err != nil {
		t.Fatal(err)
	}
	spec2, err := capturedCfg.PrepareGeneration(context.Background(), cand, cs, 2)
	if err != nil {
		t.Fatalf("PrepareGeneration error = %v", err)
	}
	_ = spec2.ApplyRes.Close()

	resolvedCWD, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		resolvedCWD = cwd
	}
	if !slices.Contains(lastPolicy.ExtraWritable, resolvedCWD) || !slices.Contains(lastPolicy.ExtraWritable, extraW) {
		t.Errorf("ExtraWritable = %v, want both %q and %q", lastPolicy.ExtraWritable, resolvedCWD, extraW)
	}
	if !slices.Contains(lastPolicy.ExtraReadable, extraR) {
		t.Errorf("ExtraReadable = %v, want %q", lastPolicy.ExtraReadable, extraR)
	}
	if !slices.Contains(lastPolicy.ExtraDenied, extraD) {
		t.Errorf("ExtraDenied = %v, want %q", lastPolicy.ExtraDenied, extraD)
	}
}

func TestSessionhostPrepare_HelpersCoverage(t *testing.T) {
	// 1. applyChangeSetToSandboxPolicy: extra paths, guards, network, ports.
	fa := false
	sp := &config.SandboxPolicy{
		Unguard: []string{"dev-credentials", "project-secrets"},
		Network: &config.NetworkPolicy{Mode: "unrestricted", AllowPorts: []int{443}},
	}
	applyChangeSetToSandboxPolicy(sp, &session.ChangeSet{
		ExtraReadable:       []string{"/r1"},
		ExtraWritable:       []string{"/w1"},
		ExtraDenied:         []string{"/d1"},
		Unguard:             []string{"ssh"},
		Reguard:             []string{"dev-credentials"},
		UnrestrictedNetwork: &fa,
		AllowPorts:          []int{443, 8443},
	})
	if !slices.Equal(sp.ReadableExtra, []string{"/r1"}) ||
		!slices.Equal(sp.WritableExtra, []string{"/w1"}) ||
		!slices.Equal(sp.DeniedExtra, []string{"/d1"}) {
		t.Errorf("extra paths not applied: %+v", sp)
	}
	if slices.Contains(sp.Unguard, "dev-credentials") || !slices.Contains(sp.Unguard, "ssh") {
		t.Errorf("Unguard = %v", sp.Unguard)
	}
	if sp.Network.Mode != "outbound" || !slices.Equal(sp.Network.AllowPorts, []int{443, 8443}) {
		t.Errorf("Network = %+v", sp.Network)
	}

	// 2. applyChangeSetToContext: error branches + mutations.
	if err := applyChangeSetToContext(&config.Context{}, &session.ChangeSet{Variants: map[string][]string{"python": {"uv"}}}, "work", "claude"); err == nil {
		t.Error("expected error when applying Variants to profile scope")
	}
	namedCtx := config.Context{Sandbox: &config.SandboxRef{ProfileName: "strict"}}
	if err := applyChangeSetToContext(&namedCtx, &session.ChangeSet{ExtraReadable: []string{"/tmp"}}, "work", "claude"); err == nil {
		t.Error("expected error when applying sandbox mutation to named sandbox profile")
	}
	tr := true
	pctx := config.Context{
		Capabilities: []string{"go"},
		Sandbox:      &config.SandboxRef{Disabled: true},
		Env:          map[string]string{"DROP": "1"},
	}
	err := applyChangeSetToContext(&pctx, &session.ChangeSet{
		WithCaps:        []string{"k8s"},
		WithoutCaps:     []string{"go"},
		ExtraReadable:   []string{"/r"},
		AutoApprove:     &tr,
		Harness:         "codex",
		Gateway:         "corp",
		SessionEnv:      map[string]string{"KEEP": "2"},
		UnsetSessionEnv: []string{"DROP"},
	}, "work", "claude")
	if err != nil {
		t.Fatalf("applyChangeSetToContext valid failed: %v", err)
	}
	if !slices.Equal(pctx.Capabilities, []string{"k8s"}) || pctx.Sandbox.Disabled ||
		pctx.Yolo == nil || !*pctx.Yolo || pctx.Agent != "codex" ||
		pctx.GatewayChoice["codex"] != "corp" || pctx.Env["KEEP"] != "2" || pctx.Env["DROP"] != "" {
		t.Errorf("applyChangeSetToContext unexpected result: %+v", pctx)
	}

	// 3. buildFallbackInspect.
	fb := buildFallbackInspect(
		session.State{
			Profile:             "work",
			Harness:             "claude",
			Gateway:             "none",
			WithCaps:            []string{"k8s"},
			UnrestrictedNetwork: true,
			AutoApprove:         &tr,
			SessionEnv:          map[string]string{"A": "1"},
			SessionSecretRefs:   map[string]session.SecretRef{"S": {Store: "w", Key: "k"}},
		},
		&session.ChangeSet{WithCaps: []string{"aws"}},
		"hash123",
		2, 999, "passthrough", sessionctl.Meta{PID: 1}, true,
	)
	if !fb.Effective.ConfigDrift || fb.Effective.NetworkMode != "unrestricted" || !fb.Effective.AutoApprove ||
		len(fb.Effective.ActiveCaps) != 1 || fb.StagedHash != "hash123" {
		t.Errorf("buildFallbackInspect = %+v", fb)
	}

	// 4. isCandidateNonSessionLaunch.
	cfg := &config.Config{Contexts: map[string]config.Context{"work": {Agent: "claude"}}}
	if !isCandidateNonSessionLaunch(cfg, "work", "", &session.State{}, []string{"-p", "hi"}) {
		t.Error("expected -p in extraArgs to be non-session launch")
	}
	if !isCandidateNonSessionLaunch(cfg, "work", "", &session.State{}, []string{"--help"}) {
		t.Error("expected --help in extraArgs to be non-session launch")
	}
	if isCandidateNonSessionLaunch(cfg, "", "", &session.State{Profile: "work"}, []string{"--model", "sonnet"}) {
		t.Error("unexpected non-session launch for normal interactive claude args")
	}
}

func TestLauncher_MakeValidateChangeSet_NeverAllowProjectRootAndRuntimeDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	configDir := t.TempDir()
	projectRoot := t.TempDir()
	rtDir := t.TempDir()

	writeMinimalConfig(t, configDir, `
never_allow:
  - "{{ .project_root }}/topsecret"
  - "{{ .runtime_dir }}/ephemeral"
profiles:
  work:
    agent: claude
default_profile: work
`)

	l := &Launcher{ConfigDir: configDir}
	validate := l.makeValidateChangeSet(projectRoot, home, projectRoot, rtDir)

	if err := validate(context.Background(), "work", session.ChangeSet{
		ExtraWritable: []string{filepath.Join(projectRoot, "topsecret")},
	}); err == nil {
		t.Fatal("expected ValidateChangeSet to reject {{ .project_root }}/topsecret")
	}
	if err := validate(context.Background(), "work", session.ChangeSet{
		ExtraReadable: []string{filepath.Join(rtDir, "ephemeral", "sub")},
	}); err == nil {
		t.Fatal("expected ValidateChangeSet to reject {{ .runtime_dir }}/ephemeral/sub")
	}
	if err := validate(context.Background(), "work", session.ChangeSet{
		ExtraWritable: []string{filepath.Join(projectRoot, "allowed")},
	}); err != nil {
		t.Fatalf("ValidateChangeSet rejected allowed project subpath: %v", err)
	}
}

func TestLauncher_PrepareGeneration_RecoversDeletedRuntimeAndProfileDirs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	configDir := t.TempDir()
	projectRoot := t.TempDir()

	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
default_profile: work
`)

	rtDir := filepath.Join(t.TempDir(), "aide-rt-deleted")
	sbDir := filepath.Join(t.TempDir(), "aide-sb-deleted")

	l := &Launcher{
		ConfigDir: configDir,
		LookPath:  func(string) (string, error) { return "/bin/echo", nil },
	}
	prep := l.makePrepareGeneration(projectRoot, home, projectRoot, rtDir, sbDir, false, "work", "", "claude", nil, nil, nil)
	spec, err := prep(context.Background(), session.State{
		AideSessionID: "43dc4423-5186-4289-a898-d873ae5040ef",
		Profile:       "work",
		Harness:       "claude",
	}, nil, 2)
	if err != nil {
		t.Fatalf("PrepareGeneration failed when runtime/profile dirs were deleted: %v", err)
	}
	defer func() { _ = spec.ApplyRes.Close() }()

	if _, err := os.Stat(rtDir); err != nil {
		t.Errorf("expected rtDir to be recreated: %v", err)
	}
	if _, err := os.Stat(sbDir); err != nil {
		t.Errorf("expected sbDir to be recreated: %v", err)
	}
}

func TestLauncher_WiresSessionHostUsageBackgroundTask(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	configDir := t.TempDir()
	cwd := t.TempDir()
	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
    sandbox: false
default_profile: work
`)

	var capturedCfg sessionhost.Config
	l := &Launcher{
		ConfigDir:    configDir,
		LookPath:     func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		Interactive:  true,
		SessionStore: session.NewStore(filepath.Join(home, "state", "aide", "sessions")),
		TrustStore:   trust.NewStore(filepath.Join(t.TempDir(), "trust")),
		SessionHostRunner: func(cfg sessionhost.Config) error {
			capturedCfg = cfg
			return nil
		},
	}
	if err := l.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if capturedCfg.BackgroundTask == nil {
		t.Fatal("expected Launcher.Launch to wire sessionhost.Config.BackgroundTask")
	}
}

func TestLauncher_DiskProfileAgentEditResolvesNewHarnessAndSwitch(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	configDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Dir(configDir))
	cwd := t.TempDir()

	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
    sandbox: false
    gateways:
      claude-gw:
        url: http://127.0.0.1:18081
        requires_token: false
        harnesses: [claude]
      codex-gw:
        url: http://127.0.0.1:18082
        requires_token: false
        harnesses: [codex]
    gateway_choice:
      claude: claude-gw
      codex: codex-gw
default_profile: work
`)

	// 1. Launch without --agent (origAgentOverride == "").
	var capturedCfg sessionhost.Config
	l := &Launcher{
		ConfigDir:   configDir,
		LookPath:    func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		Interactive: true,
		TrustStore:  trust.NewStore(filepath.Join(t.TempDir(), "trust")),
		SessionHostRunner: func(cfg sessionhost.Config) error {
			capturedCfg = cfg
			return nil
		},
	}
	if err := l.Launch(cwd, "", []string{"--model", "opus"}, false, false, nil, nil); err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if capturedCfg.Initial != nil {
		_ = capturedCfg.Initial.ApplyRes.Close()
	}
	if err := os.MkdirAll(capturedCfg.RuntimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if capturedCfg.Initial.State.Agent != "claude" || capturedCfg.Initial.State.Harness != "claude" || capturedCfg.Initial.State.Gateway != "claude-gw" {
		t.Fatalf("unexpected Gen 1 state: %+v", capturedCfg.Initial.State)
	}

	// 2. Edit profile on disk via SPA Save (agent: claude -> codex) and confirm restart (ChangeSet == nil).
	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: codex
    sandbox: false
    gateways:
      claude-gw:
        url: http://127.0.0.1:18081
        requires_token: false
        harnesses: [claude]
      codex-gw:
        url: http://127.0.0.1:18082
        requires_token: false
        harnesses: [codex]
    gateway_choice:
      claude: claude-gw
      codex: codex-gw
default_profile: work
`)

	cand := capturedCfg.Initial.State.Clone()
	cand.HarnessSessionID = "claude-sid-stale"
	spec2, err := capturedCfg.PrepareGeneration(context.Background(), cand, nil, 2)
	if err != nil {
		t.Fatalf("PrepareGeneration after disk edit error = %v", err)
	}
	defer func() { _ = spec2.ApplyRes.Close() }()

	if spec2.State.Agent != "codex" || spec2.State.Harness != "codex" {
		t.Fatalf("expected Gen 2 state agent/harness = codex, got agent=%q harness=%q", spec2.State.Agent, spec2.State.Harness)
	}
	if spec2.Binary != "/usr/local/bin/codex" {
		t.Fatalf("expected Gen 2 Binary = /usr/local/bin/codex, got %q", spec2.Binary)
	}
	if spec2.State.Gateway != "codex-gw" {
		t.Fatalf("expected Gen 2 Gateway = codex-gw, got %q", spec2.State.Gateway)
	}
	if spec2.State.HarnessSessionID != "" || slices.Contains(spec2.Args, "claude-sid-stale") || slices.Contains(spec2.Args, "resume") || slices.Contains(spec2.Args, "--model") {
		t.Fatalf("stale claude session/args leaked into codex spec: state=%+v args=%v", spec2.State, spec2.Args)
	}

	// 3. PrepareSwitch with ChangeSet == nil builds handoff and rebuilds codex spec cleanly.
	rebuilt, notice, swErr := capturedCfg.PrepareSwitch(context.Background(), sessionhost.SwitchRequest{
		PrevSpec:   capturedCfg.Initial,
		NextSpec:   spec2,
		Candidate:  cand,
		ChangeSet:  nil,
		GenNum:     2,
		VTFallback: "User: refactor auth\nAssistant: working on it",
	})
	if swErr != nil {
		t.Fatalf("PrepareSwitch after disk edit error = %v", swErr)
	}
	if rebuilt != nil {
		defer func() { _ = rebuilt.ApplyRes.Close() }()
		if rebuilt.State.Harness != "codex" || rebuilt.Binary != "/usr/local/bin/codex" {
			t.Fatalf("rebuilt spec unexpected: binary=%q state=%+v", rebuilt.Binary, rebuilt.State)
		}
		if rebuilt.HandoffFile == "" {
			t.Fatal("expected rebuilt spec to attach HandoffFile")
		}
	}
	if !strings.Contains(notice, "codex") {
		t.Fatalf("expected switch notice mentioning codex, got %q", notice)
	}

	// 4. Explicit CLI --agent override still takes precedence over profile disk agent edit.
	var flagCfg sessionhost.Config
	lFlag := &Launcher{
		ConfigDir:   configDir,
		LookPath:    func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		Interactive: true,
		TrustStore:  trust.NewStore(filepath.Join(t.TempDir(), "trust")),
		SessionHostRunner: func(cfg sessionhost.Config) error {
			flagCfg = cfg
			return nil
		},
	}
	if err := lFlag.Launch(cwd, "claude", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Launch(--agent claude) error = %v", err)
	}
	if flagCfg.Initial != nil {
		_ = flagCfg.Initial.ApplyRes.Close()
	}
	if err := os.MkdirAll(flagCfg.RuntimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	specFlag, err := flagCfg.PrepareGeneration(context.Background(), flagCfg.Initial.State, nil, 2)
	if err != nil {
		t.Fatalf("PrepareGeneration with CLI --agent error = %v", err)
	}
	_ = specFlag.ApplyRes.Close()
	if specFlag.State.Harness != "claude" {
		t.Fatalf("CLI --agent claude overridden by disk edit: got harness=%q", specFlag.State.Harness)
	}
}
