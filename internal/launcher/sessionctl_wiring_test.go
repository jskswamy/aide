package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/sessionhost"
	"github.com/jskswamy/aide/internal/trust"
)

func TestLauncher_CapturesAllSixMuxPanesBeforeEnvScrub(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	configDir := t.TempDir()
	cwd := t.TempDir()

	t.Setenv("REX_BLOCK", "block:rex-1")
	t.Setenv("HERDR_PANE_ID", "herdr-1")
	t.Setenv("HERDR_PANE", "herdr-legacy")
	t.Setenv("TMUX_PANE", "%12")
	t.Setenv("WEZTERM_PANE", "7")
	t.Setenv("ZELLIJ_PANE_ID", "terminal_3")
	t.Setenv("KITTY_WINDOW_ID", "21")

	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
    sandbox: false
default_profile: work
`)

	var capturedCfg sessionhost.Config
	l := &Launcher{
		ConfigDir:   configDir,
		LookPath:    func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		Interactive: true,
		SessionHostRunner: func(cfg sessionhost.Config) error {
			capturedCfg = cfg
			return nil
		},
	}

	if err := l.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Launch: %v", err)
	}

	p := capturedCfg.Panes
	if p.RexBlock != "block:rex-1" || p.HerdrPane != "herdr-1" || p.TmuxPane != "%12" ||
		p.WeztermPane != "7" || p.ZellijPane != "terminal_3" || p.KittyWindow != "21" {
		t.Errorf("capturedCfg.Panes = %+v, want all 6 mux vars", p)
	}
	if capturedCfg.StateDir != filepath.Join(home, "state", "aide") {
		t.Errorf("capturedCfg.StateDir = %q, want %q", capturedCfg.StateDir, filepath.Join(home, "state", "aide"))
	}
	for _, scrubbed := range []string{"REX_BLOCK", "HERDR_PANE_ID", "HERDR_PANE", "TMUX_PANE", "WEZTERM_PANE", "ZELLIJ_PANE_ID", "KITTY_WINDOW_ID"} {
		if v, leaked := envValue(capturedCfg.Initial.Env, scrubbed); leaked {
			t.Errorf("mux env %s=%q leaked into child Env", scrubbed, v)
		}
	}
}

func TestLauncher_BuildInspect_ZeroSecretsAndAvailableLists(t *testing.T) {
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
    capabilities: [docker]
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
		Credentials:    []string{"corp"},
		CredentialsSet: true,
		TrustStore:     trust.NewStore(filepath.Join(t.TempDir(), "trust")),
		SessionHostRunner: func(cfg sessionhost.Config) error {
			capturedCfg = cfg
			return nil
		},
	}

	if err := l.Launch(cwd, "", nil, false, false, []string{"k8s"}, nil); err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if capturedCfg.BuildInspect == nil {
		t.Fatal("BuildInspect callback not wired")
	}

	st := capturedCfg.Initial.State.Clone()
	st.SessionEnv = map[string]string{"MY_NONSECRET_VAR": "hello"}
	st.SessionSecretRefs = map[string]session.SecretRef{"EXTRA_TOK": {Store: "work", Key: "context7_token"}}
	staged := &session.ChangeSet{WithCaps: []string{"aws"}}

	resp, err := capturedCfg.BuildInspect(context.Background(), st, staged, 1, 5432, "passthrough", sessionctl.Meta{
		SchemaVersion: sessionctl.SchemaVersion,
		PID:           999,
		Harness:       "claude",
	})
	if err != nil {
		t.Fatalf("BuildInspect: %v", err)
	}

	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	if !strings.Contains(body, "docker") || !strings.Contains(body, "k8s") {
		t.Errorf("InspectResponse missing active caps docker/k8s: %s", body)
	}
	if len(resp.Available.Capabilities) == 0 || len(resp.Available.Harnesses) == 0 || len(resp.Available.Gateways) == 0 {
		t.Errorf("Available lists incomplete: %+v", resp.Available)
	}
	if !strings.Contains(body, "EXTRA_TOK") || !strings.Contains(body, "MY_NONSECRET_VAR") {
		t.Errorf("InspectResponse missing env/secret ref names: %s", body)
	}
	// Known plaintext fixture secrets from testdata/test-secrets.enc.yaml must NEVER appear.
	if strings.Contains(body, "sk-ant-test") || strings.Contains(body, "ctx7-test") || strings.Contains(body, "AGE-SECRET-KEY-") {
		t.Errorf("InspectResponse leaked plaintext secret material: %s", body)
	}
}

func TestLauncher_ValidateChangeSetAndPersistScope(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	configDir := t.TempDir()
	cwd := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = resolved
	}

	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte("default_profile: work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(configDir, "profiles"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "profiles", "work.yaml"), []byte("agent: claude\nsandbox: false\ncapabilities:\n  - docker\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ts := trust.NewStore(filepath.Join(t.TempDir(), "trust"))
	aideYAML := filepath.Join(cwd, ".aide.yaml")
	if err := os.WriteFile(aideYAML, []byte("capabilities: [go]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = ts.Trust(aideYAML, []byte("capabilities: [go]\n"))

	var capturedCfg sessionhost.Config
	l := &Launcher{
		ConfigDir:   configDir,
		LookPath:    func(name string) (string, error) { return "/usr/local/bin/" + name, nil },
		Interactive: true,
		TrustStore:  ts,
		SessionHostRunner: func(cfg sessionhost.Config) error {
			capturedCfg = cfg
			return nil
		},
	}

	if err := l.Launch(cwd, "", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Launch: %v", err)
	}

	// ValidateChangeSet: 400 on structural error, 422 on unknown capability.
	if err := capturedCfg.ValidateChangeSet(context.Background(), "work", session.ChangeSet{Unguard: []string{"aide-control"}}); err == nil {
		t.Fatal("expected error for always-guard unguard")
	} else {
		var apiErr *sessionctl.APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest {
			t.Errorf("err = %v, want 400", err)
		}
	}
	if err := capturedCfg.ValidateChangeSet(context.Background(), "work", session.ChangeSet{WithCaps: []string{"no-such-cap"}}); err == nil {
		t.Fatal("expected error for unknown cap")
	} else {
		var apiErr *sessionctl.APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("err = %v, want 422", err)
		}
	}

	// PersistScope: ScopeProject updates .aide.yaml (including capability_variants) and re-trusts it cleanly.
	projCS := &session.ChangeSet{
		WithCaps: []string{"k8s"},
		Variants: map[string][]string{"python": {"uv"}},
		Scope:    session.ScopeProject,
	}
	if err := capturedCfg.PersistScope(context.Background(), capturedCfg.Initial.State, capturedCfg.Initial.State, projCS); err != nil {
		t.Fatalf("PersistScope(project): %v", err)
	}
	po, err := config.LoadProjectOverrideFile(aideYAML)
	if err != nil {
		t.Fatalf("LoadProjectOverrideFile: %v", err)
	}
	if len(po.Capabilities) < 2 || po.Capabilities[1] != "k8s" {
		t.Errorf("updated .aide.yaml capabilities = %v, want [go k8s]", po.Capabilities)
	}
	if got := po.CapabilityVariants["python"]; len(got) != 1 || got[0] != "uv" {
		t.Errorf("updated .aide.yaml capability_variants[python] = %v, want [uv]", got)
	}
	if res, rerr := ts.CheckFile(aideYAML); rerr != nil || res.Status != trust.Trusted {
		t.Errorf("expected updated .aide.yaml to stay trusted, got (%v, %v)", res.Status, rerr)
	}

	// PersistScope: ScopeProfile updates profile YAML without leaking .aide.yaml's "go" capability.
	profCS := &session.ChangeSet{WithCaps: []string{"aws"}, Scope: session.ScopeProfile}
	if err := capturedCfg.PersistScope(context.Background(), capturedCfg.Initial.State, capturedCfg.Initial.State, profCS); err != nil {
		t.Fatalf("PersistScope(profile): %v", err)
	}
	fresh, err := config.Load(configDir, "")
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	workCaps := fresh.Contexts["work"].Capabilities
	if !strings.Contains(strings.Join(workCaps, ","), "aws") || strings.Contains(strings.Join(workCaps, ","), "go") {
		t.Errorf("profile work capabilities = %v, want aws without .aide.yaml go", workCaps)
	}

	// ScopeProfile with Variants must be explicitly rejected (not silently dropped) before child termination.
	profVariantCS := session.ChangeSet{
		Variants: map[string][]string{"python": {"uv"}},
		Scope:    session.ScopeProfile,
	}
	if err := capturedCfg.ValidateChangeSet(context.Background(), "work", profVariantCS); err == nil {
		t.Fatal("expected ValidateChangeSet error for ScopeProfile with Variants")
	} else {
		var apiErr *sessionctl.APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("ValidateChangeSet(ScopeProfile+Variants) = %v, want 422", err)
		}
	}
	if _, err := capturedCfg.PrepareGeneration(context.Background(), capturedCfg.Initial.State, &profVariantCS, 2); err == nil {
		t.Fatal("expected PrepareGeneration error for ScopeProfile with Variants")
	}
	if err := capturedCfg.PersistScope(context.Background(), capturedCfg.Initial.State, capturedCfg.Initial.State, &profVariantCS); err == nil {
		t.Fatal("expected PersistScope error for ScopeProfile with Variants")
	}
}
