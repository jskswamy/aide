package launcher

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionhost"
	"github.com/jskswamy/aide/internal/ui"
)

func hasCredential(creds []ui.CredentialInfo, name string) bool {
	return slices.ContainsFunc(creds, func(c ui.CredentialInfo) bool { return c.Name == name })
}

func TestBuildLaunchPreview_ZeroSOPSAndNoSecretFileRead(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")
	profDir := filepath.Join(cfgDir, "profiles")
	secretsDir := filepath.Join(cfgDir, "secrets")
	for _, d := range []string{cfgDir, profDir, secretsDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// Poison secret file: invalid YAML and mode 0000 (on non-root Unix) so any
	// read or SOPS decryption attempt fails or produces keys.
	secretFile := filepath.Join(secretsDir, "corp.enc.yaml")
	if err := os.WriteFile(secretFile, []byte("API_KEY: ENC[AES256_GCM,data:deadbeef]\nsops:\n  version: 3\n"), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(secretFile, 0o600) })

	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(
		"default_profile: work\n"+
			"agents:\n"+
			"  claude:\n"+
			"    binary: claude\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profDir, "work.yaml"), []byte(
		"agent: claude\n"+
			"secret: corp\n"+
			"capabilities:\n"+
			"  - docker\n"+
			"gateways:\n"+
			"  corp-gw:\n"+
			"    url: https://gw.example.com/v1\n"+
			"    api: anthropic-messages\n"+
			"    store: corp\n"+
			"    key: API_KEY\n"+
			"    agents: [claude]\n"+
			"gateway_choice:\n"+
			"  claude: corp-gw\n"+
			"env:\n"+
			"  FOO: bar\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}

	// Even if a test runs with a readable secret file (e.g. root), BuildLaunchPreview
	// must NOT call secrets.KeyNames or decrypt SOPS.
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("SOPS_AGE_KEY", "INVALID-KEY-MUST-NOT-BE-USED")

	l := &Launcher{
		ConfigDir: cfgDir,
		LookPath:  func(name string) (string, error) { return "/usr/bin/" + name, nil },
	}
	snap, err := l.BuildLaunchPreview(proj, "")
	if err != nil {
		t.Fatalf("BuildLaunchPreview error: %v", err)
	}
	if snap.Profile != "work" {
		t.Fatalf("Profile = %q, want work", snap.Profile)
	}
	if snap.Harness != "claude" {
		t.Fatalf("Harness = %q, want claude", snap.Harness)
	}
	if snap.SecretStore != "corp" {
		t.Fatalf("SecretStore = %q, want corp", snap.SecretStore)
	}
	if snap.SecretKeyCount != 0 || len(snap.SecretKeys) != 0 {
		t.Fatalf("expected zero secret-store reads (SecretKeyCount=0, SecretKeys=nil), got count=%d keys=%v", snap.SecretKeyCount, snap.SecretKeys)
	}
	if !hasCredential(snap.Credentials, "corp-gw") {
		t.Fatalf("Credentials = %+v, want corp-gw", snap.Credentials)
	}
	if snap.AuthMode == "" {
		t.Fatalf("expected non-empty AuthMode for gateway preview")
	}
	if snap.SandboxDisabled {
		t.Fatalf("expected SandboxDisabled=false by default")
	}
	foundCap := false
	for _, c := range snap.Capabilities {
		if c.Name == "docker" {
			foundCap = true
			break
		}
	}
	if !foundCap {
		t.Fatalf("expected docker capability in snapshot, got %+v", snap.Capabilities)
	}
}

func TestBuildLaunchPreview_SwitchTargetHarness(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")
	profDir := filepath.Join(cfgDir, "profiles")
	for _, d := range []string{cfgDir, profDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profDir, "default.yaml"), []byte(
		"agent: claude\n"+
			"gateways:\n"+
			"  anthropic-gw:\n"+
			"    url: https://anthropic.example.com\n"+
			"    api: anthropic-messages\n"+
			"    no_auth: true\n"+
			"    agents: [claude]\n"+
			"  openai-gw:\n"+
			"    url: https://openai.example.com/v1\n"+
			"    api: openai-responses\n"+
			"    no_auth: true\n"+
			"    agents: [codex]\n"+
			"gateway_choice:\n"+
			"  claude: anthropic-gw\n"+
			"  codex: openai-gw\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))

	l := &Launcher{
		ConfigDir: cfgDir,
		LookPath:  func(name string) (string, error) { return "/usr/bin/" + name, nil },
	}

	for _, target := range []string{"claude", "pi", "opencode", "codex", "omp", "agy"} {
		t.Run(target, func(t *testing.T) {
			snap, err := l.BuildLaunchPreview(proj, target)
			if err != nil {
				t.Fatalf("BuildLaunchPreview(%s) error: %v", target, err)
			}
			if snap.Harness != target {
				t.Fatalf("snap.Harness = %q, want %q", snap.Harness, target)
			}
			switch target {
			case "claude":
				if snap.AuthMode == "" || !hasCredential(snap.Credentials, "anthropic-gw") || hasCredential(snap.Credentials, "openai-gw") {
					t.Fatalf("claude preview bad gateway summary: auth=%q creds=%+v", snap.AuthMode, snap.Credentials)
				}
			case "codex":
				if snap.AuthMode == "" || !hasCredential(snap.Credentials, "openai-gw") || hasCredential(snap.Credentials, "anthropic-gw") {
					t.Fatalf("codex preview bad gateway summary: auth=%q creds=%+v", snap.AuthMode, snap.Credentials)
				}
			}
		})
	}
}

func TestBuildLaunchPreview_IncompatibleGatewayFlagRecordsError(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")
	profDir := filepath.Join(cfgDir, "profiles")
	for _, d := range []string{cfgDir, profDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profDir, "default.yaml"), []byte(
		"agent: claude\n"+
			"gateways:\n"+
			"  anthropic-only:\n"+
			"    url: https://anthropic.example.com\n"+
			"    api: anthropic-messages\n"+
			"    no_auth: true\n"+
			"    agents: [claude]\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))

	l := &Launcher{
		ConfigDir:      cfgDir,
		Credentials:    []string{"anthropic-only"},
		CredentialsSet: true,
		LookPath:       func(name string) (string, error) { return "/usr/bin/" + name, nil },
	}
	snap, err := l.BuildLaunchPreview(proj, "codex")
	if err != nil {
		t.Fatalf("BuildLaunchPreview should record CredentialError rather than fail: %v", err)
	}
	if snap.CredentialError == "" {
		t.Fatalf("expected non-empty CredentialError for incompatible gateway flag")
	}
	if len(snap.PostureAlerts) == 0 {
		t.Fatalf("expected posture alert for CredentialError")
	}
}

func setupStandaloneHandoffFixture(t *testing.T, sandboxYAML, secretVal string) (home, proj, cfgDir, binDir string) {
	t.Helper()
	home = t.TempDir()
	proj = t.TempDir()
	cfgDir = filepath.Join(home, ".config", "aide")
	profDir := filepath.Join(cfgDir, "profiles")
	binDir = t.TempDir()
	claudeProj := filepath.Join(home, ".claude", "projects", "testproj")
	for _, d := range []string{cfgDir, profDir, binDir, claudeProj} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"claude", "pi", "codex"} {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	transcriptLine := fmt.Sprintf(
		"{\"type\":\"user\",\"message\":{\"role\":\"user\",\"content\":\"fix auth with token %s\"}}\n"+
			"{\"type\":\"assistant\",\"message\":{\"role\":\"assistant\",\"content\":\"Sure, checking auth middleware.\"}}\n",
		secretVal,
	)
	if err := os.WriteFile(filepath.Join(claudeProj, "claude-src-42.jsonl"), []byte(transcriptLine), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profDir, "default.yaml"), []byte(
		"agent: claude\n"+
			"env:\n"+
			"  TEST_SECRET_TOKEN: "+secretVal+"\n"+
			sandboxYAML,
	), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return home, proj, cfgDir, binDir
}

func TestStandaloneHandoff_BuildsScrubbedFileAndSeedsHandoffMem(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix sandbox test")
	}
	const secretVal = "sk-live-super-secret-handoff-99999"
	_, proj, cfgDir, _ := setupStandaloneHandoffFixture(t, "sandbox: false\n", secretVal)

	var gotCfg sessionhost.Config
	var gotContent string
	var restartSpec *sessionhost.GenerationSpec
	l := &Launcher{
		ConfigDir:   cfgDir,
		Interactive: true,
		HandoffSource: &HandoffSource{
			Harness:   "claude",
			SessionID: "claude-src-42",
			Workspace: proj,
		},
		SessionHostRunner: func(cfg sessionhost.Config) error {
			gotCfg = cfg
			if cfg.Initial != nil && cfg.Initial.HandoffFile != "" {
				raw, err := os.ReadFile(cfg.Initial.HandoffFile)
				if err != nil {
					return err
				}
				gotContent = string(raw)
			}
			// Simulate a mid-session permission restart on the same passive harness (claude).
			var perr error
			restartSpec, perr = cfg.PrepareGeneration(context.Background(), cfg.Initial.State, &session.ChangeSet{
				ExtraReadable: []string{filepath.Join(proj, "docs")},
			}, 2)
			return perr
		},
	}

	if err := l.Launch(proj, "claude", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Launch with HandoffSource error: %v", err)
	}
	if gotCfg.Initial == nil || gotCfg.Initial.HandoffFile == "" {
		t.Fatalf("expected Initial.HandoffFile set, got %+v", gotCfg.Initial)
	}
	if !strings.Contains(strings.Join(gotCfg.Initial.Args, " "), "--append-system-prompt-file") {
		t.Fatalf("expected claude handoff arg in Initial.Args, got %v", gotCfg.Initial.Args)
	}
	if strings.Contains(gotContent, secretVal) {
		t.Fatalf("handoff file leaked active secret:\n%s", gotContent)
	}
	if !strings.Contains(gotContent, "checking auth middleware") {
		t.Fatalf("handoff file missing transcript body:\n%s", gotContent)
	}
	if restartSpec == nil || restartSpec.HandoffFile == "" {
		t.Fatalf("expected seeded handoffMem to re-attach handoff file on passive same-harness restart")
	}
	_ = restartSpec.ApplyRes.Close()
}

func TestStandaloneHandoff_RuntimeDirDenied(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix sandbox test")
	}
	rtParent := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", rtParent)
	_, proj, cfgDir, _ := setupStandaloneHandoffFixture(
		t,
		"sandbox:\n  denied:\n    - "+rtParent+"\n",
		"sk-live-secret-denied-check-12345",
	)

	var execCalled bool
	l := &Launcher{
		ConfigDir:   cfgDir,
		Interactive: false,
		HandoffSource: &HandoffSource{
			Harness:   "claude",
			SessionID: "claude-src-42",
			Workspace: proj,
		},
		SessionHostRunner: func(sessionhost.Config) error {
			execCalled = true
			return nil
		},
		Execer: execFunc(func(string, []string, []string) error {
			execCalled = true
			return nil
		}),
	}
	err := l.Launch(proj, "claude", nil, false, false, nil, nil)
	if err == nil {
		t.Fatalf("expected error when runtime dir is denied for standalone handoff")
	}
	if !strings.Contains(err.Error(), "runtime dir") {
		t.Fatalf("expected runtime dir denied error, got: %v", err)
	}
	if execCalled {
		t.Fatalf("target harness must not be launched when runtime dir is denied")
	}
}

func TestStandaloneHandoff_RelaunchTargetErrorPreservesNoYoloAndClearsHandoffSource(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix sandbox test")
	}
	_, proj1, cfgDir, _ := setupStandaloneHandoffFixture(t, "sandbox: false\n", "sk-live-relaunch-secret-12345")
	proj2 := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	origHS := &HandoffSource{
		Harness:   "claude",
		SessionID: "claude-src-42",
		Workspace: proj1,
	}
	l := &Launcher{
		ConfigDir:     cfgDir,
		Interactive:   true,
		NoYolo:        true,
		HandoffSource: origHS,
	}
	var errBuf bytes.Buffer
	l.Stderr = &errBuf

	var iter int
	var iter2NoYolo bool
	var iter2Handoff string
	l.SessionHostRunner = func(cfg sessionhost.Config) error {
		iter++
		if iter == 1 {
			if cfg.Initial.HandoffFile == "" {
				return fmt.Errorf("iteration 1 missing initial HandoffFile")
			}
			return &sessionhost.RelaunchTargetError{
				Target: sessionhost.RelaunchTarget{
					TargetCWD:        proj2,
					Profile:          config.DefaultProfileName,
					Harness:          "claude",
					HarnessSessionID: "sess-relaunch-2",
				},
			}
		}
		iter2NoYolo = l.NoYolo
		iter2Handoff = cfg.Initial.HandoffFile
		if l.HandoffSource != nil {
			return fmt.Errorf("iteration 2 must clear l.HandoffSource, got %+v", l.HandoffSource)
		}
		return nil
	}

	if err := l.Launch(proj1, "claude", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Launch relaunch loop error: %v", err)
	}
	if iter != 2 {
		t.Fatalf("iterations = %d, want 2", iter)
	}
	if !iter2NoYolo {
		t.Fatalf("expected l.NoYolo=true preserved across RelaunchTargetError iteration")
	}
	if iter2Handoff != "" {
		t.Fatalf("expected iteration 2 HandoffFile empty after clearing HandoffSource, got %q", iter2Handoff)
	}
	if l.HandoffSource != origHS || !l.NoYolo {
		t.Fatalf("expected Launcher fields restored in defer: hs=%+v noYolo=%v", l.HandoffSource, l.NoYolo)
	}
}

type execFunc func(binary string, args []string, env []string) error

func (f execFunc) Exec(binary string, args []string, env []string) error {
	return f(binary, args, env)
}

func TestBuildLaunchPreview_IncludesCustomGuardsWithoutGlobalRegistration(t *testing.T) {
	t.Cleanup(func() { _ = guards.SetCustomGuards(nil) })
	if err := guards.SetCustomGuards(nil); err != nil {
		t.Fatal(err)
	}

	home := t.TempDir()
	proj := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")
	profDir := filepath.Join(cfgDir, "profiles")
	if err := os.MkdirAll(profDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{
		filepath.Join(home, ".config", "audit"),
		filepath.Join(home, ".config", "team-vault"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(
		"default_profile: work\n"+
			"agents:\n"+
			"  claude:\n"+
			"    binary: claude\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "sandbox.yaml"), []byte(
		"custom_guards:\n"+
			"  audit-logs:\n"+
			"    type: default\n"+
			"    paths: [\"~/.config/audit\"]\n"+
			"  team-vault:\n"+
			"    type: opt-in\n"+
			"    paths: [\"~/.config/team-vault\"]\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profDir, "work.yaml"), []byte(
		"agent: claude\n"+
			"sandbox:\n"+
			"  guards_extra: [team-vault]\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))

	l := &Launcher{
		ConfigDir: cfgDir,
		LookPath:  func(name string) (string, error) { return "/usr/bin/" + name, nil },
	}
	snap, err := l.BuildLaunchPreview(proj, "")
	if err != nil {
		t.Fatalf("BuildLaunchPreview error: %v", err)
	}
	if snap.PolicyLoadErr != "" || snap.SandboxResolveErr != "" {
		t.Fatalf("unexpected sandbox/policy error: policy=%q resolve=%q", snap.PolicyLoadErr, snap.SandboxResolveErr)
	}
	for _, notice := range snap.PreLaunchNotices {
		if strings.Contains(strings.ToLower(notice), "unknown guard") {
			t.Fatalf("unexpected unknown-guard warning in PreLaunchNotices: %v", snap.PreLaunchNotices)
		}
	}
	hasGuard := func(name string) bool {
		return slices.ContainsFunc(snap.ActiveGuards, func(g ui.GuardDisplay) bool { return g.Name == name })
	}
	if !hasGuard("audit-logs") {
		t.Fatalf("expected default custom guard 'audit-logs' in ActiveGuards, got %+v", snap.ActiveGuards)
	}
	if !hasGuard("team-vault") {
		t.Fatalf("expected guards_extra custom guard 'team-vault' in ActiveGuards, got %+v", snap.ActiveGuards)
	}
}
