package launcher

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"go.uber.org/mock/gomock"

	"github.com/jskswamy/aide/internal/launcher/mocks"
)

// launchCapturingEnvAndStderr is launchCapturingEnv that also returns
// what the launch wrote to stderr.
func launchCapturingEnvAndStderr(t *testing.T, configYAML, agentOverride string) ([]string, string) {
	t.Helper()
	configDir := t.TempDir()
	cwd := t.TempDir()
	writeMinimalConfig(t, configDir, configYAML)

	ctrl := gomock.NewController(t)
	var capturedEnv []string
	mockExec := mocks.NewMockExecer(ctrl)
	mockExec.EXPECT().
		Exec(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ string, _ []string, env []string) error {
			capturedEnv = env
			return nil
		})
	var stderr bytes.Buffer
	l := &Launcher{
		Execer:    mockExec,
		ConfigDir: configDir,
		Stderr:    &stderr,
		LookPath: func(file string) (string, error) {
			return "/usr/local/bin/" + file, nil
		},
	}
	if err := l.Launch(cwd, agentOverride, nil, false, false, nil, nil); err != nil {
		t.Fatalf("Launch failed: %v", err)
	}
	return capturedEnv, stderr.String()
}

func setShellCredentials(t *testing.T) {
	t.Helper()
	for k, v := range map[string]string{
		"ANTHROPIC_API_KEY":     "sk-ant-shell",
		"OPENAI_API_KEY":        "sk-openai-shell",
		"CODEX_API_KEY":         "codex-shell",
		"SOPS_AGE_KEY":          "AGE-SECRET-KEY-SHELL",
		"SOPS_AGE_KEY_FILE":     "/shell/age.txt",
		"AWS_SECRET_ACCESS_KEY": "aws-shell",
		"AWS_PROFILE":           "prod",
		"GOOGLE_CLOUD_PROJECT":  "shell-proj",
	} {
		t.Setenv(k, v)
	}
}

func TestLauncher_ScrubsInheritedCredentials(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	setShellCredentials(t)

	env, stderr := launchCapturingEnvAndStderr(t, `
agents:
  claude:
    binary: claude
contexts:
  work:
    agent: claude
    env:
      FOO: bar
      GOOGLE_CLOUD_PROJECT: from-context
default_context: work
`, "")

	for _, k := range []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "CODEX_API_KEY", "SOPS_AGE_KEY", "SOPS_AGE_KEY_FILE", "AWS_SECRET_ACCESS_KEY", "AWS_PROFILE"} {
		if v, ok := envValue(env, k); ok {
			t.Errorf("inherited %s reached the agent: %q", k, v)
		}
	}
	if v, _ := envValue(env, "FOO"); v != "bar" {
		t.Errorf("FOO = %q, want bar", v)
	}
	if v, _ := envValue(env, "GOOGLE_CLOUD_PROJECT"); v != "from-context" {
		t.Errorf("context env GOOGLE_CLOUD_PROJECT = %q, want from-context", v)
	}
	var warnings []string
	for _, line := range strings.Split(stderr, "\n") {
		if strings.Contains(line, "warning") {
			warnings = append(warnings, line)
		}
	}
	warned := strings.Join(warnings, "\n")
	if !strings.Contains(warned, "GOOGLE_CLOUD_PROJECT") {
		t.Errorf("no migration warning for env: GOOGLE_CLOUD_PROJECT; stderr:\n%s", stderr)
	}
	if strings.Contains(warned, "from-context") {
		t.Errorf("warning printed the credential value: %s", warned)
	}
	if strings.Contains(warned, "FOO") {
		t.Errorf("warning flagged a non-credential name: %s", warned)
	}
}

func TestLauncher_ScrubsMinimalConfigAndCustomNames(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	setShellCredentials(t)
	t.Setenv("MY_PROVIDER_TOKEN", "custom-shell")
	t.Setenv("CORP_LLM_KEY", "corp-shell")
	t.Setenv("UNRELATED", "kept")

	env, _ := launchCapturingEnvAndStderr(t, `
agent: claude
scrub_env:
  - MY_PROVIDER_TOKEN
  - CORP_LLM_*
`, "")

	for _, k := range []string{"ANTHROPIC_API_KEY", "SOPS_AGE_KEY", "MY_PROVIDER_TOKEN", "CORP_LLM_KEY"} {
		if v, ok := envValue(env, k); ok {
			t.Errorf("inherited %s reached the agent: %q", k, v)
		}
	}
	if v, _ := envValue(env, "UNRELATED"); v != "kept" {
		t.Errorf("UNRELATED = %q, want kept", v)
	}
}

func TestLauncher_ConfigDirRedirectsScrubbedOnDefaultProfile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "/global/claude")
	t.Setenv("CODEX_HOME", "/global/codex")
	t.Setenv("OPENCODE_CONFIG", "/global/opencode.jsonc")

	env, _ := launchCapturingEnvAndStderr(t, `
agents:
  claude:
    binary: claude
profiles:
  default:
    agent: claude
default_profile: default
`, "")

	for _, k := range []string{"CODEX_HOME", "OPENCODE_CONFIG"} {
		if v, ok := envValue(env, k); ok {
			t.Errorf("shell %s reached default profile launch: %q", k, v)
		}
	}
	if v, ok := envValue(env, "CLAUDE_CONFIG_DIR"); ok && v == "/global/claude" {
		t.Errorf("shell CLAUDE_CONFIG_DIR=/global/claude was not scrubbed on default profile")
	}
}

func TestLauncher_ConfigDirRedirectsScrubbedWithProfile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "/global/claude")
	t.Setenv("CODEX_HOME", "/global/codex")
	t.Setenv("PI_CODING_AGENT_DIR", "/global/pi")
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "/global/pi-sessions")

	env, _ := launchCapturingEnvAndStderr(t, `
agents:
  claude:
    binary: claude
profiles:
  work:
    agent: claude
    config_dir_name: work
default_profile: work
`, "")

	if v, _ := envValue(env, "CLAUDE_CONFIG_DIR"); v != filepath.Join(home, ".claude-work") {
		t.Errorf("CLAUDE_CONFIG_DIR = %q, want the profile dir", v)
	}
	for _, k := range []string{"CODEX_HOME", "PI_CODING_AGENT_DIR", "PI_CODING_AGENT_SESSION_DIR"} {
		if v, ok := envValue(env, k); ok {
			t.Errorf("shell %s reached a profile launch: %q", k, v)
		}
	}
}

func TestLauncher_CapabilityEnvAllowReadmitsCloudVariables(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	setShellCredentials(t)

	env, _ := launchCapturingEnvAndStderr(t, `
agents:
  claude:
    binary: claude
contexts:
  work:
    agent: claude
    capabilities: [aws]
default_context: work
`, "")

	if v, _ := envValue(env, "AWS_PROFILE"); v != "prod" {
		t.Errorf("AWS_PROFILE = %q, want prod (granted by the aws capability)", v)
	}
	if v, ok := envValue(env, "ANTHROPIC_API_KEY"); ok {
		t.Errorf("ANTHROPIC_API_KEY reached the agent: %q", v)
	}
}

func TestLauncher_CapabilityEnvAllowReadmitsExactProviderSecret(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	setShellCredentials(t)
	t.Setenv("GEMINI_API_KEY", "gem-secret-val")

	// Exact name in user capability env_allow passes through (including under clean_env: true),
	// while unrelated provider secrets stay scrubbed and wildcards cannot re-admit them.
	for _, cleanEnv := range []string{"false", "true"} {
		t.Run("clean_env="+cleanEnv, func(t *testing.T) {
			env, _ := launchCapturingEnvAndStderr(t, `
agents:
  claude:
    binary: claude
capabilities:
  gemini:
    env_allow: [GEMINI_API_KEY, ANTHROPIC_*]
contexts:
  work:
    agent: claude
    capabilities: [gemini]
    sandbox:
      clean_env: `+cleanEnv+`
default_context: work
`, "")

			if v, _ := envValue(env, "GEMINI_API_KEY"); v != "gem-secret-val" {
				t.Errorf("GEMINI_API_KEY = %q, want gem-secret-val", v)
			}
			if v, ok := envValue(env, "ANTHROPIC_API_KEY"); ok {
				t.Errorf("ANTHROPIC_API_KEY should not be re-admitted by wildcard ANTHROPIC_*: %q", v)
			}
		})
	}

	// scrub_env still beats an exact capability env_allow.
	env, _ := launchCapturingEnvAndStderr(t, `
agents:
  claude:
    binary: claude
scrub_env: [GEMINI_API_KEY]
capabilities:
  gemini:
    env_allow: [GEMINI_API_KEY]
contexts:
  work:
    agent: claude
    capabilities: [gemini]
default_context: work
`, "")
	if v, ok := envValue(env, "GEMINI_API_KEY"); ok {
		t.Errorf("GEMINI_API_KEY re-admitted despite scrub_env: %q", v)
	}
}

func TestLauncher_SandboxEnvAllowSuppressesFalseAmbientScrubNotice(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-permitted")

	env, stderr := launchCapturingEnvAndStderr(t, `
agents:
  claude:
    binary: claude
contexts:
  work:
    agent: claude
    sandbox:
      env_allow: [ANTHROPIC_API_KEY]
default_context: work
`, "")

	if v, _ := envValue(env, "ANTHROPIC_API_KEY"); v != "sk-ant-permitted" {
		t.Errorf("ANTHROPIC_API_KEY = %q, want sk-ant-permitted", v)
	}
	if strings.Contains(stderr, "scrubbed ambient ANTHROPIC_API_KEY") {
		t.Errorf("unexpected false scrub notice on stderr: %s", stderr)
	}

	// Wildcard env_allow or scrub_env override still scrubs ANTHROPIC_API_KEY AND emits the notice.
	envScrub, stderrScrub := launchCapturingEnvAndStderr(t, `
agents:
  claude:
    binary: claude
scrub_env: [ANTHROPIC_API_KEY]
contexts:
  work:
    agent: claude
    sandbox:
      env_allow: [ANTHROPIC_API_KEY]
default_context: work
`, "")
	if v, ok := envValue(envScrub, "ANTHROPIC_API_KEY"); ok {
		t.Errorf("ANTHROPIC_API_KEY should be scrubbed by scrub_env, got %q", v)
	}
	if !strings.Contains(stderrScrub, "scrubbed ambient ANTHROPIC_API_KEY") {
		t.Errorf("expected scrub notice when scrub_env overrides env_allow, got stderr: %s", stderrScrub)
	}
}

func TestLauncher_ScrubEnvBeatsCapabilityEnvAllow(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	setShellCredentials(t)

	env, _ := launchCapturingEnvAndStderr(t, `
agents:
  claude:
    binary: claude
scrub_env: [AWS_PROFILE]
contexts:
  work:
    agent: claude
    capabilities: [aws]
default_context: work
`, "")

	if v, ok := envValue(env, "AWS_PROFILE"); ok {
		t.Errorf("AWS_PROFILE re-admitted despite scrub_env: %q", v)
	}
}

func TestLauncher_LegacyCredentialWarningNamesProfile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for name, tc := range map[string]struct{ yaml, want string }{
		"profiles": {`
agents:
  claude:
    binary: claude
profiles:
  work:
    agent: claude
    env:
      GOOGLE_CLOUD_PROJECT: x
default_profile: work
`, `profile "work"`},
		"contexts": {`
agents:
  claude:
    binary: claude
contexts:
  work:
    agent: claude
    env:
      GOOGLE_CLOUD_PROJECT: x
default_context: work
`, `profile (context) "work"`},
	} {
		t.Run(name, func(t *testing.T) {
			_, stderr := launchCapturingEnvAndStderr(t, tc.yaml, "")
			if !strings.Contains(stderr, "warning: "+tc.want+" ") {
				t.Errorf("warning does not name %s; stderr:\n%s", tc.want, stderr)
			}
		})
	}
}

// The azure capability re-admits the Azure default-credential variables
// it would otherwise lose to the scrub, as aws and gcp do theirs.
func TestLauncher_AzureCapabilityReadmitsServicePrincipal(t *testing.T) {
	sp := map[string]string{
		"AZURE_CLIENT_ID":                   "cid",
		"AZURE_TENANT_ID":                   "tid",
		"AZURE_CLIENT_SECRET":               "secret",
		"AZURE_CLIENT_CERTIFICATE_PATH":     "/cert.pem",
		"AZURE_CLIENT_CERTIFICATE_PASSWORD": "pw",
		"AZURE_FEDERATED_TOKEN_FILE":        "/token",
		"AZURE_USERNAME":                    "user",
		"AZURE_PASSWORD":                    "pass",
	}
	for _, tc := range []struct {
		caps string
		want bool
	}{{"\n    capabilities: [azure]", true}, {"", false}} {
		t.Setenv("HOME", t.TempDir())
		for k, v := range sp {
			t.Setenv(k, v)
		}
		env, _ := launchCapturingEnvAndStderr(t, `
agents:
  claude:
    binary: claude
contexts:
  work:
    agent: claude`+tc.caps+`
default_context: work
`, "")
		for k, v := range sp {
			got, ok := envValue(env, k)
			if ok != tc.want || (ok && got != v) {
				t.Errorf("capabilities %q: %s present=%v (%q), want present=%v", tc.caps, k, ok, got, tc.want)
			}
		}
	}
}

func TestLauncher_ScrubsOSC7577TokenAndGatesMultiplexerEnv(t *testing.T) {
	muxEnv := map[string]string{
		"OSC7577_TOKEN":       "outer-secret-token",
		"REX_SERVER":          "unix:///tmp/rex.sock",
		"REX_BLOCK":           "block:1",
		"HERDR_ENV":           "1",
		"HERDR_PANE_ID":       "herdr-p1",
		"TMUX":                "/tmp/tmux-501/default,1,0",
		"TMUX_PANE":           "%1",
		"WEZTERM_UNIX_SOCKET": "/tmp/wez.sock",
		"ZELLIJ_SESSION_NAME": "work",
		"KITTY_LISTEN_ON":     "unix:/tmp/kitty-1",
	}

	t.Run("default scrubs OSC7577_TOKEN and all mux vars", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		for k, v := range muxEnv {
			t.Setenv(k, v)
		}
		env, _ := launchCapturingEnvAndStderr(t, `
agents:
  claude: {binary: claude}
profiles:
  work: {agent: claude}
default_profile: work
`, "")
		for k := range muxEnv {
			if v, ok := envValue(env, k); ok {
				t.Errorf("%s leaked to child: %q", k, v)
			}
		}
	})

	t.Run("--with rex permits rex only and still scrubs OSC7577_TOKEN", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		for k, v := range muxEnv {
			t.Setenv(k, v)
		}
		env, _ := launchCapturingEnvAndStderr(t, `
agents:
  claude: {binary: claude}
profiles:
  work:
    agent: claude
    capabilities: [rex]
default_profile: work
`, "")
		if v, ok := envValue(env, "OSC7577_TOKEN"); ok {
			t.Errorf("OSC7577_TOKEN leaked under --with rex: %q", v)
		}
		if v, _ := envValue(env, "REX_BLOCK"); v != "block:1" {
			t.Errorf("REX_BLOCK = %q, want block:1", v)
		}
		if v, ok := envValue(env, "TMUX"); ok {
			t.Errorf("TMUX leaked under --with rex: %q", v)
		}
	})

	t.Run("clean_env with herdr keeps HERDR_* and drops OSC7577_TOKEN", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		for k, v := range muxEnv {
			t.Setenv(k, v)
		}
		env, _ := launchCapturingEnvAndStderr(t, `
agents:
  claude: {binary: claude}
profiles:
  work:
    agent: claude
    capabilities: [herdr]
    sandbox:
      clean_env: true
default_profile: work
`, "")
		if v, ok := envValue(env, "OSC7577_TOKEN"); ok {
			t.Errorf("OSC7577_TOKEN leaked under clean_env: %q", v)
		}
		if v, _ := envValue(env, "HERDR_PANE_ID"); v != "herdr-p1" {
			t.Errorf("HERDR_PANE_ID = %q, want herdr-p1", v)
		}
		if v, ok := envValue(env, "REX_BLOCK"); ok {
			t.Errorf("REX_BLOCK leaked under --with herdr: %q", v)
		}
	})

	t.Run("scrub_env overrides mux capability", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		for k, v := range muxEnv {
			t.Setenv(k, v)
		}
		env, _ := launchCapturingEnvAndStderr(t, `
agents:
  claude: {binary: claude}
scrub_env: [REX_BLOCK]
profiles:
  work:
    agent: claude
    capabilities: [rex]
default_profile: work
`, "")
		if v, ok := envValue(env, "REX_BLOCK"); ok {
			t.Errorf("REX_BLOCK leaked despite scrub_env: %q", v)
		}
		if v, _ := envValue(env, "REX_SERVER"); v != "unix:///tmp/rex.sock" {
			t.Errorf("REX_SERVER = %q, want unix:///tmp/rex.sock", v)
		}
	})

	t.Run("profile env cannot re-inject OSC7577_TOKEN when clean_env is false", func(t *testing.T) {
		for _, sbLine := range []string{"", "\n    sandbox: false"} {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("OSC7577_TOKEN", "outer-secret-token")
			env, _ := launchCapturingEnvAndStderr(t, `
agents:
  claude: {binary: claude}
profiles:
  work:
    agent: claude`+sbLine+`
    env:
      OSC7577_TOKEN: forged-via-profile-env
      KEEP_ME: ok
default_profile: work
`, "")
			if v, ok := envValue(env, "OSC7577_TOKEN"); ok {
				t.Errorf("OSC7577_TOKEN leaked from profile env (sandbox=%q): %q", sbLine, v)
			}
			if v, _ := envValue(env, "KEEP_ME"); v != "ok" {
				t.Errorf("KEEP_ME = %q, want ok", v)
			}
		}
	})
}
