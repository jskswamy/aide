package launcher

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"go.uber.org/mock/gomock"

	"github.com/jskswamy/aide/internal/launcher/mocks"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionhost"
)

func TestLauncher_SessionCreatedAndInjected(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	configDir := t.TempDir()
	cwd := t.TempDir()
	store := session.NewStore(t.TempDir())

	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
default_profile: work
`)

	ctrl := gomock.NewController(t)
	var capturedArgs, capturedEnv []string
	var capturedBin string
	mockExec := mocks.NewMockExecer(ctrl)
	mockExec.EXPECT().
		Exec(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(bin string, args []string, env []string) error {
			capturedBin = bin
			capturedArgs = args
			capturedEnv = env
			return nil
		})

	l := &Launcher{
		Execer:       mockExec,
		ConfigDir:    configDir,
		LookPath:     func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		SessionStore: store,
	}

	if err := l.Launch(cwd, "", []string{"--model", "opus", "initial prompt"}, false, false, nil, nil); err != nil {
		t.Fatalf("Launch() error = %v", err)
	}

	_, innerArgs := unwrapSandbox(t, capturedBin, capturedArgs)
	if !slices.Contains(innerArgs, "--session-id") {
		t.Errorf("expected --session-id seed arg in %v", innerArgs)
	}

	aideSID, ok := envValue(capturedEnv, "AIDE_SESSION_ID")
	if !ok || session.ValidateSessionID(aideSID) != nil {
		t.Fatalf("invalid AIDE_SESSION_ID = %q (ok=%v)", aideSID, ok)
	}
	rtDir, ok := envValue(capturedEnv, "AIDE_RUNTIME_DIR")
	if !ok || rtDir == "" {
		t.Fatalf("missing AIDE_RUNTIME_DIR in child env")
	}

	st, err := store.Load(aideSID)
	if err != nil {
		t.Fatalf("store.Load(%s) error = %v", aideSID, err)
	}
	if st.Harness != "claude" || st.Profile != "work" || st.HarnessSessionID == "" {
		t.Errorf("unexpected saved state: %+v", st)
	}
	if !slices.Equal(st.UserArgs, []string{"--model", "opus"}) {
		t.Errorf("saved UserArgs = %v, want [--model opus]", st.UserArgs)
	}
}

func TestLauncher_ResumeRestoresOverridesAndSecrets(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	configDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Dir(configDir))
	cwd := t.TempDir()
	extraReadDir := t.TempDir()
	store := session.NewStore(t.TempDir())

	// Copy test encrypted SOPS store into configDir/secrets/work.enc.yaml.
	td := repoTestdataDir(t)
	keyFile := filepath.Join(td, "age-key.txt")
	encFile := filepath.Join(td, "test-secrets.enc.yaml")
	secretsDir := filepath.Join(configDir, "secrets")
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	encData, err := os.ReadFile(encFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretsDir, "work.enc.yaml"), encData, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOPS_AGE_KEY_FILE", keyFile)

	writeMinimalConfig(t, configDir, `
profiles:
  default:
    agent: pi
  work:
    agent: claude
    gateways:
      corp:
        url: https://gw.example
        store: work
        key: anthropic_api_key
        agents: [claude, pi]
default_profile: default
`)

	b := true
	saved, err := session.NewState(time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	saved.CWD = cwd
	saved.ProjectRoot = cwd
	saved.Profile = "work"
	saved.Harness = "claude"
	saved.HarnessSessionID = "claude-sess-orig"
	saved.WithCaps = []string{"k8s"}
	saved.ExtraReadable = []string{extraReadDir}
	saved.AutoApprove = &b
	saved.Gateway = "corp"
	saved.SessionEnv = map[string]string{"MY_FLAG": "yes"}
	saved.SessionSecretRefs = map[string]session.SecretRef{"CONTEXT7_TOKEN": {Store: "work", Key: "context7_token"}}
	saved.UserArgs = []string{"--model", "opus", "old prompt"}
	if err := store.Save(saved); err != nil {
		t.Fatal(err)
	}

	ctrl := gomock.NewController(t)
	var capturedBin string
	var capturedArgs, capturedEnv []string
	var capturedPolicy sandbox.Policy
	mockExec := mocks.NewMockExecer(ctrl)
	mockExec.EXPECT().
		Exec(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(bin string, args []string, env []string) error {
			capturedBin = bin
			capturedArgs = args
			capturedEnv = env
			return nil
		})

	l := &Launcher{
		Execer:       mockExec,
		ConfigDir:    configDir,
		LookPath:     func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		SessionStore: store,
		Resume:       saved.AideSessionID,
		ResumeSet:    true,
		PolicyHook:   func(p sandbox.Policy) { capturedPolicy = p },
	}

	if err := l.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Launch(--resume) error = %v", err)
	}

	_, innerArgs := unwrapSandbox(t, capturedBin, capturedArgs)
	// Must include yolo (--dangerously-skip-permissions), kept --model opus, and --resume claude-sess-orig.
	if !slices.Contains(innerArgs, "--dangerously-skip-permissions") {
		t.Errorf("expected yolo flag restored, got %v", innerArgs)
	}
	if !slices.Contains(innerArgs, "--resume") || !slices.Contains(innerArgs, "claude-sess-orig") {
		t.Errorf("expected --resume claude-sess-orig, got %v", innerArgs)
	}
	if slices.Contains(innerArgs, "old prompt") {
		t.Errorf("positional prompt should have been stripped: %v", innerArgs)
	}

	if got, _ := envValue(capturedEnv, "MY_FLAG"); got != "yes" {
		t.Errorf("MY_FLAG = %q, want yes", got)
	}
	tokVal, tokOK := envValue(capturedEnv, "CONTEXT7_TOKEN")
	if !tokOK || tokVal == "" || contains(tokVal, "ENC[") {
		t.Errorf("CONTEXT7_TOKEN = %q (ok=%v), want decrypted secret", tokVal, tokOK)
	}
	if !slices.Contains(capturedPolicy.ExtraReadable, extraReadDir) {
		t.Errorf("Policy.ExtraReadable %v missing restored %q", capturedPolicy.ExtraReadable, extraReadDir)
	}

	// On-disk session file must still never contain plaintext secret value.
	p, _ := store.Path(saved.AideSessionID)
	rawBytes, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(rawBytes) == 0 || contains(string(rawBytes), tokVal) {
		t.Fatal("session file on disk is empty or leaked plaintext secret")
	}
}

func TestLauncher_ResumeHarnessSwitchClearsHarnessSessionID(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	configDir := t.TempDir()
	cwd := t.TempDir()
	store := session.NewStore(t.TempDir())

	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
default_profile: work
`)

	saved, err := session.NewState(time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	saved.CWD = cwd
	saved.ProjectRoot = cwd
	saved.Profile = "work"
	saved.Harness = "claude"
	saved.HarnessSessionID = "claude-only-id"
	if err := store.Save(saved); err != nil {
		t.Fatal(err)
	}

	ctrl := gomock.NewController(t)
	var capturedBin string
	var capturedArgs []string
	mockExec := mocks.NewMockExecer(ctrl)
	mockExec.EXPECT().
		Exec(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(bin string, args []string, _ []string) error {
			capturedBin = bin
			capturedArgs = args
			return nil
		})

	l := &Launcher{
		Execer:       mockExec,
		ConfigDir:    configDir,
		LookPath:     func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		SessionStore: store,
		Resume:       saved.AideSessionID,
		ResumeSet:    true,
	}

	// Switch harness from claude -> codex.
	if err := l.Launch(cwd, "codex", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	_, innerArgs := unwrapSandbox(t, capturedBin, capturedArgs)
	if slices.Contains(innerArgs, "claude-only-id") {
		t.Errorf("harness switch should not pass old claude ID to codex: %v", innerArgs)
	}
	updated, err := store.Load(saved.AideSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Harness != "codex" || updated.HarnessSessionID != "" {
		t.Errorf("updated state = %+v, want harness=codex and cleared HarnessSessionID", updated)
	}
}

func TestLauncher_SkipsSessionForManagementAndPrintArgs(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	configDir := t.TempDir()
	cwd := t.TempDir()
	store := session.NewStore(t.TempDir())

	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
default_profile: work
`)

	for _, extra := range [][]string{{"mcp", "list"}, {"-p", "hello"}, {"--help"}} {
		ctrl := gomock.NewController(t)
		var capturedArgs []string
		mockExec := mocks.NewMockExecer(ctrl)
		mockExec.EXPECT().
			Exec(gomock.Any(), gomock.Any(), gomock.Any()).
			DoAndReturn(func(_ string, args []string, _ []string) error {
				capturedArgs = args
				return nil
			})
		l := &Launcher{
			Execer:       mockExec,
			ConfigDir:    configDir,
			LookPath:     func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
			SessionStore: store,
		}
		if err := l.Launch(cwd, "", extra, false, false, nil, nil); err != nil {
			t.Fatalf("Launch(%v) error = %v", extra, err)
		}
		if slices.Contains(capturedArgs, "--session-id") {
			t.Errorf("non-session launch %v should not get --session-id: %v", extra, capturedArgs)
		}
	}

	list, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Errorf("expected 0 sessions saved for non-session launches, got %d", len(list))
	}
}

func TestLauncher_NonInteractiveDoesNotMintSessionFile(t *testing.T) {
	home := t.TempDir()
	stateHome := filepath.Join(home, "state")
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", stateHome)
	configDir := t.TempDir()
	cwd := t.TempDir()

	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
default_profile: work
`)

	ctrl := gomock.NewController(t)
	var capturedEnv []string
	mockExec := mocks.NewMockExecer(ctrl)
	mockExec.EXPECT().
		Exec(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ string, _ []string, env []string) error {
			capturedEnv = env
			return nil
		})

	l := &Launcher{
		Execer:      mockExec,
		ConfigDir:   configDir,
		LookPath:    func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		Interactive: false,
	}

	if err := l.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if sid, ok := envValue(capturedEnv, "AIDE_SESSION_ID"); ok {
		t.Errorf("non-interactive launch should not set AIDE_SESSION_ID, got %q", sid)
	}
	sessionsDir := session.DefaultSessionsDir(home)
	if _, err := os.Stat(sessionsDir); !os.IsNotExist(err) {
		t.Errorf("non-interactive launch should not create %s", sessionsDir)
	}
}

func TestLauncher_NeverAllowEnforcedOnResumeWithZeroCaps(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	configDir := t.TempDir()
	cwd := t.TempDir()
	store := session.NewStore(t.TempDir())

	forbidden := filepath.Join(home, "forbidden-secret")
	if err := os.MkdirAll(forbidden, 0o700); err != nil {
		t.Fatal(err)
	}
	forbiddenSub := filepath.Join(forbidden, "id_ed25519")
	if err := os.WriteFile(forbiddenSub, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkForbidden := filepath.Join(home, "link-secret")
	if err := os.Symlink(forbidden, linkForbidden); err != nil {
		t.Fatal(err)
	}
	allowedDir := t.TempDir()

	writeMinimalConfig(t, configDir, `
never_allow:
  - `+forbidden+`
profiles:
  work:
    agent: claude
default_profile: work
`)

	saved, err := session.NewState(time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	saved.CWD = cwd
	saved.ProjectRoot = cwd
	saved.Profile = "work"
	saved.Harness = "claude"
	saved.HarnessSessionID = "claude-sess-never"
	saved.ExtraReadable = []string{forbidden, forbiddenSub, filepath.Join(linkForbidden, "new-sub"), allowedDir}
	saved.ExtraWritable = []string{forbiddenSub, linkForbidden, allowedDir}
	if err := store.Save(saved); err != nil {
		t.Fatal(err)
	}

	ctrl := gomock.NewController(t)
	var capturedPolicy sandbox.Policy
	mockExec := mocks.NewMockExecer(ctrl)
	mockExec.EXPECT().Exec(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)

	l := &Launcher{
		Execer:       mockExec,
		ConfigDir:    configDir,
		LookPath:     func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		SessionStore: store,
		Resume:       saved.AideSessionID,
		ResumeSet:    true,
		PolicyHook:   func(p sandbox.Policy) { capturedPolicy = p },
	}

	if err := l.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Launch(--resume) error = %v", err)
	}

	if !slices.Contains(capturedPolicy.ExtraDenied, filepath.Clean(forbidden)) {
		t.Errorf("Policy.ExtraDenied %v missing never_allow %q (even with 0 active capabilities)", capturedPolicy.ExtraDenied, forbidden)
	}
	for _, blocked := range []string{forbidden, forbiddenSub, linkForbidden, filepath.Join(linkForbidden, "new-sub")} {
		if slices.Contains(capturedPolicy.ExtraReadable, blocked) {
			t.Errorf("Policy.ExtraReadable leaked never_allow path %q: %v", blocked, capturedPolicy.ExtraReadable)
		}
		if slices.Contains(capturedPolicy.ExtraWritable, blocked) {
			t.Errorf("Policy.ExtraWritable leaked never_allow path %q: %v", blocked, capturedPolicy.ExtraWritable)
		}
	}
	if !slices.Contains(capturedPolicy.ExtraReadable, allowedDir) || !slices.Contains(capturedPolicy.ExtraWritable, allowedDir) {
		t.Errorf("allowed path %q should remain in ExtraReadable=%v ExtraWritable=%v", allowedDir, capturedPolicy.ExtraReadable, capturedPolicy.ExtraWritable)
	}
}

func TestLauncher_NeverAllowConfigDirTemplateRespectsXDGConfigHome(t *testing.T) {
	home := t.TempDir()
	customXDG := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", customXDG)

	configDir := t.TempDir()
	cwd := t.TempDir()
	store := session.NewStore(t.TempDir())

	xdgSecrets := filepath.Join(customXDG, "aide", "secrets")
	if err := os.MkdirAll(xdgSecrets, 0o700); err != nil {
		t.Fatal(err)
	}
	allowedDir := t.TempDir()

	writeMinimalConfig(t, configDir, `
never_allow:
  - "{{ .config_dir }}/secrets"
profiles:
  work:
    agent: claude
default_profile: work
`)

	saved, err := session.NewState(time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	saved.CWD = cwd
	saved.ProjectRoot = cwd
	saved.Profile = "work"
	saved.Harness = "claude"
	saved.HarnessSessionID = "claude-sess-xdg"
	saved.ExtraReadable = []string{xdgSecrets, allowedDir}
	saved.ExtraWritable = []string{filepath.Join(xdgSecrets, "work.enc.yaml"), allowedDir}
	if err := store.Save(saved); err != nil {
		t.Fatal(err)
	}

	ctrl := gomock.NewController(t)
	var capturedPolicy sandbox.Policy
	mockExec := mocks.NewMockExecer(ctrl)
	mockExec.EXPECT().Exec(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)

	l := &Launcher{
		Execer:       mockExec,
		ConfigDir:    configDir,
		LookPath:     func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		SessionStore: store,
		Resume:       saved.AideSessionID,
		ResumeSet:    true,
		PolicyHook:   func(p sandbox.Policy) { capturedPolicy = p },
	}

	if err := l.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Launch(--resume) error = %v", err)
	}

	if !slices.Contains(capturedPolicy.ExtraDenied, xdgSecrets) {
		t.Errorf("ExtraDenied = %v, want %q from {{ .config_dir }}/secrets", capturedPolicy.ExtraDenied, xdgSecrets)
	}
	if slices.Contains(capturedPolicy.ExtraReadable, xdgSecrets) {
		t.Errorf("ExtraReadable leaked XDG never_allow %q: %v", xdgSecrets, capturedPolicy.ExtraReadable)
	}
	if slices.Contains(capturedPolicy.ExtraWritable, filepath.Join(xdgSecrets, "work.enc.yaml")) {
		t.Errorf("ExtraWritable leaked XDG never_allow subpath: %v", capturedPolicy.ExtraWritable)
	}
	if !slices.Contains(capturedPolicy.ExtraReadable, allowedDir) || !slices.Contains(capturedPolicy.ExtraWritable, allowedDir) {
		t.Errorf("allowed dir missing after XDG filter: R=%v W=%v", capturedPolicy.ExtraReadable, capturedPolicy.ExtraWritable)
	}
}

func TestLauncher_ResumeWithNonSessionArgsDoesNotPartiallyApplyState(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	configDir := t.TempDir()
	cwd := t.TempDir()
	store := session.NewStore(t.TempDir())

	writeMinimalConfig(t, configDir, `
profiles:
  default:
    agent: claude
  work:
    agent: codex
default_profile: default
`)

	saved, err := session.NewState(time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	saved.CWD = cwd
	saved.ProjectRoot = cwd
	saved.Profile = "work"
	saved.Harness = "codex"
	saved.HarnessSessionID = "codex-123"
	saved.UserArgs = []string{"--model", "o3"}
	if err := store.Save(saved); err != nil {
		t.Fatal(err)
	}

	ctrl := gomock.NewController(t)
	var capturedBin string
	var capturedArgs, capturedEnv []string
	mockExec := mocks.NewMockExecer(ctrl)
	mockExec.EXPECT().
		Exec(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(bin string, args []string, env []string) error {
			capturedBin = bin
			capturedArgs = args
			capturedEnv = env
			return nil
		})

	l := &Launcher{
		Execer:       mockExec,
		ConfigDir:    configDir,
		LookPath:     func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		SessionStore: store,
		Resume:       saved.AideSessionID,
		ResumeSet:    true,
	}

	if err := l.Launch(cwd, "", []string{"-p", "hello"}, false, false, nil, nil); err != nil {
		t.Fatalf("Launch() error = %v", err)
	}

	innerBin, innerArgs := unwrapSandbox(t, capturedBin, capturedArgs)
	if filepath.Base(innerBin) != "claude" {
		t.Errorf("non-session -p launch used harness %q (partially applied resumedState!), want claude", innerBin)
	}
	if slices.Contains(innerArgs, "codex-123") || slices.Contains(innerArgs, "o3") {
		t.Errorf("non-session launch leaked resumed args: %v", innerArgs)
	}
	if sid, ok := envValue(capturedEnv, "AIDE_SESSION_ID"); ok {
		t.Errorf("non-session launch unexpectedly set AIDE_SESSION_ID=%q", sid)
	}
}

func TestLaunch_CustomAgentAliasPreservedOnResumeAndHotRestart(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	configDir := filepath.Join(home, ".config", "aide")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Profile selects custom agent alias "my-claude" pointing to a custom binary.
	cfgYAML := `default_profile: custom
agents:
  my-claude:
    binary: /opt/custom/bin/claude
    harness: claude
    yolo_flag: --dangerously-skip-permissions
profiles:
  custom:
    agent: my-claude
`
	writeMinimalConfig(t, configDir, cfgYAML)

	cwd := filepath.Join(home, "proj")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	store := session.NewStore(filepath.Join(home, ".local", "state", "aide"))

	// 1. Initial launch via SessionHostRunner captures initial GenerationSpec + PrepareGeneration.
	var initialSpec *sessionhost.GenerationSpec
	var gen2Spec *sessionhost.GenerationSpec
	l := &Launcher{
		ConfigDir:    configDir,
		Interactive:  true,
		SessionStore: store,
		LookPath: func(name string) (string, error) {
			if name == "/opt/custom/bin/claude" {
				return "/opt/custom/bin/claude", nil
			}
			return "", fmt.Errorf("unexpected lookup for default binary %q", name)
		},
		SessionHostRunner: func(cfg sessionhost.Config) error {
			initialSpec = cfg.Initial
			var err error
			gen2Spec, err = cfg.PrepareGeneration(context.Background(), cfg.Initial.State, &session.ChangeSet{WithCaps: []string{"go"}}, 2)
			return err
		},
	}

	if err := l.Launch(cwd, "", []string{"--model", "opus"}, false, false, nil, nil); err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if initialSpec == nil || gen2Spec == nil {
		t.Fatal("expected both initialSpec and gen2Spec to be populated")
	}
	if initialSpec.State.Agent != "my-claude" || initialSpec.State.Harness != "claude" {
		t.Fatalf("initial state agent/harness = (%q, %q), want (my-claude, claude)", initialSpec.State.Agent, initialSpec.State.Harness)
	}
	innerGen2Bin, _ := unwrapSandbox(t, gen2Spec.Binary, gen2Spec.Args)
	if innerGen2Bin != "/opt/custom/bin/claude" {
		t.Fatalf("hot restart binary = %q, want /opt/custom/bin/claude", innerGen2Bin)
	}
	if gen2Spec.State.Agent != "my-claude" || gen2Spec.State.Harness != "claude" {
		t.Fatalf("gen2 state agent/harness = (%q, %q), want (my-claude, claude)", gen2Spec.State.Agent, gen2Spec.State.Harness)
	}

	// 2. Subsequent `aide --resume <uuid>` also uses /opt/custom/bin/claude.
	ctrl := gomock.NewController(t)
	var resumedBin string
	var resumedArgs []string
	mockExec := mocks.NewMockExecer(ctrl)
	mockExec.EXPECT().
		Exec(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(bin string, args []string, _ []string) error {
			resumedBin = bin
			resumedArgs = args
			return nil
		})

	lResume := &Launcher{
		Execer:       mockExec,
		ConfigDir:    configDir,
		SessionStore: store,
		Resume:       initialSpec.State.AideSessionID,
		ResumeSet:    true,
		LookPath: func(name string) (string, error) {
			if name == "/opt/custom/bin/claude" {
				return "/opt/custom/bin/claude", nil
			}
			return "", fmt.Errorf("unexpected lookup for default binary %q", name)
		},
	}
	if err := lResume.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Resume Launch() error = %v", err)
	}
	innerResumedBin, _ := unwrapSandbox(t, resumedBin, resumedArgs)
	if innerResumedBin != "/opt/custom/bin/claude" {
		t.Fatalf("resumed binary = %q, want /opt/custom/bin/claude", innerResumedBin)
	}
}

func TestLaunch_SecretCLIArgsExcludedFromSavedSessionAndForwardedOnResume(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	configDir := filepath.Join(home, ".config", "aide")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfgYAML := `default_profile: default
agents:
  aider:
    binary: aider
profiles:
  default:
    agent: aider
`
	writeMinimalConfig(t, configDir, cfgYAML)
	cwd := filepath.Join(home, "repo")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	sessionsDir := filepath.Join(home, ".local", "state", "aide", "sessions")
	store := session.NewStore(sessionsDir)

	ctrl := gomock.NewController(t)
	var launch1Args, launch2Args []string
	mockExec := mocks.NewMockExecer(ctrl)
	mockExec.EXPECT().
		Exec(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(bin string, args []string, _ []string) error {
			_, launch1Args = unwrapSandbox(t, bin, args)
			return nil
		})

	l := &Launcher{
		Execer:       mockExec,
		ConfigDir:    configDir,
		SessionStore: store,
		LookPath:     func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
	}
	if err := l.Launch(cwd, "aider", []string{"--model", "gpt-4o", "--openai-api-key", "sk-initial-secret"}, false, false, nil, nil); err != nil {
		t.Fatalf("initial Launch() error = %v", err)
	}
	if !slices.Contains(launch1Args, "sk-initial-secret") {
		t.Fatalf("initial launch args missing user-supplied key: %v", launch1Args)
	}

	sessions, err := store.List()
	if err != nil || len(sessions) != 1 {
		t.Fatalf("store.List() = (%d, %v), want 1 session", len(sessions), err)
	}
	rawBytes, err := os.ReadFile(filepath.Join(sessionsDir, sessions[0].AideSessionID+".json"))
	if err != nil {
		t.Fatalf("read saved session json: %v", err)
	}
	if strings.Contains(string(rawBytes), "sk-initial-secret") || strings.Contains(string(rawBytes), "--openai-api-key") {
		t.Fatalf("saved session JSON leaked plaintext API key:\n%s", string(rawBytes))
	}
	if !slices.Equal(sessions[0].UserArgs, []string{"--model", "gpt-4o"}) {
		t.Fatalf("saved UserArgs = %v, want [--model gpt-4o]", sessions[0].UserArgs)
	}

	// Resuming with a fresh --openai-api-key forwards it in memory without saving to disk.
	mockExec2 := mocks.NewMockExecer(ctrl)
	mockExec2.EXPECT().
		Exec(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(bin string, args []string, _ []string) error {
			_, launch2Args = unwrapSandbox(t, bin, args)
			return nil
		})
	l2 := &Launcher{
		Execer:       mockExec2,
		ConfigDir:    configDir,
		SessionStore: store,
		Resume:       sessions[0].AideSessionID,
		ResumeSet:    true,
		LookPath:     func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
	}
	if err := l2.Launch(cwd, "", []string{"--openai-api-key", "sk-resumed-secret"}, false, false, nil, nil); err != nil {
		t.Fatalf("resumed Launch() error = %v", err)
	}
	if !slices.Contains(launch2Args, "sk-resumed-secret") {
		t.Fatalf("resumed launch args missing re-supplied key: %v", launch2Args)
	}
	rawBytes2, err := os.ReadFile(filepath.Join(sessionsDir, sessions[0].AideSessionID+".json"))
	if err != nil {
		t.Fatalf("read saved session json after resume: %v", err)
	}
	if strings.Contains(string(rawBytes2), "sk-resumed-secret") {
		t.Fatalf("resumed session JSON leaked plaintext API key:\n%s", string(rawBytes2))
	}
}

func TestLaunch_SecretCLIArgsPreservedInMemoryOnSameHarnessHotRestartOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	configDir := filepath.Join(home, ".config", "aide")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfgYAML := `default_profile: default
agents:
  aider:
    binary: aider
  claude:
    binary: claude
profiles:
  default:
    agent: aider
`
	writeMinimalConfig(t, configDir, cfgYAML)
	cwd := filepath.Join(home, "repo")
	if err := os.MkdirAll(cwd, 0o700); err != nil {
		t.Fatal(err)
	}
	sessionsDir := filepath.Join(home, ".local", "state", "aide", "sessions")
	store := session.NewStore(sessionsDir)

	var sameHarnessSpec, crossHarnessSpec *sessionhost.GenerationSpec
	l := &Launcher{
		ConfigDir:    configDir,
		Interactive:  true,
		SessionStore: store,
		LookPath:     func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		SessionHostRunner: func(cfg sessionhost.Config) error {
			var err error
			sameHarnessSpec, err = cfg.PrepareGeneration(context.Background(), cfg.Initial.State, &session.ChangeSet{WithCaps: []string{"go"}}, 2)
			if err != nil {
				return err
			}
			switchedState := cfg.Initial.State.Clone()
			switchedState.Agent = "claude"
			switchedState.Harness = "claude"
			crossHarnessSpec, err = cfg.PrepareGeneration(context.Background(), switchedState, &session.ChangeSet{Harness: "claude"}, 3)
			return err
		},
	}

	if err := l.Launch(cwd, "aider", []string{"--model", "gpt-4o", "--openai-api-key", "sk-hot-restart-secret"}, false, false, nil, nil); err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if sameHarnessSpec == nil || crossHarnessSpec == nil {
		t.Fatal("expected both sameHarnessSpec and crossHarnessSpec")
	}

	// Disk state MUST NOT contain the API key.
	sessions, err := store.List()
	if err != nil || len(sessions) != 1 {
		t.Fatalf("store.List() = (%d, %v), want 1", len(sessions), err)
	}
	raw, err := os.ReadFile(filepath.Join(sessionsDir, sessions[0].AideSessionID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "sk-hot-restart-secret") {
		t.Fatalf("session JSON leaked secret:\n%s", string(raw))
	}

	// Same-harness hot restart MUST forward the in-memory secret flag to aider,
	// while keeping nextState.UserArgs secret-free.
	_, sameArgs := unwrapSandbox(t, sameHarnessSpec.Binary, sameHarnessSpec.Args)
	if !slices.Contains(sameArgs, "--openai-api-key") || !slices.Contains(sameArgs, "sk-hot-restart-secret") {
		t.Fatalf("same-harness hot restart dropped CLI secret args: %v", sameArgs)
	}
	if slices.Contains(sameHarnessSpec.State.UserArgs, "sk-hot-restart-secret") {
		t.Fatalf("same-harness nextState.UserArgs leaked secret: %v", sameHarnessSpec.State.UserArgs)
	}

	// Cross-harness switch MUST NOT forward aider's secret flags to claude.
	_, crossArgs := unwrapSandbox(t, crossHarnessSpec.Binary, crossHarnessSpec.Args)
	if slices.Contains(crossArgs, "--openai-api-key") || slices.Contains(crossArgs, "sk-hot-restart-secret") {
		t.Fatalf("cross-harness switch leaked prior harness secret args: %v", crossArgs)
	}
}

func TestLauncher_ResumeSavedDirScannedSessionWithoutNativeIDFailsExplicitly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cwd := t.TempDir()
	store := session.NewStore(filepath.Join(home, "sessions"))
	configDir := filepath.Join(home, ".config", "aide")
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte("default_profile: default\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	saved, err := session.NewState(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	saved.CWD = cwd
	saved.ProjectRoot = cwd
	saved.Profile = "default"
	saved.Harness = "codex"
	saved.HarnessSessionID = ""
	if err := store.Save(saved); err != nil {
		t.Fatal(err)
	}

	ctrl := gomock.NewController(t)
	mockExec := mocks.NewMockExecer(ctrl)
	// Exec MUST NOT be called when resuming a saved dir-scanned session with no captured native ID.
	l := &Launcher{
		Execer:       mockExec,
		ConfigDir:    configDir,
		LookPath:     func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		SessionStore: store,
		Resume:       saved.AideSessionID,
		ResumeSet:    true,
	}

	err = l.Launch(cwd, "", nil, false, false, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "no native conversation ID was captured") {
		t.Fatalf("Launch(--resume saved codex without native ID) error = %v, want explicit missing-ID error", err)
	}
}

func TestApplyNeverAllowToPolicy_OmitsEmptyConfigDirAndSkipsEmptyEntries(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "")

	projRoot := t.TempDir()
	keepRead := t.TempDir()
	projSecret := filepath.Join(projRoot, "secret")
	pol := &sandbox.Policy{
		ExtraReadable: []string{keepRead, projSecret},
		ExtraWritable: []string{keepRead, projSecret},
	}

	applyNeverAllowToPolicy(
		pol,
		[]string{"{{ .config_dir }}/secrets", "{{ .runtime_dir }}", "", "   ", "{{ .project_root }}/secret"},
		"",
		projRoot,
		"",
	)

	for _, bad := range []string{"/secrets", ".", "{{ .config_dir }}/secrets"} {
		if slices.Contains(pol.ExtraDenied, bad) {
			t.Errorf("ExtraDenied unexpectedly contains %q: %v", bad, pol.ExtraDenied)
		}
		if slices.Contains(pol.NeverAllow, bad) {
			t.Errorf("NeverAllow unexpectedly contains %q: %v", bad, pol.NeverAllow)
		}
	}
	if !slices.Contains(pol.ExtraDenied, projSecret) || !slices.Contains(pol.NeverAllow, projSecret) {
		t.Errorf("expected %q in ExtraDenied=%v and NeverAllow=%v", projSecret, pol.ExtraDenied, pol.NeverAllow)
	}
	if !slices.Equal(pol.ExtraReadable, []string{keepRead}) {
		t.Errorf("ExtraReadable = %v, want [%s]", pol.ExtraReadable, keepRead)
	}
	if !slices.Equal(pol.ExtraWritable, []string{keepRead}) {
		t.Errorf("ExtraWritable = %v, want [%s]", pol.ExtraWritable, keepRead)
	}
}

func TestLauncher_ResumeFailsClosedWhenSessionStoreNil(t *testing.T) {
	t.Setenv("HOME", "rel/home")
	t.Setenv("XDG_STATE_HOME", "rel/state")
	configDir := t.TempDir()
	cwd := t.TempDir()

	writeMinimalConfig(t, configDir, `
profiles:
  default:
    agent: claude
default_profile: default
`)

	ctrl := gomock.NewController(t)
	mockExec := mocks.NewMockExecer(ctrl)
	// Exec MUST NOT be called when --resume cannot resolve a session store.
	l := &Launcher{
		Execer:    mockExec,
		ConfigDir: configDir,
		LookPath:  func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		ResumeSet: true,
	}

	err := l.Launch(cwd, "", nil, false, false, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "cannot resume session") {
		t.Fatalf("Launch(--resume with nil store) error = %v, want explicit cannot resume session error", err)
	}
}

func TestApplySessionSandboxOverridesWithEnv_FiltersNeverAllowEnv(t *testing.T) {
	st := &session.State{
		ExtraEnvAllow: []string{"RUST_LOG", "CORP_SECRET", "MY_APP_*"},
	}
	got := applySessionSandboxOverridesWithEnv(nil, st, false, nil, []string{"CORP_*"}, session.PathVars{})
	if got == nil {
		t.Fatal("expected non-nil SandboxPolicy")
	}
	if !slices.Contains(got.EnvAllow, "RUST_LOG") || !slices.Contains(got.EnvAllow, "MY_APP_*") {
		t.Errorf("expected RUST_LOG and MY_APP_* in EnvAllow, got %v", got.EnvAllow)
	}
	if slices.Contains(got.EnvAllow, "CORP_SECRET") {
		t.Errorf("CORP_SECRET must be filtered by never_allow_env: %v", got.EnvAllow)
	}
}
